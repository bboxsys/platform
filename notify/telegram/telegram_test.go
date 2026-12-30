package telegram_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/internal/testports"
	"github.com/bboxsys/platform/notify/telegram"
	"github.com/bboxsys/platform/notify/telegram/telegramtest"
)

const token = "123456:test-token-never-printed"

func TestClientAgainstTheFake(t *testing.T) {
	fake := telegramtest.NewServer(token, "")
	defer fake.Close()
	c := telegram.New(fake.URL(), token)
	ctx := context.Background()

	me, err := c.GetMe(ctx)
	if err != nil || me.Username != "brian_test_bot" || !me.IsBot {
		t.Fatalf("GetMe = %+v, %v", me, err)
	}
	if err := c.SetCommands(ctx, []telegram.Command{{Command: "status", Description: "Services, nodes, spend"}}); err != nil {
		t.Fatal(err)
	}
	if got := fake.Commands(); len(got) != 1 || got[0].Command != "status" {
		t.Errorf("commands = %+v", got)
	}

	owner := telegram.User{ID: 42, FirstName: "Owner"}
	fake.Send(owner, "hello")
	updates, err := c.GetUpdates(ctx, 0, 0)
	if err != nil || len(updates) != 1 || updates[0].Message.Text != "hello" {
		t.Fatalf("GetUpdates = %+v, %v", updates, err)
	}
	from, chat, ok := telegram.Private(updates[0])
	if !ok || from.ID != 42 || chat != 42 {
		t.Errorf("Private = %+v %d %v", from, chat, ok)
	}

	id, err := c.SendMessage(ctx, chat, "Approve?", [][]telegram.Button{{{Text: "Approve", Data: "a:x"}, {Text: "Reject", Data: "r:x"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.EditMessage(ctx, chat, id, "Approved", nil); err != nil {
		t.Fatal(err)
	}
	sent := fake.SentTo(42)
	if len(sent) != 1 || sent[0].Text != "Approved" || len(sent[0].Buttons) != 0 || sent[0].Edits != 1 {
		t.Errorf("sent = %+v", sent)
	}
	if err := c.SendTyping(ctx, chat); err != nil {
		t.Fatal(err)
	}

	// The next offset confirms the first update.
	fake.Press(owner, 42, id, "a:x")
	updates, err = c.GetUpdates(ctx, updates[0].UpdateID+1, 0)
	if err != nil || len(updates) != 1 || updates[0].CallbackQuery == nil {
		t.Fatalf("GetUpdates = %+v, %v", updates, err)
	}
	if from, chat, ok := telegram.Private(updates[0]); !ok || from.ID != 42 || chat != 42 {
		t.Errorf("a press in the private chat is private: %+v %d %v", from, chat, ok)
	}
	if err := c.AnswerCallback(ctx, updates[0].CallbackQuery.ID, "Approved"); err != nil {
		t.Fatal(err)
	}
	if a := fake.Answers(); len(a) != 1 || a[0].Text != "Approved" {
		t.Errorf("answers = %+v", a)
	}
}

func TestPrivateChecksTheSender(t *testing.T) {
	owner := telegram.User{ID: 42}
	other := telegram.User{ID: 99}
	bot := telegram.User{ID: 7, IsBot: true}
	msg := func(chat telegram.Chat, from *telegram.User) telegram.Update {
		return telegram.Update{Message: &telegram.Message{Chat: chat, From: from, Text: "x"}}
	}
	press := func(chat telegram.Chat, from telegram.User) telegram.Update {
		return telegram.Update{CallbackQuery: &telegram.CallbackQuery{From: from, Message: &telegram.Message{Chat: chat}, Data: "a"}}
	}
	private := telegram.Chat{ID: 42, Type: "private"}
	group := telegram.Chat{ID: -100, Type: "group"}
	cases := []struct {
		name string
		u    telegram.Update
		want bool
	}{
		{"own private chat", msg(private, &owner), true},
		{"group", msg(group, &owner), false},
		{"someone else in a chat of that id", msg(private, &other), false},
		{"no sender", msg(private, nil), false},
		{"a bot", msg(telegram.Chat{ID: 7, Type: "private"}, &bot), false},
		{"press in own chat", press(private, owner), true},
		{"press by someone else", press(private, other), false},
		{"press in a group", press(group, owner), false},
		{"press without message", telegram.Update{CallbackQuery: &telegram.CallbackQuery{From: owner}}, false},
		{"empty", telegram.Update{}, false},
	}
	for _, tc := range cases {
		if _, _, ok := telegram.Private(tc.u); ok != tc.want {
			t.Errorf("%s: Private = %v, want %v", tc.name, ok, tc.want)
		}
	}
	if telegram.Sender(msg(group, &other)) != 99 || telegram.Sender(telegram.Update{}) != 0 {
		t.Error("Sender")
	}
}

func TestErrorsNeverCarryTheToken(t *testing.T) {
	fake := telegramtest.NewServer("another:token", "")
	defer fake.Close()
	c := telegram.New(fake.URL(), token)
	_, err := c.GetMe(context.Background())
	if err == nil || !telegram.IsUnauthorized(err) {
		t.Fatalf("err = %v, want unauthorized", err)
	}
	if strings.Contains(err.Error(), token) {
		t.Errorf("error carries the token: %v", err)
	}

	// A transport error names the URL in net/http; the client drops it.
	c = telegram.New(fmt.Sprintf("http://127.0.0.1:%d", testports.Reserve(t)), token)
	_, err = c.GetMe(context.Background())
	if err == nil || strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "/bot") {
		t.Errorf("transport error = %v", err)
	}
	var ae *telegram.APIError
	if errors.As(err, &ae) {
		t.Errorf("a transport error is no API error")
	}
}

func TestPollHandlesEachUpdateOnceAndSavesFirst(t *testing.T) {
	fake := telegramtest.NewServer(token, "")
	defer fake.Close()
	c := telegram.New(fake.URL(), token)
	owner := telegram.User{ID: 42}
	for _, text := range []string{"one", "two", "three"} {
		fake.Send(owner, text)
	}
	var mu sync.Mutex
	var saved []int64
	var handled []string
	var savedAtHandle []int64
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() {
		done <- telegram.Poll(ctx, c, telegram.PollOptions{
			Wait: 200 * time.Millisecond,
			SaveOffset: func(o int64) error {
				mu.Lock()
				saved = append(saved, o)
				mu.Unlock()
				return nil
			},
			Handle: func(_ context.Context, u telegram.Update) {
				mu.Lock()
				defer mu.Unlock()
				handled = append(handled, u.Message.Text)
				savedAtHandle = append(savedAtHandle, saved[len(saved)-1])
				if u.Message.Text == "two" {
					panic("a handler bug")
				}
			},
		})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := len(handled)
		mu.Unlock()
		if n >= 3 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	// One more poll confirms the last offset.
	time.Sleep(300 * time.Millisecond)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Poll = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(handled, ",") != "one,two,three" {
		t.Errorf("handled = %v", handled)
	}
	for i, o := range savedAtHandle {
		if o != int64(i+2) {
			t.Errorf("update %d was handled before its offset %d was saved (saved %d)", i+1, i+2, o)
		}
	}
	if fake.Pending() != 0 {
		t.Errorf("%d updates left unconfirmed", fake.Pending())
	}
}

func TestSplitAndTruncate(t *testing.T) {
	long := strings.Repeat("line of text\n", 500)
	parts := telegram.Split(long, telegram.MaxMessageLen)
	if len(parts) < 2 {
		t.Fatalf("parts = %d", len(parts))
	}
	for _, p := range parts {
		if telegram.Len(p) > telegram.MaxMessageLen {
			t.Errorf("part of %d units", telegram.Len(p))
		}
	}
	if got := telegram.Truncate("abcdef", 4); got != "abc…" {
		t.Errorf("Truncate = %q", got)
	}
	// A character outside the BMP counts two units.
	if telegram.Len("\U0001F600") != 2 {
		t.Error("Len")
	}
}
