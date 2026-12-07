# Telegram, two-factor codes and turns for a host

The platform half of Brian's K6.5 ("Telegram as admin access to Brian";
Brian's `docs/k65-contract.md` is the other half). A host runs one
Telegram bot that talks, in private chats, to users of its admin who
linked their Telegram account, and answers them with the admin's
assistant as that user. Writes wait for a button press and a second
factor.

What the platform gives a host:

1. `notify/telegram`: the Bot API client, the sender check, the poller,
   and a fake Bot API for tests (`notify/telegram/telegramtest`).
2. Telegram links in the admin: a one-time code made in a console, spent
   with `/start CODE`, and the lookups a host needs.
3. TOTP: enrolment in the admin console and `VerifyTOTP` for a host.
4. `AdminServer.UserToken`: a short-lived token of a user, for the host
   alone.
5. `ai.Service.Turn`: one assistant turn for a caller, with a per-call
   approval hook; `apitool.Describe` to show what a tool call would send.
6. `gateway.Server.Spend`: every identity's spend against its budget.

Released as platform v0.36.0. Nothing here changes a sign-in: the console
login has no second factor yet.

## 1. notify/telegram

Built with this document (the dispatcher's client in the command center,
generalised). Messages are plain text, never a parse mode.

```go
c := telegram.New(apiURL, token)                 // "" is https://api.telegram.org
c.GetMe(ctx) (telegram.User, error)              // the bot's id and username
c.SetCommands(ctx, []telegram.Command) error     // the command menu
c.SendMessage(ctx, chatID, text, buttons) (messageID int64, error)
c.EditMessage(ctx, chatID, messageID, text, buttons) error   // nil buttons remove the keyboard
c.AnswerCallback(ctx, callbackID, notice) error
c.SendTyping(ctx, chatID) error
c.GetUpdates(ctx, offset, wait) ([]telegram.Update, error)
telegram.Poll(ctx, c, telegram.PollOptions{Offset, SaveOffset, Wait, Handle, OnError})
telegram.Private(u) (from telegram.User, chatID int64, ok bool)
telegram.Sender(u) int64
telegram.Split(text, telegram.MaxMessageLen), Truncate, Len
telegram.IsUnauthorized(err), IsConflict(err), *telegram.APIError
```

- **The sender check.** `Private` accepts a message only from a person
  (not a bot) in a private chat that is their own (chat id equals sender
  id), and a button press only by that person on a message in that chat.
  A host answers nothing else. It checks the sender, never the chat alone
  (the dispatcher's client checked the chat, so in a group any member
  could approve).
- **At most once.** `Poll` saves the next offset before it hands an
  update over: a crash can lose a press, never run one twice. A panic in
  `Handle` is reported to `OnError` and polling goes on.
- **One reader per bot.** Two programs polling one bot take each other's
  updates; Telegram answers the second 409 (`IsConflict`). A token has
  one host.
- **The token.** It is in every request URL. No error of the package
  carries it: transport errors are reduced to their cause, an API
  description is redacted. A host never logs it.
- **The fake.** `telegramtest.NewServer(token, username)` serves the
  methods above for one token (401 for another), long polling with
  offsets, Telegram's limits (4096 units, 64 bytes of callback data), and
  plays the person: `Send`, `SendIn` (a group), `Press`, `Sent`, `SentTo`,
  `Answers`, `WaitFor`, `Pending`. The same helpers are served under
  `/_test/` for a process driven by hand; `telegramtest.New` returns one
  that is not listening, for a host that serves `Handler` itself.

## 2. Telegram links

A link ties one Telegram user (numeric id) to one user of the admin, both
ways unique. The admin keeps them in its store; a host enables them.

```go
adminServer.EnableTelegram(admin.TelegramOptions{
    // MayLink decides who may make a link code; nil is super
    // administrators (users of the admin account) only.
    MayLink func(u *user.User) bool,
}) error
adminServer.SetTelegramBot(username string)   // shown to the console once getMe answered
adminServer.RedeemTelegramCode(code string, tg telegram.User) (admin.TelegramLink, error)
adminServer.TelegramLinkFor(telegramUserID int64) (admin.TelegramLink, bool, error)
adminServer.TelegramLinks() ([]admin.TelegramLink, error)
adminServer.UnlinkTelegram(telegramUserID int64) error

type TelegramLink struct {
    AccountID        string    `json:"account_id"`
    UserID           string    `json:"user_id"`        // as GetUserByID takes it
    PublicKey        string    `json:"-"`              // the user's public key: ai.Caller.UserID
    Email            string    `json:"email"`
    TelegramUserID   int64     `json:"telegram_user_id"`
    TelegramUsername string    `json:"telegram_username,omitempty"`
    LinkedAt         time.Time `json:"linked_at"`
}
```

