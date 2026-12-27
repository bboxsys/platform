package logger

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLinesBeforeThePublisherArePublished: what a service logs while it
// starts reaches the log store once the publisher is attached, in order.
func TestLinesBeforeThePublisherArePublished(t *testing.T) {
	l := NewLogger("app", "svc")
	l.InfoE().Str("addr", ":1").Msg("first")
	l.Warn("second")
	pub := &fakePublisher{connected: true}
	l.AttachPublisher(pub, "svc", 100)
	got := pub.waitForEntries(2)
	require.Len(t, got, 2)
	assert.Equal(t, []string{"first", "second"}, []string{got[0].Message, got[1].Message})
	assert.Equal(t, ":1", got[0].Fields["addr"])
	assert.NotEmpty(t, got[0].Fields["writtenAt"], "a late entry says when it was written")
	l.Info("third")
	got = pub.waitForEntries(3)
	require.Len(t, got, 3)
	assert.NotContains(t, got[2].Fields, "writtenAt")
}

func TestLinesWhileDisconnectedArePublishedLater(t *testing.T) {
	l := NewLogger("app", "svc")
	pub := &fakePublisher{}
	l.AttachPublisher(pub, "svc", 100)
	l.Error("while away")
	assert.Empty(t, pub.entries())
	pub.connected = true
	l.Info("back")
	got := pub.waitForEntries(2)
	require.Len(t, got, 2)
	assert.ElementsMatch(t, []string{"while away", "back"}, []string{got[0].Message, got[1].Message})
}

func TestKeptLinesAreBoundedAndTheLossIsSaid(t *testing.T) {
	l := NewLogger("app", "svc")
	for i := range maxPendingEvents + 5 {
		l.Info(fmt.Sprintf("line %d", i))
	}
	pub := &fakePublisher{connected: true}
	l.AttachPublisher(pub, "svc", 1000)
	got := pub.waitForEntries(maxPendingEvents + 1)
	require.Len(t, got, maxPendingEvents+1)
	assert.Equal(t, "warn", got[0].Level)
	assert.EqualValues(t, 5, got[0].Fields["count"])
	assert.Equal(t, "line 5", got[1].Message)
}

func TestLinesOverTheRateAreCounted(t *testing.T) {
	l := NewLogger("app", "svc")
	pub := &fakePublisher{connected: true}
	l.AttachPublisher(pub, "svc", 3)
	for range 10 {
		l.Info("burst")
	}
	time.Sleep(1100 * time.Millisecond)
	l.Info("next window")
	got := pub.waitForEntries(5)
	require.Len(t, got, 5)
	n := 0
	for _, e := range got {
		if e.Message == "logger: lines not published" {
			n++
			assert.EqualValues(t, 7, e.Fields["count"])
		}
	}
	assert.Equal(t, 1, n)
}

type flushingPublisher struct {
	fakePublisher
	flushed int
}

func (f *flushingPublisher) Flush(time.Duration) error { f.flushed = len(f.entries()); return nil }

// TestAFatalLineLeavesBeforeTheExit writes the event zerolog writes before
// it ends the process: it is published and flushed when Write returns.
func TestAFatalLineLeavesBeforeTheExit(t *testing.T) {
	cw := newCaptureWriter("svc")
	pub := &flushingPublisher{fakePublisher: fakePublisher{connected: true}}
	cw.attach(pub, "svc", 1)
	_, err := cw.Write([]byte(`{"level":"info","message":"uses up the rate"}`))
	require.NoError(t, err)
	pub.waitForEntries(1)
	_, err = cw.Write([]byte(`{"level":"fatal","message":"the end"}`))
	require.NoError(t, err)
	assert.Equal(t, 2, pub.flushed)
	assert.Equal(t, "fatal", pub.entries()[1].Level)
}
