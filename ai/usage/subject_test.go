package usage

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
)

// keyedPublisher records the subjects it is asked to publish on and has
// a public key, as *messenger.Client has.
type keyedPublisher struct {
	key      string
	mu       sync.Mutex
	subjects []string
}

func (p *keyedPublisher) PublishRaw(subject string, _ []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.subjects = append(p.subjects, subject)
	return nil
}

func (p *keyedPublisher) PublicKey() string { return p.key }

func (p *keyedPublisher) got() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.subjects...)
}

func TestSubjectsFor(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{UsageSubjectFor("svc", "UKEY"), "sys.ai.usage.svc.UKEY"},
		{HeartbeatSubjectFor("svc", "UKEY"), "sys.ai.heartbeat.svc.UKEY"},
		{UsageSubjectFor("svc", ""), ""},
		{HeartbeatSubjectFor("svc", ""), ""},
	} {
		if c.got != c.want {
			t.Errorf("subject %q, want %q", c.got, c.want)
		}
	}
}

func TestRecorderPublishesOnTheSendersSubjects(t *testing.T) {
	const key = "UAKEYOFTHEPUBLISHERMADEUPFORTHETEST"
	pub := &keyedPublisher{key: key}
	r, err := NewRecorder(RecorderOptions{Instance: "svc", Store: newStore(t), Publisher: pub, HeartbeatInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	r.Start()
	r.RecordRun(context.Background(), ai.RunRecord{Model: "m"})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, s := range pub.got() {
		seen[s] = true
	}
	for _, want := range []string{"sys.ai.usage.svc." + key, "sys.ai.heartbeat.svc." + key} {
		if !seen[want] {
			t.Errorf("nothing published on %q; got %v", want, pub.got())
		}
	}
	if len(seen) != 2 {
		t.Errorf("subjects %v, want the two per-key subjects alone", pub.got())
	}
}

// reservingLocal is a Local that records the names it is asked to reserve.
type reservingLocal struct {
	fakeLocal
	reserved []string
}

func (l *reservingLocal) ReserveInstance(name string) { l.reserved = append(l.reserved, name) }

func TestRecorderReservesItsInstanceWithLocal(t *testing.T) {
	local := &reservingLocal{}
	r, err := NewRecorder(RecorderOptions{Instance: "gateway", Store: newStore(t), Local: local})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if len(local.reserved) != 1 || local.reserved[0] != "gateway" {
		t.Errorf("reserved %v, want [gateway]", local.reserved)
	}
	// A Local without the method is used as before.
	r2, err := NewRecorder(RecorderOptions{Instance: "svc", Store: newStore(t), Local: &fakeLocal{}})
	if err != nil {
		t.Fatal(err)
	}
	r2.Close()
}

// plainPublisher has no public key.
type plainPublisher struct{ keyedPublisher }

func (p *plainPublisher) PublicKey() string { return "" }

// TestRecorderWithoutAKeyPublishesNothing: the collector refuses a subject
// without the publisher's key, so a Publisher without one is not used and
// the records wait in the outbox, as they do without a Publisher.
func TestRecorderWithoutAKeyPublishesNothing(t *testing.T) {
	pub := &plainPublisher{}
	s := newStore(t)
	r, err := NewRecorder(RecorderOptions{Instance: "svc", Store: s, Publisher: pub, HeartbeatInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	r.Start()
	r.RecordRun(context.Background(), ai.RunRecord{Model: "m"})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if got := pub.got(); len(got) != 0 {
		t.Errorf("published on %v, want nothing", got)
	}
	if n := len(outbox(t, s)); n != 1 {
		t.Errorf("outbox holds %d records, want 1", n)
	}
}
