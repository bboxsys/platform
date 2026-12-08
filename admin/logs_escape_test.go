package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/logentry"
	"github.com/bboxsys/platform/logger"
	"github.com/dgraph-io/badger/v4"
	"github.com/stretchr/testify/require"
)

// accessLinePublisher keeps what a logger publishes, as the hub's NATS
// connection would carry it to the collector.
type accessLinePublisher struct {
	mu   sync.Mutex
	msgs []struct {
		subject string
		data    []byte
	}
}

func (p *accessLinePublisher) PublishRaw(subject string, data []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.msgs = append(p.msgs, struct {
		subject string
		data    []byte
	}{subject, append([]byte(nil), data...)})
	return nil
}

func (p *accessLinePublisher) IsConnected() bool { return true }

// largestStoredValue is the largest value under log: in the store.
func largestStoredValue(t *testing.T, ls *LogStore) int {
	t.Helper()
	largest := 0
	require.NoError(t, ls.Store.DB.View(func(txn *badger.Txn) error {
		it := txn.NewIterator(badger.DefaultIteratorOptions)
		defer it.Close()
		p := []byte(logKeyPrefix)
		for it.Seek(p); it.ValidForPrefix(p); it.Next() {
			if n := int(it.Item().ValueSize()); n > largest {
				largest = n
			}
		}
		return nil
	}))
	return largest
}

// An access line for a long path is stored under 4 kB even when the path
// is made of characters JSON escapes: '&' is legal in a path and kept by
// EscapedPath, and JSON writes it as six bytes.
func TestAnAccessLineOfALongPathIsStoredUnder4kB(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{})
	defer ls.Close()

	pub := &accessLinePublisher{}
	l := logger.NewLogger("acme", "svc")
	l.AttachPublisher(pub, "svc", 100)

	// A route with one variable segment, as /api/v1/invitations/{invitation}.
	path := "/api/v1/invitations/" + strings.Repeat("&", 900000)
	l.LogRequest(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))

	var subject string
	var data []byte
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && data == nil {
		pub.mu.Lock()
		for _, m := range pub.msgs {
			var e logentry.LogEntry
			if json.Unmarshal(m.data, &e) == nil && e.Message == "http request" {
				subject, data = m.subject, m.data
			}
		}
		pub.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	require.NotNil(t, data, "no access line published")

	require.NoError(t, ls.Collect("ADMIN", subject, data))
	got := largestStoredValue(t, ls)
	require.LessOrEqual(t, got, 4096, "the stored access line is %d bytes; done-when: no entry over 4 kB", got)
}
