// Package telegram is a small client for the Telegram Bot API: the methods
// a host needs to run one bot over long polling, talk to several private
// chats, ask with inline buttons and edit what it sent.
//
// Messages are sent as plain text (no parse mode), so nothing a host puts
// in a message can be read as markup. The bot token is part of every
// request URL; no error this package returns carries it (see call), and a
// host must never log the token or put it in an error of its own.
//
// docs/TELEGRAM.md is the reference.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf16"
)

// DefaultAPIURL is the public Bot API endpoint.
const DefaultAPIURL = "https://api.telegram.org"

// MaxMessageLen is Telegram's limit on message text, in UTF-16 code units.
const MaxMessageLen = 4096

// MaxCallbackData is Telegram's limit on a button's callback data, in bytes.
const MaxCallbackData = 64

// Button is one inline keyboard button that reports Data back when pressed.
type Button struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
}

// Command is one entry of the bot's command menu (SetCommands).
type Command struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

// Chat identifies where a message was posted. Type is "private",
// "group", "supergroup" or "channel".
type Chat struct {
	ID   int64  `json:"id"`
	Type string `json:"type,omitempty"`
}

// User is the sender of a message or the presser of a button, or the bot
// itself (GetMe).
type User struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot,omitempty"`
	FirstName string `json:"first_name,omitempty"`
	Username  string `json:"username,omitempty"`
}

// Message is an incoming or sent message.
type Message struct {
	MessageID int64  `json:"message_id"`
	Date      int64  `json:"date,omitempty"`
	Chat      Chat   `json:"chat"`
	From      *User  `json:"from,omitempty"`
	Text      string `json:"text,omitempty"`
}

// CallbackQuery is a press of an inline button.
type CallbackQuery struct {
	ID      string   `json:"id"`
	From    User     `json:"from"`
	Message *Message `json:"message,omitempty"`
	Data    string   `json:"data,omitempty"`
}

// Update is one item from getUpdates.
type Update struct {
	UpdateID      int64          `json:"update_id"`
	Message       *Message       `json:"message,omitempty"`
	CallbackQuery *CallbackQuery `json:"callback_query,omitempty"`
}

// Private reports who sent u and in which chat, when u comes from a
// person in a private chat with the bot: a message whose sender is not a
// bot and whose chat is private and is the sender's own (in a private
// chat the chat id is the user id), or a button press by that same person
// on a message in that chat. Anything else (groups, channels, bots, a
// press by someone else, an update of another kind) is not private and a
// host should ignore it. The check is on the sender, never the chat alone.
func Private(u Update) (from User, chatID int64, ok bool) {
	switch {
	case u.Message != nil:
		m := u.Message
		if m.From == nil || m.From.IsBot || m.Chat.Type != "private" || m.Chat.ID != m.From.ID {
			return User{}, 0, false
		}
		return *m.From, m.Chat.ID, true
	case u.CallbackQuery != nil:
		q := u.CallbackQuery
		if q.From.IsBot || q.Message == nil || q.Message.Chat.Type != "private" || q.Message.Chat.ID != q.From.ID {
			return User{}, 0, false
		}
		return q.From, q.Message.Chat.ID, true
	}
	return User{}, 0, false
}

// Sender is the numeric id of whoever sent u, or 0 when it names none.
// For logging an update that Private refused: the id only, never a name
// or the text.
func Sender(u Update) int64 {
	switch {
	case u.Message != nil && u.Message.From != nil:
		return u.Message.From.ID
	case u.CallbackQuery != nil:
		return u.CallbackQuery.From.ID
	}
	return 0
}

// Client talks to the Bot API as one bot.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// Option configures a Client.
type Option func(*Client)

// WithHTTPClient replaces the HTTP client (a proxy, a test transport). It
// must have no overall timeout shorter than a long poll: each call sets
// its own deadline.
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) {
		if h != nil {
			c.http = h
		}
	}
}

