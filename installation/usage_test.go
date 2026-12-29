package installation

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/platform/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var _ usage.Publisher = (*Usage)(nil)

type usageLines struct {
	mu  sync.Mutex
	all []string
}

func (l *usageLines) PublishRaw(_ string, data []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all = append(l.all, string(data))
	return nil
}
func (l *usageLines) IsConnected() bool { return true }
func (l *usageLines) PublicKey() string { return "UTEST" }
func (l *usageLines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.all, "\n")
}

// usageTest is a Usage on a clock, over a service whose answer is set.
type usageTest struct {
	*Usage
	mu     sync.Mutex
	answer http.HandlerFunc
	bodies []string
	clock  time.Time
	logs   *usageLines
}

func (u *usageTest) set(h http.HandlerFunc) { u.mu.Lock(); defer u.mu.Unlock(); u.answer = h }
func (u *usageTest) sent() int              { u.mu.Lock(); defer u.mu.Unlock(); return len(u.bodies) }

func newUsageTest(t *testing.T) *usageTest {
	t.Helper()
	u := &usageTest{answer: says(204, ""), clock: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), logs: &usageLines{}}
	u.Usage = NewUsage(answering(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.bodies = append(u.bodies, string(raw))
		h := u.answer
		u.mu.Unlock()
		h(w, r)
	}), "UKEY")
	u.now = func() time.Time { return u.clock }
	u.Log = logger.NewLogger("unit_testing", "gateway")
	u.Log.AttachPublisher(u.logs, "gateway", 1_000_000)
	return u
}

func (u *usageTest) publish() error {
	return u.PublishRaw("sys.ai.usage.gateway.UKEY", []byte(`{"id":"01","notional":true}`))
}

func TestARecordIsDoneOnlyWhenTheAdminServerHasIt(t *testing.T) {
	u := newUsageTest(t)
	require.NoError(t, u.publish())
	assert.Equal(t, `{"subject":"sys.ai.usage.gateway.UKEY","data":{"id":"01","notional":true}}`, u.bodies[0])
	for _, status := range []int{200, 202, 302, 401, 403, 404, 405, 409, 413, 429, 500, 501, 503} {
		u.set(says(status, ""))
		assert.ErrorIs(t, u.publish(), ErrUnavailable, "%d", status)
		u.clock = u.clock.Add(usageMaxPause)
	}
	u.set(says(400, `{"error":"the record is refused","reason":"old"}`))
	assert.NoError(t, u.publish(), "another try would end the same")
}

func TestASilentAdminServerIsNotAskedForEachRecord(t *testing.T) {
	u := newUsageTest(t)
	u.set(says(503, ""))
	for range 300 {
		require.ErrorIs(t, u.publish(), ErrUnavailable)
	}
	assert.Equal(t, 1, u.sent())
	u.clock = u.clock.Add(usagePause)
	require.ErrorIs(t, u.publish(), ErrUnavailable)
	assert.Equal(t, 2, u.sent())
	u.set(says(204, ""))
	u.clock = u.clock.Add(usagePause)
	require.NoError(t, u.publish())
	require.Eventually(t, func() bool { return strings.Contains(u.logs.String(), "takes the records again") }, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, 1, strings.Count(u.logs.String(), "does not take the records"))
	assert.Contains(t, u.logs.String(), `"for_seconds":10`)

	// Over the rate, it waits as long as it is told.
	u.set(func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Retry-After", "3"); w.WriteHeader(429) })
	require.Error(t, u.publish())
	n := u.sent()
	u.set(says(204, ""))
	require.Error(t, u.publish())
	assert.Equal(t, n, u.sent())
	u.clock = u.clock.Add(3 * time.Second)
	require.NoError(t, u.publish())
}

func TestRefusedRecordsAreALineAMinute(t *testing.T) {
	u := newUsageTest(t)
	u.set(says(400, `{"error":"the record is refused","reason":"old"}`))
	for range 10 {
		require.NoError(t, u.publish())
	}
	u.clock = u.clock.Add(usageRefusedEvery)
	u.set(says(400, `{"reason":"a word\nof its own"}`))
	require.NoError(t, u.publish())
	require.Eventually(t, func() bool { return strings.Count(u.logs.String(), "records refused") == 2 }, 5*time.Second, 5*time.Millisecond)
	logs := u.logs.String()
	assert.Contains(t, logs, `"count":1,`)
	assert.Contains(t, logs, `"count":10,`)
	assert.Contains(t, logs, `"reason":"old"`)
	assert.NotContains(t, logs, "of its own")
	for _, secret := range []string{"own-bearer", "127.0.0.1", "notional"} {
		assert.NotContains(t, logs, secret)
	}
}
