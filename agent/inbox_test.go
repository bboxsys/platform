package agent

import (
	"testing"

	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nkeys"
)

func TestInboxPrefixIsTheAgentsOwn(t *testing.T) {
	kp, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	seed, _ := kp.Seed()
	pk, _ := kp.PublicKey()
	if got := inboxPrefix(string(seed)); got != user.AgentInboxPrefix(pk) {
		t.Fatalf("inboxPrefix = %q, want %q", got, user.AgentInboxPrefix(pk))
	}
	if inboxPrefix("not a seed") != "" {
		t.Fatal("an unreadable seed keeps nats.go's default inbox")
	}
}
