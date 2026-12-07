// Package telegramtest is a fake Telegram Bot API for tests and local
// checks: getMe, getUpdates (long polling with offsets), sendMessage,
// editMessageText, answerCallbackQuery, sendChatAction and setMyCommands
// for one bot token, with helpers that play the person on the other side.
//
// The same helpers are served over HTTP under /_test/ so a process
// outside the test (a Brian started by hand) can be driven too:
//
//	POST /_test/message {"from": {"id": 42, "username": "owner"}, "text": "/status"}
//	     (optional "chat": {"id": ..., "type": "group"}; default the sender's private chat)
//	POST /_test/press   {"from": {"id": 42}, "chat_id": 42, "message_id": 3, "data": "a:..."}
//	GET  /_test/sent    every message the bot sent, with its edits and buttons
//	GET  /_test/answers every callback answer
//
// Nothing here is meant for production; it never reaches Telegram.
package telegramtest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"github.com/bboxsys/platform/notify/telegram"
)

// BotID is the fake bot's user id.
const BotID int64 = 7000000001

// Sent is one message the bot sent, as it stands after its edits.
type Sent struct {
	ChatID    int64               `json:"chat_id"`
	MessageID int64               `json:"message_id"`
	Text      string              `json:"text"`
	Buttons   [][]telegram.Button `json:"buttons,omitempty"`
	// Edits counts editMessageText calls on it.
	Edits int `json:"edits"`
}

// Answer is one answerCallbackQuery.
type Answer struct {
	CallbackID string `json:"callback_id"`
	Text       string `json:"text,omitempty"`
}

// Server is the fake Bot API.
type Server struct {
	Token    string
	Username string

	srv *httptest.Server

	mu       sync.Mutex
	cond     chan struct{} // closed and replaced whenever state changes
	updates  []telegram.Update
	nextUpd  int64
	nextMsg  int64
	nextCB   int64
	sent     []Sent
	answers  []Answer
	commands []telegram.Command
	calls    map[string]int
	badToken int
}

// NewServer starts a fake for the bot with token, whose username is
// username ("brian_test_bot" when empty). Close it when done.
func NewServer(token, username string) *Server {
	s := newServer(token, username)
	s.srv = httptest.NewServer(s.Handler())
	return s
}

func newServer(token, username string) *Server {
	if username == "" {
		username = "brian_test_bot"
	}
	return &Server{
		Token:    token,
		Username: username,
		cond:     make(chan struct{}),
		nextUpd:  1,
		nextMsg:  1,
		calls:    map[string]int{},
	}
}

// New returns a fake that is not listening, for a host that serves
// Handler itself (tools/faketelegram does).
func New(token, username string) *Server { return newServer(token, username) }

// URL is the API base to give telegram.New.
func (s *Server) URL() string { return s.srv.URL }

// Close stops the server.
func (s *Server) Close() {
	if s.srv != nil {
		s.srv.Close()
	}
}

// changed wakes every waiter. Called with mu held.
func (s *Server) changed() {
	close(s.cond)
	s.cond = make(chan struct{})
}

// Send queues a message from the person from in their private chat with
// the bot and returns its update.
func (s *Server) Send(from telegram.User, text string) telegram.Update {
	return s.SendIn(telegram.Chat{ID: from.ID, Type: "private"}, from, text)
}

// SendIn queues a message from from in chat (a group, say).
func (s *Server) SendIn(chat telegram.Chat, from telegram.User, text string) telegram.Update {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := from
	u := telegram.Update{UpdateID: s.nextUpd, Message: &telegram.Message{
		MessageID: s.nextMsg, Date: time.Now().Unix(), Chat: chat, From: &f, Text: text,
	}}
	s.nextUpd++
	s.nextMsg++
	s.updates = append(s.updates, u)
	s.changed()
	return u
}

// Press queues a press by from of the button with data on the bot's
// message messageID in chatID (a private chat when chatID is from's id).
func (s *Server) Press(from telegram.User, chatID, messageID int64, data string) telegram.Update {
	s.mu.Lock()
	defer s.mu.Unlock()
	typ := "group"
	if chatID == from.ID {
		typ = "private"
	}
	s.nextCB++
	u := telegram.Update{UpdateID: s.nextUpd, CallbackQuery: &telegram.CallbackQuery{
		ID:      "cb" + itoa(s.nextCB),
		From:    from,
		Message: &telegram.Message{MessageID: messageID, Chat: telegram.Chat{ID: chatID, Type: typ}},
		Data:    data,
	}}
	s.nextUpd++
	s.updates = append(s.updates, u)
	s.changed()
	return u
}

