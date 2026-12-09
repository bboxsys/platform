package logger

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// subjectPublisher records the subjects it is asked to publish on.
type subjectPublisher struct {
	key      string
	keyed    bool
	mu       sync.Mutex
	subjects []string
}

func (p *subjectPublisher) PublishRaw(subject string, _ []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.subjects = append(p.subjects, subject)
	return nil
}

func (p *subjectPublisher) IsConnected() bool { return true }

func (p *subjectPublisher) got() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.subjects...)
}

type keyedSubjectPublisher struct{ *subjectPublisher }

func (p keyedSubjectPublisher) PublicKey() string { return p.key }

func publishedSubject(t *testing.T, pub NATSPublisher, sp *subjectPublisher) string {
	t.Helper()
	l := NewLogger("acme", "svc")
	l.AttachPublisher(pub, "svc", 100)
	l.Info("hello")
	require.Eventually(t, func() bool { return len(sp.got()) > 0 }, 2*time.Second, 5*time.Millisecond)
	return sp.got()[0]
}

func TestAttachPublisherUsesTheSendersSubject(t *testing.T) {
	const key = "UAKEYOFTHEPUBLISHERMADEUPFORTHETEST"
	sp := &subjectPublisher{key: key}
	assert.Equal(t, "sys.log.svc."+key, publishedSubject(t, keyedSubjectPublisher{sp}, sp))

}

// A publisher without a key publishes nothing: the collector refuses the
// legacy subject, so the lines stay on the console.
func TestAPublisherWithoutAKeyPublishesNothing(t *testing.T) {
	empty := &subjectPublisher{}
	plain := &subjectPublisher{}
	for _, c := range []struct {
		name string
		pub  NATSPublisher
		sp   *subjectPublisher
	}{{"an empty key", keyedSubjectPublisher{empty}, empty}, {"no key", plain, plain}} {
		l := NewLogger("acme", "svc")
		l.AttachPublisher(c.pub, "svc", 100)
		l.Info("hello")
		h := NewNATSHook(&NATSHookOptions{Publisher: c.pub, Service: "svc"})
		l2 := NewLogger("acme", "svc")
		l2.AttachHook(h)
		l2.Info("hello")
		time.Sleep(50 * time.Millisecond)
		assert.Empty(t, c.sp.got(), c.name)
	}
}

func TestNATSHookUsesTheSendersSubject(t *testing.T) {
	const key = "UAKEYOFTHEPUBLISHERMADEUPFORTHETEST"
	sp := &subjectPublisher{key: key}
	h := NewNATSHook(&NATSHookOptions{Publisher: keyedSubjectPublisher{sp}, Service: "svc"})
	l := NewLogger("acme", "svc")
	l.AttachHook(h)
	l.Info("hello")
	require.Eventually(t, func() bool { return len(sp.got()) > 0 }, 2*time.Second, 5*time.Millisecond)
	assert.Equal(t, "sys.log.svc."+key, sp.got()[0])
}
