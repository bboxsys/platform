package natsapi_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/natsapi"
	"github.com/bboxsys/platform/user"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// TestCancelWithinNarrowAllowLists: a caller whose publish allow list is an
// agent session's, or the read-only one, may publish the cancel of an admin
// call it leaves. The server refuses nothing, and the handler's context
// ends soon after the caller's.
func TestCancelWithinNarrowAllowLists(t *testing.T) {
	lists := map[string][]string{
		"agent session": user.AgentSessionPublishSubjects,
		"read-only":     user.ReadOnlyAPIPermissions("admin_service").PublishAllow,
	}
	for name, allow := range lists {
		t.Run(name, func(t *testing.T) {
			srv, err := natsd.NewServer(&natsd.Options{
				Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true,
				Users: []*natsd.User{
					{Username: "svc", Password: "svc"},
					{Username: "caller", Password: "caller", Permissions: &natsd.Permissions{
						Publish: &natsd.SubjectPermission{Allow: allow},
					}},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			go srv.Start()
			if !srv.ReadyForConnections(5 * time.Second) {
				t.Fatal("nats server did not start")
			}
			t.Cleanup(srv.Shutdown)

			svcNC, err := nats.Connect(srv.ClientURL(), nats.UserInfo("svc", "svc"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(svcNC.Close)
			ended := make(chan struct{}, 1)
			svc, err := natsapi.New(natsapi.Options{Service: "admin_service",
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					select {
					case <-r.Context().Done():
						ended <- struct{}{}
					case <-time.After(3 * time.Second):
					}
				})})
			if err != nil {
				t.Fatal(err)
			}
			if err := svc.Serve("", svcNC); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(svc.Close)

			var mu sync.Mutex
			var refused []string
			callerNC, err := nats.Connect(srv.ClientURL(), nats.UserInfo("caller", "caller"),
				nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
					mu.Lock()
					defer mu.Unlock()
					refused = append(refused, err.Error())
				}))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(callerNC.Close)

			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			req, _ := natsapi.NewRequest(ctx, "GET", "admin_service", "/api/v1/agents/me/config", nil)
			if resp, err := (&http.Client{Transport: &natsapi.Transport{Conn: callerNC}}).Do(req); err == nil {
				resp.Body.Close()
				t.Fatal("the call answered before its context ended")
			}
			select {
			case <-ended:
			case <-time.After(2 * time.Second):
				t.Fatal("the handler's context did not end with the caller's")
			}
			_ = callerNC.Flush()
			mu.Lock()
			defer mu.Unlock()
			for _, e := range refused {
				if strings.Contains(e, "Permissions Violation") {
					t.Fatalf("the server refused a publish: %s", e)
				}
			}
		})
	}
}