// Sent is every message the bot sent, in order, as edited since.
func (s *Server) Sent() []Sent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Sent, len(s.sent))
	copy(out, s.sent)
	return out
}

// SentTo is what the bot sent to chatID.
func (s *Server) SentTo(chatID int64) []Sent {
	var out []Sent
	for _, m := range s.Sent() {
		if m.ChatID == chatID {
			out = append(out, m)
		}
	}
	return out
}

// Answers is every callback answer, in order.
func (s *Server) Answers() []Answer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Answer(nil), s.answers...)
}

// Commands is the last command menu set.
func (s *Server) Commands() []telegram.Command {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]telegram.Command(nil), s.commands...)
}

// Calls counts the calls of method.
func (s *Server) Calls(method string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[method]
}

// BadTokenCalls counts requests that named another token.
func (s *Server) BadTokenCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.badToken
}

// Pending is how many queued updates the bot has not confirmed yet.
func (s *Server) Pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.updates)
}

// WaitFor waits until ok holds for what the bot has sent, or ctx ends.
func (s *Server) WaitFor(ctx context.Context, ok func([]Sent) bool) bool {
	for {
		s.mu.Lock()
		sent := append([]Sent(nil), s.sent...)
		ch := s.cond
		s.mu.Unlock()
		if ok(sent) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ch:
		}
	}
}

// Handler serves the Bot API under /bot{token}/ and the helpers under
// /_test/.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/_test/message", s.testMessage)
	mux.HandleFunc("/_test/press", s.testPress)
	mux.HandleFunc("/_test/sent", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, s.Sent()) })
	mux.HandleFunc("/_test/answers", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, s.Answers()) })
	mux.HandleFunc("/", s.api)
	return mux
}

type testFrom struct {
	From      telegram.User  `json:"from"`
	Chat      *telegram.Chat `json:"chat,omitempty"`
	ChatID    int64          `json:"chat_id"`
	MessageID int64          `json:"message_id"`
	Text      string         `json:"text"`
	Data      string         `json:"data"`
}

func (s *Server) testMessage(w http.ResponseWriter, r *http.Request) {
	var in testFrom
	if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&in) != nil || in.From.ID == 0 {
		http.Error(w, "POST {from, text}", http.StatusBadRequest)
		return
	}
	if in.Chat != nil {
		writeJSON(w, s.SendIn(*in.Chat, in.From, in.Text))
		return
	}
	writeJSON(w, s.Send(in.From, in.Text))
}

func (s *Server) testPress(w http.ResponseWriter, r *http.Request) {
	var in testFrom
	if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&in) != nil || in.From.ID == 0 {
		http.Error(w, "POST {from, chat_id, message_id, data}", http.StatusBadRequest)
		return
	}
	if in.ChatID == 0 {
		in.ChatID = in.From.ID
	}
	writeJSON(w, s.Press(in.From, in.ChatID, in.MessageID, in.Data))
}

