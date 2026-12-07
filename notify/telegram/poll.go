package telegram

import (
	"context"
	"time"
)

// PollOptions configures Poll.
type PollOptions struct {
	// Offset is the first update id to ask for: the last saved offset, or
	// zero for whatever Telegram still holds.
	Offset int64
	// SaveOffset records the next offset before its update is handled, so
	// an update is handled at most once: a crash can lose a button press
	// (the person presses again) but never runs one twice. An error is
	// passed to OnError and polling goes on. Optional.
	SaveOffset func(offset int64) error
	// Wait is the long-poll interval; zero means 30 s.
	Wait time.Duration
	// Backoff is the pause after a failed getUpdates; zero means 5 s.
	Backoff time.Duration
	// Handle is called for every update, in order, on Poll's goroutine.
	// A host that runs long work (an assistant turn) hands it to a
	// goroutine of its own so button presses keep arriving. Required.
	Handle func(ctx context.Context, u Update)
	// OnError receives a failed getUpdates or SaveOffset. Its errors never
	// carry the token. Optional.
	OnError func(err error)
}

// Poll long-polls the bot until ctx ends and returns ctx's error. A
// failed getUpdates waits Backoff and tries again; a 401 or a 409
// (IsUnauthorized, IsConflict) too, after OnError, since a token can be
// fixed and another reader can stop.
func Poll(ctx context.Context, c *Client, o PollOptions) error {
	wait := o.Wait
	if wait <= 0 {
		wait = 30 * time.Second
	}
	backoff := o.Backoff
	if backoff <= 0 {
		backoff = 5 * time.Second
	}
	offset := o.Offset
	for ctx.Err() == nil {
		updates, err := c.GetUpdates(ctx, offset, wait)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			if o.OnError != nil {
				o.OnError(err)
			}
			select {
			case <-ctx.Done():
			case <-time.After(backoff):
			}
			continue
		}
		if len(updates) == 0 && wait < time.Second {
			// Without long polling an empty answer comes back at once;
			// do not spin.
			select {
			case <-ctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
		}
		for _, u := range updates {
			offset = u.UpdateID + 1
			if o.SaveOffset != nil {
				if err := o.SaveOffset(offset); err != nil && o.OnError != nil {
					o.OnError(err)
				}
			}
			handle(ctx, o, u)
		}
	}
	return ctx.Err()
}

// handle runs Handle and keeps a panic in it from ending the poll.
func handle(ctx context.Context, o PollOptions, u Update) {
	defer func() {
		if v := recover(); v != nil && o.OnError != nil {
			o.OnError(&panicError{update: u.UpdateID})
		}
	}()
	o.Handle(ctx, u)
}

type panicError struct{ update int64 }

func (e *panicError) Error() string {
	return "telegram: the handler panicked on an update"
}