Call `EnableTelegram` before `Start`, as `StartAI`. Without it the routes
answer 404 and the methods `admin.ErrTelegramDisabled`.

**Routes**, every one tagged `Auth` in `openapi.json` (never an assistant
tool, never on `/mcp`) and listed in `aiDeniedRoutes`:

| Route | Who | Answer |
|-------|-----|--------|
| `GET /api/v1/telegram` | any signed-in user | `{"enabled", "bot_username", "may_link", "link": TelegramLink or null, "code_expires_at": time or null}` |
| `POST /api/v1/telegram/codes` | a user `MayLink` allows (403 otherwise) | 201 `{"code", "expires_at", "bot_username", "start_url"}`; `start_url` is `https://t.me/{bot}?start={code}` when the bot's name is known |
| `DELETE /api/v1/telegram/link` | the caller | 204; unlinks the caller (204 when there was none) |
| `GET /api/v1/telegram/links` | super administrators | every link, sorted by email |
| `DELETE /api/v1/telegram/links/{telegramUserID}` | super administrators | 204, 404 when unknown |

- **The code.** 10 characters of `ABCDEFGHJKMNPQRSTUVWXYZ23456789`, from
  `crypto/rand`, valid 10 minutes, spent once. The store keeps its
  SHA-256 alone. A user has at most one open code: a new one replaces it.
  The code is in the answer of `POST` and nowhere else (no log, no list).
- **Redeem.** `RedeemTelegramCode` spends the code and links its user to
  `tg`, replacing that user's earlier link and any link `tg` had to
  another user. An unknown, expired or spent code is
  `admin.ErrTelegramCode`, all alike. Five failed redeems by one Telegram
  id within 10 minutes make the next ones `admin.ErrTelegramRateLimited`
  until the 10 minutes pass. `MayLink` is checked again at redeem.
- **Lookups.** `TelegramLinkFor` and `TelegramLinks` leave out (and
  delete) a link whose user no longer exists or no longer passes
  `MayLink`. Deleting a user deletes their link and code.
- **Audit.** Link, unlink and redeem are logged with the user's id and
  the Telegram id: never the code.

## 3. TOTP

RFC 6238: SHA-1, 6 digits, 30-second steps, one step either side
accepted. The secret is 20 random bytes, sealed with the store's secrets
key (`secretBox`) like API token secrets, read only by `VerifyTOTP`.

**Routes**, tagged `Auth`, in `aiDeniedRoutes`:

| Route | Answer |
|-------|--------|
| `GET /api/v1/users/me/totp` | `{"enrolled": bool, "enrolled_at": time or null, "pending": bool}` |
| `POST /api/v1/users/me/totp` | 201 `{"secret" (base32), "otpauth_uri", "qr_png" (base64 PNG), "expires_at"}`: a pending enrolment, valid 10 minutes, replacing an earlier pending one; 409 when enrolled |
| `POST /api/v1/users/me/totp/confirm` `{"code"}` | 204 when the code matches the pending secret, which becomes the user's; 400 otherwise |
| `POST /api/v1/users/me/totp/remove` `{"code"}` | 204 with a current code; 400 otherwise |
| `DELETE /api/v1/users/{id}/totp` | 204; an administrator of the user's account or a super administrator removes another user's enrolment (for a lost device) |

The `otpauth_uri` is `otpauth://totp/{issuer}:{email}?secret=...&issuer={issuer}&digits=6&period=30`,
the issuer the host's branding name (`HostBranding`), else "Black Box".
The secret is shown at `POST` only, never again.

**For a host:**

```go
adminServer.TOTPEnrolled(accountID, userID string) (bool, error)
adminServer.VerifyTOTP(accountID, userID, code string) error
// nil, admin.ErrTOTPNotEnrolled, admin.ErrTOTPInvalid, admin.ErrTOTPRateLimited
```

- A step that verified once is refused after (a code is used once).
- Five failures for one user within 15 minutes refuse every code, right
  or wrong, for the next 15 minutes (`ErrTOTPRateLimited`); the routes
  that take a code count toward it too.
