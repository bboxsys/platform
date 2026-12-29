package installation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/logger"
)

const usageRecordsPath = "/api/v1/ai/usage/records"

const (
	// usagePause is how long after a request without an answer no other is
	// sent: a recorder that closes, or that takes a record a call, does not
	// wait for a timeout each time.
	usagePause = 5 * time.Second
	// usageMaxPause bounds what a 429 may ask for.
	usageMaxPause = time.Minute
	// usageRefusedEvery is how often refused records are logged at most.
	usageRefusedEvery = time.Minute
)

// Usage is a usage.Publisher over POST /api/v1/ai/usage/records.
type Usage struct {
	// Log is told when the admin server stops taking records, when it takes
	// them again and of the records it refuses: counts and statuses, nothing
	// of a record. Set it before the first use; nil is silent.
	Log *logger.Logger

	o         ClientOptions
	publicKey string
	now       func() time.Time

	mu sync.Mutex
	// pause is until when no request is sent; away is since when none is
	// answered, zero while they are.
	pause, away time.Time
	// refused are the records refused since the last line about them, which
	// was written at refusedAt.
	refused   int
	refusedAt time.Time
}

// NewUsage is a usage.Publisher over that route. An error keeps the
// record in the recorder's outbox, which sends it again; a 400 is logged
// and is no error: the record is refused for what it is.
func NewUsage(o ClientOptions, publicKey string) *Usage {
	return &Usage{o: o, publicKey: publicKey, now: time.Now}
}

// PublicKey is the key the records are sent as.
func (u *Usage) PublicKey() string { return u.publicKey }

// Answers makes Usage a usage.AnsweringPublisher.
func (u *Usage) Answers() bool { return true }

// PublishRaw sends one record, or a heartbeat, with the subject a recorder
// publishes it on. nil says that the admin server has stored it.
func (u *Usage) PublishRaw(subject string, data []byte) error {
	if err := u.waiting(); err != nil {
		return err
	}
	const route = http.MethodPost + " " + usageRecordsPath
	ans, err := Send(context.Background(), u.o, Call{
		Method: http.MethodPost, Path: usageRecordsPath,
		Body: client.UsageRecordInput{Subject: subject, Data: json.RawMessage(data)},
	})
	if err != nil {
		if errors.Is(err, ErrUnavailable) {
			u.silent(usagePause, err)
		}
		return err
	}
	switch ans.Status {
	case http.StatusNoContent:
		u.answers()
		return nil
	case http.StatusBadRequest:
		u.answers()
		u.refuse(ans)
		return nil
	case http.StatusTooManyRequests:
		u.answers()
		u.rest(retryAfter(ans.Header.Get("Retry-After")))
	}
	return fmt.Errorf("%s: %w: status %d", route, ErrUnavailable, ans.Status)
}

// waiting is the error of a record while no request is sent.
func (u *Usage) waiting() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.now().Before(u.pause) {
		return fmt.Errorf("%s %s: %w: it is asked again soon", http.MethodPost, usageRecordsPath, ErrUnavailable)
	}
	return nil
}

func (u *Usage) rest(d time.Duration) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.pause = u.now().Add(d)
}

// silent begins a pause, and writes one line when the silence begins: an
// error line when the admin server refuses this process.
func (u *Usage) silent(d time.Duration, err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := u.now()
	u.pause = now.Add(d)
	if !u.away.IsZero() {
		return
	}
	u.away = now
	if u.Log == nil {
		return
	}
	line := u.Log.WarnE()
	var refused *RefusedError
	if errors.As(err, &refused) {
		line = u.Log.ErrorE().Int("status", refused.Status)
	}
	line.Str("service", "admin_server").Str("route", http.MethodPost+" "+usageRecordsPath).
		Msg("usage: the admin server does not take the records; they wait in the outbox")
}

// answers ends a silence, with one line.
func (u *Usage) answers() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.away.IsZero() {
		return
	}
	since := u.now().Sub(u.away)
	u.away = time.Time{}
	if u.Log != nil {
		u.Log.InfoE().Str("service", "admin_server").Int64("for_seconds", int64(since/time.Second)).
			Msg("usage: the admin server takes the records again")
	}
}

// refuse counts a record the admin server refused, and writes a line with
// the count at most once a minute. The reason is one word of the route's.
func (u *Usage) refuse(ans Answer) {
	var why struct {
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(ans.Body, &why)
	reason := ""
	for _, known := range []string{"subject", "size", "decode", "old"} {
		if why.Reason == known {
			reason = known
		}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.refused++
	now := u.now()
	if u.Log == nil || (!u.refusedAt.IsZero() && now.Sub(u.refusedAt) < usageRefusedEvery) {
		return
	}
	u.Log.WarnE().Str("service", "admin_server").Str("route", http.MethodPost+" "+usageRecordsPath).
		Str("reason", reason).Int("count", u.refused).Msg("usage: records refused; they are not sent again")
	u.refused, u.refusedAt = 0, now
}

// retryAfter reads a Retry-After in seconds: at least one, at most
// usageMaxPause.
func retryAfter(v string) time.Duration {
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return time.Second
	}
	return min(time.Duration(n)*time.Second, usageMaxPause)
}
