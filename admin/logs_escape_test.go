package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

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

// A cut entry fits the cap even when its strings are of characters JSON
// escapes: the cuts are measured on the JSON, where '<', '>' and '&' take
// six bytes each.
func TestCollectCutsAnEntryOfEscapedCharactersToTheCap(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{})
	defer ls.Close()
	key := testSenderKey(t)

	e := &logentry.LogEntry{
		Service:   "svc",
		Level:     strings.Repeat("<", 2000),
		Message:   strings.Repeat("<", 100000),
		Component: strings.Repeat(">", 2000),
		Hostname:  strings.Repeat("&", 2000),
	}
	require.NoError(t, ls.Collect("A", "sys.log.svc."+key, entryJSON(t, e)))
	all := allEntries(t, ls)
	require.Len(t, all, 1)
	require.True(t, all[0].Truncated)
	raw, err := json.Marshal(all[0])
	require.NoError(t, err)
	require.LessOrEqual(t, len(raw), logentry.MaxEntryBytes, "a cut entry is %d bytes of JSON", len(raw))
	require.LessOrEqual(t, largestStoredValue(t, ls), logentry.MaxEntryBytes)
}

func TestCutJSONMeasuresTheEncoding(t *testing.T) {
	for _, s := range []string{
		"plain text",
		strings.Repeat("<>&", 50),
		strings.Repeat("\"\\\n\t\r", 40),
		strings.Repeat("\x01\x1f", 40),
		strings.Repeat("\u00e9\u2028\u2029\U0001F600", 30),
		strings.Repeat("a\xffb", 40),
	} {
		for n := 0; n <= 200; n++ {
			cut := cutJSON(s, n)
			require.True(t, strings.HasPrefix(s, cut))
			b, err := json.Marshal(cut)
			require.NoError(t, err)
			require.LessOrEqual(t, len(b)-2, n, "%q cut to %d", s, n)
			if cut != s {
				next := s[:len(cut)+1]
				for !utf8.ValidString(next) && len(next) < len(s) && len(next)-len(cut) < 4 {
					next = s[:len(next)+1]
				}
				b, _ = json.Marshal(next)
				require.Greater(t, len(b)-2, n, "%q cut to %d stops early", s, n)
			}
		}
	}
}

// A search folds as strings.ToLower does: U+212A (KELVIN SIGN) is a 'k' and
// U+0130 an 'i', in the raw prefilter as in the match.
func TestSearchFoldsAsToLowerDoes(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{})
	defer ls.Close()
	// An id without a K or k (ids of 2026 begin 01K, which would let the
	// prefilter pass by chance; the rest of a real id may or may not hold one).
	now := time.UnixMilli(1000)
	require.NotContains(t, strings.ToLower(testLogID(now, 1)), "k")
	require.NoError(t, ls.PutLogEntry(&logentry.LogEntry{
		ID: testLogID(now, 1), Timestamp: now.UnixMilli(),
		Service: "svc", Level: "info", Message: "K",
	}))
	// The old match: strings.Contains(strings.ToLower(message), strings.ToLower(search)).
	require.True(t, strings.Contains(strings.ToLower("K"), "k"))

	got, _, err := ls.GetLogEntries(&LogQuery{Search: "k"})
	require.NoError(t, err)
	require.Len(t, got, 1, "search k")
	n, err := ls.GetLogEntriesCount(&LogQuery{Search: "K"})
	require.NoError(t, err)
	require.Equal(t, 1, n, "count search K")
}

func TestContainsFoldKnowsEveryFoldIntoASCII(t *testing.T) {
	for r := rune(utf8.RuneSelf); r <= unicode.MaxRune; r++ {
		if !utf8.ValidRune(r) {
			continue
		}
		lower := strings.ToLower(string(r))
		if lower[0] >= utf8.RuneSelf {
			continue
		}
		require.True(t, containsFold([]byte("x"+string(r)+"y"), []byte("x"+lower+"y")), "%U folds into %q", r, lower)
	}
	require.True(t, containsFold([]byte("{\"message\":\"Ok \u0130D\"}"), []byte("ok id")))
	require.False(t, containsFold([]byte("\u212a"), []byte("kk")))
	require.False(t, containsFold([]byte("\u0131"), []byte("i")))
	require.True(t, containsFold([]byte("abc"), nil))
}