- Never logged or returned: the secret, a code, the URI, the PNG. Log
  lines name the user and the outcome.

**The console.** The admin SPA's own profile page (where a user changes
their password) gets a "Two-factor" card: the state, "Set up" (the QR
code, the secret to copy, a field for the first code), "Remove" (asks for
a code). An administrator's user inspector gets "Reset two-factor". No
kit component: Brian links to this page.

## 4. A user's token for the host

```go
adminServer.UserToken(accountID, userID string, ttl time.Duration) (string, error)
```

A user JWT exactly like a sign-in's (same claims, roles and issuer,
signed by the account key), valid `ttl`, which must be more than zero and
at most one hour. For a process that hosts the admin and acts as a user
it has already authenticated another way (Brian's bot, for a linked
Telegram user). It is a method, never a route, and never an assistant
tool. It does not write the user record, the activity or a login count,
and never logs the token. An unknown user is an error; so is a user whose
account is gone.

## 5. One turn of the assistant

```go
func (s *ai.Service) Turn(ctx context.Context, caller ai.Caller, in ai.TurnRequest) (ai.TurnResult, error)

type TurnRequest struct {   // ai.TurnInput is the provider's model request
    SessionID    string   // continue this session of the caller; "" creates one
    Title        string   // a new session's title
    Model        string   // a new session's model, one the service offers the caller; "" is the default
    Prompt       string   // required
    Instructions []string // appended to the system prompt; keep them the same for a session
    Plain        bool     // the client shows plain text: no chart guidance
    // Tools rewrites this run's tools (drop some, wrap others); nil keeps them.
    Tools   func([]ai.Tool) []ai.Tool
    // Approve decides each call of a tool that is not read-only and not in
    // ServiceOptions.AllowTools; AllowWrites is not consulted. It may block
    // (a button press) until ctx ends; a call approved after ctx ended is
    // refused all the same. nil keeps the service's policy.
    Approve func(ctx context.Context, call ai.ToolCall, t ai.Tool) bool
    // Emit receives every event of the run, in order, on the goroutine
    // that called Turn. Optional.
    Emit func(ai.Event)
}

type TurnResult struct {
    SessionID  string
    Text       string   // the run's final answer: the text of its last assistant message
    StopReason string
    Usage      ai.Usage // summed over the run
    ToolCalls  int
    Error      string   // the run's error event, if any
}
```

The same session store, lock, setup timeout, dangling-call repair, usage
record and persistence as `SendMessage`: a Telegram conversation is an
ordinary session of the user and shows in the console's history.
Errors before a run: `ai.ErrSessionBusy` (a run in progress),
`ai.ErrSessionNotFound` (not the caller's), `ai.ErrNoModelCredential`
(no model credential, or `Model` not offered; its text is the
`ai.ErrNoModel` message, which stays a string), a setup failure; a run
that fails reports it in `Error` with a nil error. `SendMessage` is
unchanged. The admin's service is `AdminServer.AI()`. `docs/AI.md`
section 20 is the reference.

```go
func apitool.Describe(t ai.Tool, input json.RawMessage) (apitool.Request, bool)

type Request struct {
    Method string
    Path   string     // as the tool would dispatch it: template filled, segments escaped
    Query  url.Values
    Body   json.RawMessage
}
```

What a call of an API tool (from `FromOpenAPI`, or `NewRequestTool`'s
`api_request`) would send, through whatever wrapping the admin and
`instance` apply (a wrapper implements `Unwrap() ai.Tool`); false for any
other tool and for input the tool would refuse. For an approval that
shows the exact request.

## 6. Spend for a host

```go
func (s *gateway.Server) Spend(now time.Time) ([]gateway.SpendInfo, error)
```

What `GET /api/v1/gateway/spend` answers an administrator: every identity
with spend in the month of `now` or a budget on its grant, with its
effective budget and source, sorted by identity.

## Streams

- **P1, the assistant and the host.** `ai.Service.Turn` with tests
  (approval called for writes only, blocking, a refused call, `Tools`,
  `Plain`, busy, another caller's session), `apitool.Describe`,
  `AdminServer.UserToken`, `gateway.Server.Spend`; `docs/AI.md` and
  `docs/DEVELOPER.md` sections.
- **P2, the admin.** Telegram links and TOTP: store records, routes,
  `openapi.json`, `aiDeniedRoutes`, host methods, rate limits, the
  profile page's Two-factor card and the reset in the user inspector,
  tests for every route and caller kind.

`notify/telegram` is built.
