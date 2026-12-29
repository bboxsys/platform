package storemetrics

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/store"
	"github.com/stretchr/testify/require"
)

// TestStopWaitsForACollection: once Stop has returned a host closes its
// stores, and reading one that is closed ends the process. A second Stop, and
// one of a publisher that never started, return at once.
func TestStopWaitsForACollection(t *testing.T) {
	mc, err := messenger.NewClient(&messenger.ClientOptions{Application: "unit_testing", Component: "metrics", ControllerURL: "nats://127.0.0.1:1"})
	require.NoError(t, err)
	defer mc.Close()
	l := logger.NewLogger("unit_testing", "metrics")
	for range 15 {
		stores := []StoreInfo{}
		for _, name := range []string{"a.db", "b.db", "c.db"} {
			s, err := store.NewStore(&store.Options{Location: filepath.Join(t.TempDir(), name), Application: "unit_testing", Component: name})
			require.NoError(t, err)
			stores = append(stores, StoreInfo{Name: name, Store: s})
		}
		p := NewPublisher("unit_testing", stores, time.Millisecond, mc, l)
		p.Start()
		time.Sleep(3 * time.Millisecond)
		p.Stop()
		for _, s := range stores {
			require.NoError(t, s.Store.Close())
		}
		p.Stop()
	}
	NewPublisher("unit_testing", nil, time.Hour, mc, l).Stop()
}