func (s *Server) api(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, "/bot")
	token, method, ok2 := strings.Cut(rest, "/")
	if !ok || !ok2 {
		http.NotFound(w, r)
		return
	}
	if token != s.Token {
		s.mu.Lock()
		s.badToken++
		s.mu.Unlock()
		fail(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	var body map[string]json.RawMessage
	if r.Body != nil {
		json.NewDecoder(r.Body).Decode(&body) //nolint:errcheck // an empty body is fine
	}
	s.mu.Lock()
	s.calls[method]++
	s.mu.Unlock()
	switch method {
	case "getMe":
		ok200(w, telegram.User{ID: BotID, IsBot: true, FirstName: "Brian", Username: s.Username})
	case "getUpdates":
		s.getUpdates(w, r, body)
	case "sendMessage":
		s.sendMessage(w, body)
	case "editMessageText":
		s.editMessage(w, body)
	case "answerCallbackQuery":
		var id, text string
		json.Unmarshal(body["callback_query_id"], &id) //nolint:errcheck
		json.Unmarshal(body["text"], &text)            //nolint:errcheck
		s.mu.Lock()
		s.answers = append(s.answers, Answer{CallbackID: id, Text: text})
		s.changed()
		s.mu.Unlock()
		ok200(w, true)
	case "setMyCommands":
		var cmds []telegram.Command
		json.Unmarshal(body["commands"], &cmds) //nolint:errcheck
		s.mu.Lock()
		s.commands = cmds
		s.mu.Unlock()
		ok200(w, true)
	case "sendChatAction":
		ok200(w, true)
	default:
		fail(w, http.StatusNotFound, "Not Found: method not found")
	}
}

func (s *Server) getUpdates(w http.ResponseWriter, r *http.Request, body map[string]json.RawMessage) {
	var offset int64
	var timeout int
	json.Unmarshal(body["offset"], &offset)   //nolint:errcheck
	json.Unmarshal(body["timeout"], &timeout) //nolint:errcheck
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	for {
		s.mu.Lock()
		// An offset confirms every update before it, as Telegram does.
		if offset > 0 {
			kept := s.updates[:0]
			for _, u := range s.updates {
				if u.UpdateID >= offset {
					kept = append(kept, u)
				}
			}
			s.updates = kept
		}
		out := append([]telegram.Update{}, s.updates...)
		ch := s.cond
		s.mu.Unlock()
		if len(out) > 0 || time.Now().After(deadline) {
			ok200(w, out)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-ch:
		case <-time.After(time.Until(deadline)):
		}
	}
}

func (s *Server) sendMessage(w http.ResponseWriter, body map[string]json.RawMessage) {
	var chatID int64
	var text string
	json.Unmarshal(body["chat_id"], &chatID) //nolint:errcheck
	json.Unmarshal(body["text"], &text)      //nolint:errcheck
	if chatID == 0 || text == "" {
		fail(w, http.StatusBadRequest, "Bad Request: chat_id and text are required")
		return
	}
	if telegram.Len(text) > telegram.MaxMessageLen {
		fail(w, http.StatusBadRequest, "Bad Request: message is too long")
		return
	}
	buttons, bad := keyboard(body)
	if bad {
		fail(w, http.StatusBadRequest, "Bad Request: BUTTON_DATA_INVALID")
		return
	}
	s.mu.Lock()
	m := Sent{ChatID: chatID, MessageID: s.nextMsg, Text: text, Buttons: buttons}
	s.nextMsg++
	s.sent = append(s.sent, m)
	s.changed()
	s.mu.Unlock()
	ok200(w, telegram.Message{MessageID: m.MessageID, Date: time.Now().Unix(), Chat: telegram.Chat{ID: chatID, Type: "private"}, From: &telegram.User{ID: BotID, IsBot: true}, Text: text})
}

func (s *Server) editMessage(w http.ResponseWriter, body map[string]json.RawMessage) {
	var chatID, msgID int64
	var text string
	json.Unmarshal(body["chat_id"], &chatID)   //nolint:errcheck
	json.Unmarshal(body["message_id"], &msgID) //nolint:errcheck
	json.Unmarshal(body["text"], &text)        //nolint:errcheck
	buttons, bad := keyboard(body)
	if bad {
		fail(w, http.StatusBadRequest, "Bad Request: BUTTON_DATA_INVALID")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.sent {
		m := &s.sent[i]
		if m.ChatID == chatID && m.MessageID == msgID {
			if m.Text == text && len(m.Buttons) == len(buttons) && len(buttons) == 0 {
				fail(w, http.StatusBadRequest, "Bad Request: message is not modified")
				return
			}
			m.Text, m.Buttons = text, buttons
			m.Edits++
			s.changed()
			ok200(w, telegram.Message{MessageID: msgID, Chat: telegram.Chat{ID: chatID, Type: "private"}, Text: text})
			return
		}
	}
	fail(w, http.StatusBadRequest, "Bad Request: message to edit not found")
}

// keyboard reads reply_markup's inline keyboard; bad when a button's data
// is over Telegram's limit.
func keyboard(body map[string]json.RawMessage) ([][]telegram.Button, bool) {
	var rm struct {
		InlineKeyboard [][]telegram.Button `json:"inline_keyboard"`
	}
	if raw, ok := body["reply_markup"]; ok {
		json.Unmarshal(raw, &rm) //nolint:errcheck
	}
	for _, row := range rm.InlineKeyboard {
		for _, b := range row {
			if len(b.Data) > telegram.MaxCallbackData || b.Data == "" {
				return nil, true
			}
		}
	}
	if len(rm.InlineKeyboard) == 0 {
		return nil, false
	}
	return rm.InlineKeyboard, false
}

func ok200(w http.ResponseWriter, result any) {
	writeJSON(w, map[string]any{"ok": true, "result": result})
}

func fail(w http.ResponseWriter, code int, description string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": code, "description": description}) //nolint:errcheck
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v) //nolint:errcheck
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
