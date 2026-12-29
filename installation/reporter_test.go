package installation

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func startReporter(t *testing.T, o ReporterOptions) *Reporter {
	t.Helper()
	r := NewReporter(o)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return r
}

func TestANudgeReportsWithinASecondAndNudgesAreOneReport(t *testing.T) {
	f := newFakeAdmin(t)
	var collected atomic.Int32
	answers := make(chan string, 16)
	r := startReporter(t, ReporterOptions{
		AdminURL: f.URL, Client: f.Client(), Account: f.id, Version: "v1.2.3", Every: time.Hour,
		Token:    func() (string, error) { return "a-token", nil },
		Collect:  func() json.RawMessage { collected.Add(1); return json.RawMessage(`{"ready":true}`) },
		Answered: func(a json.RawMessage, _ time.Time) { answers <- string(a) },
	})
	assert.Equal(t, `{"seen":true}`, <-answers, "the first at once")
	began := time.Now()
	for range 100 {
		r.Nudge()
	}
	<-answers
	assert.Less(t, time.Since(began), 2*time.Second)
	time.Sleep(700 * time.Millisecond)
	assert.EqualValues(t, 2, collected.Load())
	f.mu.Lock()
	defer f.mu.Unlock()
	require.Len(t, f.reports, 2)
	assert.Equal(t, "v1.2.3", f.reports[0].Version)
	assert.JSONEq(t, `{"ready":true}`, string(f.reports[0].Product))
}

func TestAnAdminServerThatStopsAnsweringIsSaidOnce(t *testing.T) {
	f := newFakeAdmin(t)
	log, said := newLines(t)
	var answered atomic.Int32
	startReporter(t, ReporterOptions{
		AdminURL: f.URL, Client: f.Client(), Account: f.id, Process: "library", Every: 5 * time.Millisecond, Log: log,
		Token:    func() (string, error) { return "a-token", nil },
		Answered: func(json.RawMessage, time.Time) { answered.Add(1) },
	})
	require.Eventually(t, func() bool { return answered.Load() > 0 }, 5*time.Second, time.Millisecond)
	f.set(func() { f.always = http.StatusBadGateway; f.requests = nil })
	require.Eventually(t, func() bool { return f.asked(statusPath) >= 5 }, 5*time.Second, time.Millisecond)
	f.set(func() { f.always = 0 })
	require.Eventually(t, func() bool { return said.count("the admin server answers again") == 1 }, 5*time.Second, time.Millisecond)
	assert.Equal(t, 1, said.count(`"message":"installation: the admin server does not answer"`))

	// A refusal is about this process: an error line, once.
	f.set(func() { f.always = http.StatusForbidden; f.requests = nil })
	require.Eventually(t, func() bool { return f.asked(statusPath) >= 5 }, 5*time.Second, time.Millisecond)
	assert.Equal(t, 1, said.count("does not take this process's report"))
	assert.Equal(t, 1, said.count(`"level":"error"`))
	assert.NotContains(t, said.all(), "a-token")
}
