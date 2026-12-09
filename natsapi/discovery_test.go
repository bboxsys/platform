package natsapi_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/bboxsys/platform/natsapi"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"
)

// TestDiscoveryReplyIntoStreamSubject sends micro's discovery verbs, which
// any agent may publish ($SRV.>), with a reply named after a subject the
// KG_WORK stream captures. The service answers discovery only to an inbox,
// so the stream keeps its three messages.
func TestDiscoveryReplyIntoStreamSubject(t *testing.T) {
	w := newJSWorld(t)
	for _, verb := range []string{
		"$SRV.PING", "$SRV.INFO", "$SRV.STATS",
		"$SRV.PING.test_service", "$SRV.INFO.test_service", "$SRV.STATS.test_service",
	} {
		if err := w.clientNC.PublishMsg(&nats.Msg{Subject: verb, Reply: "kg.work.a.embed"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.clientNC.Flush(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	info, err := w.stream.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != 3 {
		t.Errorf("KG_WORK holds %d messages after 6 discovery requests with a reply on its subject, want 3", info.State.Msgs)
	}
}

// TestDiscoveryReplyIntoEndpointRunsNoHandler aims the discovery answers
// at the service's own endpoints: nothing is answered there, so no handler
// runs.
func TestDiscoveryReplyIntoEndpointRunsNoHandler(t *testing.T) {
	w := newJSWorld(t)
	for _, verb := range []string{"$SRV.PING", "$SRV.INFO", "$SRV.STATS"} {
		for _, reply := range []string{"api.test_service.POST.size", "api.test_service.HEAD.echo"} {
			if err := w.clientNC.PublishMsg(&nats.Msg{Subject: verb, Reply: reply}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.clientNC.Flush(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if n := w.calls.Load(); n != 0 {
		t.Errorf("the handler ran %d times", n)
	}
	w.intact(t, "endpoint")
}

// TestDiscoveryAnswersAnInbox asks each verb on its three subjects, the
// bare verb, the service and the instance, and reads micro's documents.
func TestDiscoveryAnswersAnInbox(t *testing.T) {
	w := newJSWorld(t)
	reply, err := w.clientNC.Request("$SRV.PING.test_service", nil, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var ping micro.Ping
	if err := json.Unmarshal(reply.Data, &ping); err != nil {
		t.Fatal(err)
	}
	if ping.Type != micro.PingResponseType || ping.Name != "test_service" || ping.ID == "" {
		t.Fatalf("ping %+v", ping)
	}
	// One request, so that STATS has something to count.
	msg := &nats.Msg{Subject: "api.test_service.HEAD.echo", Header: nats.Header{}}
	msg.Header.Set("X-Path", "/api/v1/echo/1")
	msg.Header.Set(natsapi.HeaderReplyToken, natsapi.NewToken())
	if _, err := w.clientNC.RequestMsg(msg, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	// The count follows the answer; wait until it is in.
	for deadline := time.Now().Add(2 * time.Second); ; {
		reply, err := w.clientNC.Request("$SRV.STATS.test_service", nil, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		var stats micro.Stats
		if err := json.Unmarshal(reply.Data, &stats); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, e := range stats.Endpoints {
			n += e.NumRequests
		}
		if n == 1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, verb := range []string{"PING", "INFO", "STATS"} {
		for _, subject := range []string{"$SRV." + verb, "$SRV." + verb + ".test_service", "$SRV." + verb + ".test_service." + ping.ID} {
			reply, err := w.clientNC.Request(subject, nil, 2*time.Second)
			if err != nil {
				t.Fatalf("%s: %v", subject, err)
			}
			var doc struct {
				Type      string `json:"type"`
				Name      string `json:"name"`
				ID        string `json:"id"`
				Endpoints []struct {
					Subject     string `json:"subject"`
					NumRequests int    `json:"num_requests"`
				} `json:"endpoints"`
			}
			if err := json.Unmarshal(reply.Data, &doc); err != nil {
				t.Fatalf("%s: %v", subject, err)
			}
			want := map[string]string{"PING": micro.PingResponseType, "INFO": micro.InfoResponseType, "STATS": micro.StatsResponseType}[verb]
			if doc.Type != want || doc.Name != "test_service" || doc.ID != ping.ID {
				t.Errorf("%s: %+v", subject, doc)
			}
			if verb == "STATS" {
				n := 0
				for _, e := range doc.Endpoints {
					if e.Subject == "api.test_service.HEAD.>" {
						n = e.NumRequests
					}
				}
				if n != 1 {
					t.Errorf("%s: HEAD endpoint counted %d requests, want 1", subject, n)
				}
			}
		}
	}
	w.intact(t, "discovery")
}
