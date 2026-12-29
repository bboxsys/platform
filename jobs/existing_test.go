package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/workqueue"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// twoClients is a server with an account of two clients: the host, which may
// do everything, and the worker, which has publish and its own inbox.
type twoClients struct {
	host, worker *nats.Conn
	js           jetstream.JetStream // the host's

	mu         sync.Mutex
	violations []string
}

const workerInbox = "_INBOX.worker"

func newTwoClients(t *testing.T, domain string, publish []string) *twoClients {
	t.Helper()
	srv, err := natsd.NewServer(&natsd.Options{Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true, JetStream: true, JetStreamDomain: domain, StoreDir: t.TempDir(),
		Users: []*natsd.User{{Username: "host", Password: "made-up"}, {Username: "worker", Password: "made-up", Permissions: &natsd.Permissions{
			Publish:   &natsd.SubjectPermission{Allow: publish},
			Subscribe: &natsd.SubjectPermission{Allow: []string{workerInbox + ".>", ChangedSubject, CancelPrefix + ">"}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats server did not start")
	}
	t.Cleanup(func() { srv.Shutdown(); srv.WaitForShutdown() })
	c := &twoClients{}
	if c.host, err = nats.Connect(srv.ClientURL(), nats.UserInfo("host", "made-up")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.host.Close)
	c.worker, err = nats.Connect(srv.ClientURL(), nats.UserInfo("worker", "made-up"), nats.CustomInboxPrefix(workerInbox),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			c.mu.Lock()
			c.violations = append(c.violations, err.Error())
			c.mu.Unlock()
		}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.worker.Close)
	if domain != "" {
		c.js, err = jetstream.NewWithDomain(c.host, domain)
	} else {
		c.js, err = jetstream.New(c.host)
	}
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// refused takes what the server refused the worker since the last time.
func (c *twoClients) refused() []string {
	_ = c.worker.FlushTimeout(5 * time.Second)
	time.Sleep(50 * time.Millisecond) // the error handler is a goroutine's
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.violations
	c.violations = nil
	return out
}

func eachDomain(t *testing.T, f func(t *testing.T, domain string)) {
	for _, domain := range []string{"", "work"} {
		t.Run("domain "+domain, func(t *testing.T) { f(t, domain) })
	}
}

// A service with Config.Existing does its whole work on PublishSubjects, on
// the stream and the bucket Ensure made, and makes neither itself.
func TestAServiceRunsOnStreamsAnotherMakes(t *testing.T) {
	eachDomain(t, func(t *testing.T, domain string) {
		c := newTwoClients(t, domain, PublishSubjects(domain))
		cfg := Config{Domain: domain, Existing: true, Logger: quiet(), SweepEvery: time.Hour, ReconcileEvery: time.Hour}
		missing := func(what string) {
			t.Helper()
			if s, err := New(ctx(t), c.worker, cfg); !errors.Is(err, workqueue.ErrStreamNotReady) {
				if s != nil {
					s.Close()
				}
				t.Fatalf("%s: %v", what, err)
			}
		}
		missing("without a stream")
		if _, err := workqueue.New(ctx(t), c.host, queueConfig(Config{Domain: domain, Logger: quiet()})); err != nil {
			t.Fatal(err)
		}
		missing("without the bucket")
		if err := Ensure(ctx(t), c.host, Config{Domain: domain}); err != nil {
			t.Fatal(err)
		}

		s, err := New(ctx(t), c.worker, cfg)
		if err != nil {
			t.Fatalf("%v (%v)", err, c.refused())
		}
		t.Cleanup(s.Close)
		register(t, s, Kind{Name: "test.run"})
		register(t, s, Kind{Name: "test.write", Approval: true})
		run := func(ctx context.Context, j *Job) (json.RawMessage, error) {
			j.Progress(50, "half")
			return json.RawMessage(`{"ok":true}`), nil
		}
		work(t, s, "test.run", run)
		work(t, s, "test.write", run)
		first := submit(t, s, "test.run", "x")
		waitState(t, s, first.ID, StateSucceeded)
		decided := submit(t, s, "test.write", "x")
		if _, err := s.Decide(ctx(t), decided.ID, Decision{Approved: true, By: "U1"}); err != nil {
			t.Fatal(err)
		}
		waitState(t, s, decided.ID, StateSucceeded)
		if _, err := s.Cancel(ctx(t), submit(t, s, "test.write", "x").ID, "U1"); err != nil {
			t.Fatal(err)
		}
		keyed := Request{Kind: "test.write", Payload: json.RawMessage(`{"say":"x"}`), Requester: "U1", Key: "once"}
		one, err := s.Submit(ctx(t), keyed)
		if err != nil {
			t.Fatal(err)
		}
		if again, err := s.Submit(ctx(t), keyed); err != nil || again.ID != one.ID {
			t.Fatalf("the same key: %+v, %v", again, err)
		}
		if page, err := s.List(ctx(t), Filter{}); err != nil || len(page.Jobs) != 4 {
			t.Fatalf("the list: %+v, %v", page, err)
		}
		if _, err := s.Get(ctx(t), strings.Repeat("0", 26)); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a job that is not there: %v", err)
		}
		s.Sweep(ctx(t))
		if _, err := s.outstanding(ctx(t)); err != nil {
			t.Fatal(err)
		}
		if got := c.refused(); len(got) > 0 {
			t.Errorf("refused: %v", got)
		}
	})
}

// Ensure makes what New makes, and leaves it alone the next time.
func TestEnsureMakesWhatNewMakes(t *testing.T) {
	configs := func(open func(nc *nats.Conn)) (out []jetstream.StreamConfig) {
		c := newTwoClients(t, "", nil)
		open(c.host)
		for _, name := range []string{StreamName, bucketStream} {
			s, err := c.js.Stream(ctx(t), name)
			if err != nil {
				t.Fatal(err)
			}
			cfg := s.CachedInfo().Config
			cfg.Metadata = nil
			out = append(out, cfg)
		}
		return out
	}
	byNew := configs(func(nc *nats.Conn) {
		s, err := New(ctx(t), nc, Config{Logger: quiet(), MaxAge: 48 * time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
	})
	byEnsure := configs(func(nc *nats.Conn) {
		for _, age := range []time.Duration{0, 48 * time.Hour, 48 * time.Hour} { // the default first: it is brought to what is asked
			if err := Ensure(ctx(t), nc, Config{MaxAge: age, Existing: true}); err != nil {
				t.Fatal(err)
			}
		}
	})
	if fmt.Sprintf("%+v", byNew) != fmt.Sprintf("%+v", byEnsure) {
		t.Errorf("New made\n%+v\nand Ensure\n%+v", byNew, byEnsure)
	}
}

// A client on PublishSubjects cannot make or change a stream, neither by
// asking nor by having an answer sent to the JetStream API in its place,
// and makes a consumer on the runs alone.
func TestAClientOnPublishSubjectsChangesNoStream(t *testing.T) {
	eachDomain(t, func(t *testing.T, domain string) {
		c := newTwoClients(t, domain, PublishSubjects(domain))
		if err := Ensure(ctx(t), c.host, Config{Domain: domain}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.js.CreateStream(ctx(t), jetstream.StreamConfig{Name: "OTHER", Subjects: []string{"other.>"}}); err != nil {
			t.Fatal(err)
		}
		queue, err := c.js.Stream(ctx(t), StreamName)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := queue.CreateConsumer(ctx(t), jetstream.ConsumerConfig{Durable: "w", AckPolicy: jetstream.AckExplicitPolicy}); err != nil {
			t.Fatal(err)
		}
		state := func() string {
			var out []string
			for info := range c.js.ListStreams(ctx(t)).Info() {
				cons, _ := c.js.Stream(ctx(t), info.Config.Name)
				var names []string
				for name := range cons.ConsumerNames(ctx(t)).Name() {
					names = append(names, name)
				}
				out = append(out, fmt.Sprintf("%s %v %v %v", info.Config.Name, info.Config.Subjects, info.Config.Sources, names))
			}
			slices.Sort(out)
			return strings.Join(out, "\n")
		}
		before := state()

		wide, _ := json.Marshal(jetstream.StreamConfig{Name: StreamName, Subjects: []string{RunPrefix + ">", "secret.>"}, Retention: jetstream.WorkQueuePolicy})
		made, _ := json.Marshal(jetstream.StreamConfig{Name: "MADE", Subjects: []string{"secret.>"}})
		consumer := func(stream string) []byte {
			return []byte(`{"stream_name":"` + stream + `","config":{"name":"x","durable_name":"x","ack_policy":"none","deliver_policy":"all","replay_policy":"instant"}}`)
		}
		var asked int
		for _, api := range workqueue.APISubjects(domain, "") {
			for end, body := range map[string][]byte{
				"INFO":                     nil,
				"STREAM.CREATE.MADE":       made,
				"STREAM.UPDATE.JOBS":       wide,
				"STREAM.UPDATE.KV_JOBS":    wide,
				"STREAM.RESTORE.MADE":      []byte(`{"config":` + string(made) + `,"state":{}}`),
				"STREAM.SNAPSHOT.JOBS":     []byte(`{"deliver_subject":"other.x"}`),
				"STREAM.DELETE.JOBS":       nil,
				"STREAM.PURGE.JOBS":        nil,
				"STREAM.INFO.OTHER":        nil,
				"STREAM.MSG.GET.OTHER":     []byte(`{"seq":1}`),
				"STREAM.MSG.DELETE.JOBS":   []byte(`{"seq":1}`),
				"DIRECT.GET.KV_JOBS":       []byte(`{"seq":1}`),
				"DIRECT.GET.KV_JOBS.$KV.x": nil,
				"CONSUMER.CREATE.OTHER":    consumer("OTHER"),
				"CONSUMER.CREATE.KV_JOBS":  consumer("KV_JOBS"),
				"CONSUMER.CREATE.JOBS":     consumer("JOBS"),
				"CONSUMER.CREATE.OTHER.x":  consumer("OTHER"),
				"CONSUMER.CREATE.JOBS.x":   consumer("JOBS"),
				"CONSUMER.DELETE.JOBS.w":   nil,
				"CONSUMER.PAUSE.JOBS.w":    []byte(`{"pause_until":"2100-01-01T00:00:00Z"}`),
			} {
				_ = c.worker.PublishRequest(api+end, workerInbox+".x", body)
				asked++
			}
		}
		if got := c.refused(); len(got) != asked {
			t.Errorf("%d of %d calls were refused: %v", len(got), asked, got)
		}

		// Its own messages, sent to the API as the answer to a call it may
		// make.
		key := strings.TrimPrefix(recordKey(strings.Repeat("0", 26)), ".")
		for _, body := range [][]byte{made, wide} {
			_ = c.worker.Publish(keyPrefix+key, body)
			for _, to := range workqueue.APISubjects("", "STREAM.CREATE.MADE", "STREAM.UPDATE.JOBS") {
				_ = c.worker.Publish(RunPrefix+"a", body)
				for _, ask := range []struct {
					subject string
					body    string
				}{
					{"$JS.API.CONSUMER.MSG.NEXT.JOBS.w", `{"batch":1,"expires":100000000}`},
					{"$JS.API.STREAM.MSG.GET.KV_JOBS", `{"last_by_subj":"` + keyPrefix + key + `"}`},
					{"$JS.API.STREAM.INFO.JOBS", ``},
					{"$JS.API.CONSUMER.INFO.JOBS.w", ``},
					{RunPrefix + "a", string(body)},
				} {
					_ = c.worker.PublishRequest(ask.subject, to, []byte(ask.body))
				}
				// And through a consumer of its own that delivers there.
				_ = c.worker.PublishRequest("$JS.API.CONSUMER.CREATE.JOBS.p."+RunPrefix+"p", workerInbox+".x",
					[]byte(`{"stream_name":"JOBS","config":{"name":"p","durable_name":"p","deliver_subject":"`+to+`","filter_subject":"`+RunPrefix+`p","ack_policy":"explicit","deliver_policy":"all","replay_policy":"instant"}}`))
				_ = c.worker.Publish(RunPrefix+"p", body)
			}
		}
		if got := c.refused(); len(got) > 0 {
			t.Errorf("the calls it may make were refused: %v", got)
		}
		time.Sleep(500 * time.Millisecond)
		if s, err := c.js.Stream(ctx(t), StreamName); err == nil {
			_ = s.DeleteConsumer(ctx(t), "p") // on its own stream it may
		}
		if after := state(); after != before {
			t.Errorf("the streams were\n%s\nand are\n%s", before, after)
		}
	})
}
