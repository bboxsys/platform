package messenger

import (
	"testing"
	"time"

	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

// TestPublishRawSignsUsageAndLogs: a usage record and a log line go signed by
// the client's own key, and what else a client publishes goes as it is.
func TestPublishRawSignsUsageAndLogs(t *testing.T) {
	srv, err := natsd.NewServer(&natsd.Options{Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	t.Cleanup(srv.Shutdown)
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("the server is not ready")
	}
	nc, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	mc, err := NewClientFromConn(nc, "test", "sender")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mc.Close)
	kp, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	seed, err := kp.Seed()
	if err != nil {
		t.Fatal(err)
	}
	mc.o.Seed = string(seed)
	key := mc.PublicKey()

	sub, err := nc.SubscribeSync(">")
	if err != nil {
		t.Fatal(err)
	}
	for subject, signed := range map[string]bool{
		"sys.ai.usage.worker." + key: true, "sys.ai.heartbeat.worker." + key: true,
		"sys.log.worker." + key: true, "sys.metrics.worker": false, "sys.logs.worker." + key: false,
	} {
		if err := mc.PublishRaw(subject, []byte(`{"n":1}`)); err != nil {
			t.Fatal(err)
		}
		m, err := sub.NextMsg(5 * time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if m.Subject != subject || string(m.Data) != `{"n":1}` {
			t.Fatalf("%s: got %s %s", subject, m.Subject, m.Data)
		}
		if SenderSigned(m) != signed || VerifySender(m, key) != signed {
			t.Errorf("%s: signed %v, verified %v, want %v", subject, SenderSigned(m), VerifySender(m, key), signed)
		}
		m.Data = []byte(`{"n":2}`)
		if VerifySender(m, key) {
			t.Errorf("%s: the signature is good for other data", subject)
		}
	}
	if _, err := SenderMsg("not a seed", "sys.ai.usage.worker.x", nil); err == nil {
		t.Error("signed without a key")
	}
}