// New returns a client for the bot with the given token. apiURL is the
// API base (DefaultAPIURL when empty).
func New(apiURL, token string, opts ...Option) *Client {
	if apiURL == "" {
		apiURL = DefaultAPIURL
	}
	c := &Client{
		baseURL: strings.TrimRight(apiURL, "/"),
		token:   token,
		// No client-wide timeout: getUpdates holds the connection open for
		// the long-poll interval. Each call sets its own deadline.
		http: &http.Client{},
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// GetMe returns the bot itself: its id and username.
func (c *Client) GetMe(ctx context.Context) (User, error) {
	var u User
	err := c.call(ctx, "getMe", map[string]any{}, &u, 15*time.Second)
	return u, err
}

// SetCommands replaces the bot's command menu.
func (c *Client) SetCommands(ctx context.Context, commands []Command) error {
	return c.call(ctx, "setMyCommands", map[string]any{"commands": commands}, nil, 15*time.Second)
}

// SendMessage posts text to chatID with optional rows of inline buttons
// and returns the new message's id. Text longer than Telegram allows is
// rejected by the API; callers split or truncate first (Split, Truncate).
func (c *Client) SendMessage(ctx context.Context, chatID int64, text string, buttons [][]Button) (int64, error) {
	req := map[string]any{
		"chat_id":                  chatID,
		"text":                     text,
		"disable_web_page_preview": true,
	}
	if len(buttons) > 0 {
		req["reply_markup"] = map[string]any{"inline_keyboard": buttons}
	}
	var msg Message
	if err := c.call(ctx, "sendMessage", req, &msg, 15*time.Second); err != nil {
		return 0, err
	}
	return msg.MessageID, nil
}

// EditMessage replaces the text and buttons of a message this bot sent.
// Passing no buttons removes the keyboard.
func (c *Client) EditMessage(ctx context.Context, chatID, messageID int64, text string, buttons [][]Button) error {
	if buttons == nil {
		buttons = [][]Button{}
	}
	req := map[string]any{
		"chat_id":                  chatID,
		"message_id":               messageID,
		"text":                     text,
		"disable_web_page_preview": true,
		"reply_markup":             map[string]any{"inline_keyboard": buttons},
	}
	return c.call(ctx, "editMessageText", req, nil, 15*time.Second)
}

// AnswerCallback acknowledges a button press, optionally with a short
// notice shown to the user. Telegram shows a spinner until this is called.
func (c *Client) AnswerCallback(ctx context.Context, callbackID, text string) error {
	req := map[string]any{"callback_query_id": callbackID}
	if text != "" {
		req["text"] = Truncate(text, 200)
	}
	return c.call(ctx, "answerCallbackQuery", req, nil, 15*time.Second)
}

// SendTyping shows "typing..." in chatID for a few seconds.
func (c *Client) SendTyping(ctx context.Context, chatID int64) error {
	return c.call(ctx, "sendChatAction", map[string]any{"chat_id": chatID, "action": "typing"}, nil, 15*time.Second)
}

// GetUpdates long-polls for updates with ids at or after offset, waiting
// up to wait for the first one. Only messages and button presses are
// asked for.
func (c *Client) GetUpdates(ctx context.Context, offset int64, wait time.Duration) ([]Update, error) {
	req := map[string]any{
		"offset":          offset,
		"timeout":         int(wait / time.Second),
		"allowed_updates": []string{"message", "callback_query"},
	}
	var updates []Update
	if err := c.call(ctx, "getUpdates", req, &updates, wait+15*time.Second); err != nil {
		return nil, err
	}
	return updates, nil
}

// APIError is an answer of the Bot API with ok false.
type APIError struct {
	Method      string
	Code        int
	Description string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("telegram %s: error %d: %s", e.Method, e.Code, e.Description)
}

// IsUnauthorized reports an answer that says the token is not valid
// (401) or the bot was blocked or removed (403 on a call that names a
// chat is the chat's; on getMe or getUpdates it is the bot's).
func IsUnauthorized(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Code == http.StatusUnauthorized
}

// IsConflict reports a 409: another program polls the same bot, or a
// webhook is set. Two readers of one bot take each other's updates.
func IsConflict(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Code == http.StatusConflict
}

type apiResponse struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
}

func (c *Client) call(ctx context.Context, method string, payload any, out any, timeout time.Duration) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("telegram %s: encode: %w", method, err)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/bot"+c.token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("telegram %s: build request", method)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		// The bot token is part of the URL, and net/http puts the URL in its
		// errors. Report the cause without it.
		return fmt.Errorf("telegram %s: %s", method, c.scrub(err))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("telegram %s: read response: %s", method, c.scrub(err))
	}
	var ar apiResponse
	if err := json.Unmarshal(raw, &ar); err != nil {
		return fmt.Errorf("telegram %s: status %d with a body that is not JSON", method, resp.StatusCode)
	}
	if !ar.OK {
		code := ar.ErrorCode
		if code == 0 {
			code = resp.StatusCode
		}
		return &APIError{Method: method, Code: code, Description: c.redact(Truncate(ar.Description, 200))}
	}
	if out != nil {
		if err := json.Unmarshal(ar.Result, out); err != nil {
			return fmt.Errorf("telegram %s: decode result: %w", method, err)
		}
	}
	return nil
}

// scrub reduces a transport error to its cause, dropping the request URL.
func (c *Client) scrub(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	}
	for {
		inner := errors.Unwrap(err)
		if inner == nil {
			break
		}
		err = inner
	}
	return c.redact(err.Error())
}

// redact removes the token from s, should a server or a transport ever
// repeat it.
func (c *Client) redact(s string) string {
	if c.token == "" {
		return s
	}
	return strings.ReplaceAll(s, c.token, "[token]")
}

// Len is the length of s as Telegram counts it: UTF-16 code units.
func Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// Truncate cuts s to at most limit UTF-16 code units, ending with an
// ellipsis when something was removed.
func Truncate(s string, limit int) string {
	if Len(s) <= limit {
		return s
	}
	if limit <= 1 {
		return ""
	}
	return Head(s, limit-1) + "…"
}

// Head returns the longest prefix of s that fits in limit UTF-16 code units
// without splitting a character.
func Head(s string, limit int) string {
	n := 0
	for i, r := range s {
		n += utf16.RuneLen(r)
		if n > limit {
			return s[:i]
		}
	}
	return s
}

// Split breaks text into pieces of at most limit UTF-16 code units,
// preferring to break at a line end.
func Split(text string, limit int) []string {
	var parts []string
	for Len(text) > limit {
		head := Head(text, limit)
		if i := strings.LastIndexByte(head, '\n'); i > len(head)/2 {
			head = head[:i+1]
		}
		parts = append(parts, strings.TrimRight(head, "\n"))
		text = text[len(head):]
	}
	if strings.TrimSpace(text) != "" || len(parts) == 0 {
		parts = append(parts, strings.TrimRight(text, "\n"))
	}
	return parts
}
