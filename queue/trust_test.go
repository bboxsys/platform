package queue

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/job"
	"github.com/bboxsys/platform/worker"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// offered collects what the relay hands to the workers.
func (f *tenancyFixture) offered() (next func() *job.Job) {
	f.t.Helper()
	got := make(chan *job.Job, 64)
	sub, err := f.qs.MessengerClient.Client.Subscribe("job.queue.*.*", func(j *job.Job) { got <- j })
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { sub.Unsubscribe() })
	return func() *job.Job {
		f.t.Helper()
		select {
		case j := <-got:
			return j
		case <-time.After(5 * time.Second):
			f.t.Fatal("no job reached the workers")
			return nil
		}
	}
}

func (f *tenancyFixture) publish(subject string, v any) {
	f.t.Helper()
	if err := f.qs.MessengerClient.Client.Publish(subject, v); err != nil {
		f.t.Fatal(err)
	}
}

// TestTheRelayRefusesWhatItsSubjectDoesNotSay: a request over NATS is taken
// only when its body says what its subject says and its account is one the
// server serves; a refused one is neither stored nor offered.
func TestTheRelayRefusesWhatItsSubjectDoesNotSay(t *testing.T) {
	f := newTenancyFixture(t, hosted)
	next := f.offered()
	const thumbnail = "job.request.media.thumbnail"
	for _, r := range []struct {
		why, subject string
		j            job.Job
	}{
		{"another service in the body", thumbnail, job.Job{ID: "r1", Service: "billing", Name: "thumbnail"}},
		{"another name in the body", thumbnail, job.Job{ID: "r2", Service: "media", Name: "purge"}},
		{"nothing in the body", thumbnail, job.Job{ID: "r3"}},
		{"an account not served", thumbnail, job.Job{ID: "r4", Service: "media", Name: "thumbnail", AccountID: "AUNKNOWN"}},
		{"an account of two tokens", thumbnail, job.Job{ID: "r5", Service: "media", Name: "thumbnail", AccountID: f.a + ".x"}},
		{"an id of two tokens", thumbnail, job.Job{ID: "r6.x", Service: "media", Name: "thumbnail"}},
		{"a wildcard id", thumbnail, job.Job{ID: "*", Service: "media", Name: "thumbnail"}},
		{"an account's subject, which this relay does not take", job.AccountRequestSubject(f.a, "media", "thumbnail"), job.Job{ID: "r7", Service: "media", Name: "thumbnail", AccountID: f.a}},
	} {
		f.publish(r.subject, r.j)
		last := job.New("media", "thumbnail", nil)
		f.publish(thumbnail, last)
		if j := next(); j.ID != last.ID {
			t.Errorf("%s: the workers got %+v", r.why, j)
		}
		if _, err := f.qs.st.GetJob(r.j.ID); err == nil {
			t.Errorf("%s: the job is on record", r.why)
		}
	}

	// Served: an account the server trusts, one it comes to trust, a request
	// without an account and one without an id.
	late := "ALATE"
	f.qs.Auth().AddTrustedAccount(late)
	for _, account := range []string{f.a, late, ""} {
		j := job.New("media", "thumbnail", nil)
		j.AccountID = account
		f.publish(thumbnail, j)
		if got := next(); got.ID != j.ID || got.AccountID != account {
			t.Errorf("account %q: the workers got %+v", account, got)
		}
	}
	f.publish(thumbnail, job.Job{Service: "media", Name: "thumbnail"})
	if got := next(); got.ID == "" {
		t.Error("a request without an id reached the workers without one")
	}

	// A status is about the job its subject names.
	victim := f.submit(f.alice)
	f.publish(job.StatusSubject("other"), job.Status{JobID: victim, State: job.StateError})
	f.publish(job.StatusSubject("last"), job.Status{JobID: "last", State: job.StateStarted})
	waitFor(t, "the last status", func() bool { st, _ := f.qs.st.GetJobStatus("last"); return st != nil })
	if st, _ := f.qs.st.GetJobStatus(victim); st != nil {
		t.Errorf("a status of another subject was recorded: %+v", st)
	}
}

// TestRequestsBoundToAnAccount: with WithAccountRequests the subject says
// whose a job is, the body may only agree, and the plain subject is still
// served. A producer whose NATS permissions name one account's subject asks
// for that account's jobs alone.
func TestRequestsBoundToAnAccount(t *testing.T) {
	f := newTenancyFixture(t, func(ids *tenants, adminID string) []Option {
		return append(hosted(ids, adminID), WithAccountRequests())
	})
	next := f.offered()
	subject := job.AccountRequestSubject(f.a, "media", "thumbnail")

	mine := job.New("media", "thumbnail", nil)
	if err := mine.DispatchForAccount(f.qs.MessengerClient); !errors.Is(err, job.ErrNoAccount) {
		t.Errorf("a job without an account: %v", err)
	}
	mine.AccountID = f.a
	if err := mine.DispatchForAccount(f.qs.MessengerClient); err != nil {
		t.Fatal(err)
	}
	if got := next(); got.ID != mine.ID || got.AccountID != f.a {
		t.Errorf("the workers got %+v", got)
	}
	f.publish(subject, job.Job{ID: "filled", Service: "media", Name: "thumbnail"})
	if got := next(); got.ID != "filled" || got.AccountID != f.a {
		t.Errorf("a body without an account: %+v", got)
	}
	f.publish(subject, job.Job{ID: "crossed", Service: "media", Name: "thumbnail", AccountID: f.b})
	f.publish(job.AccountRequestSubject("AUNKNOWN", "media", "thumbnail"), job.Job{ID: "unknown", Service: "media", Name: "thumbnail"})
	plain := job.New("media", "thumbnail", nil)
	if err := plain.Dispatch(f.qs.MessengerClient); err != nil {
		t.Fatal(err)
	}
	if got := next(); got.ID != plain.ID {
		t.Errorf("the workers got %+v, want the plain request alone", got)
	}
	f.stored(plain.ID)
	f.wantList("a", f.alice, "", mine.ID, "filled")

	// The NATS server holds a producer to its account's subject.
	srv, err := natsd.NewServer(&natsd.Options{Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true, Users: []*natsd.User{
		{Username: "producer", Password: "p", Permissions: &natsd.Permissions{Publish: &natsd.SubjectPermission{Allow: []string{job.AccountRequestSubject(f.a, "*", "*")}}}},
		{Username: "relay", Password: "r"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	defer srv.Shutdown()
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("nats server did not start")
	}
	relay, err := nats.Connect(srv.ClientURL(), nats.UserInfo("relay", "r"))
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	heard := make(chan string, 8)
	if _, err := relay.Subscribe("job.>", func(m *nats.Msg) { heard <- m.Subject }); err != nil {
		t.Fatal(err)
	}
	if err := relay.Flush(); err != nil {
		t.Fatal(err)
	}
	producer, err := nats.Connect(srv.ClientURL(), nats.UserInfo("producer", "p"), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
	if err != nil {
		t.Fatal(err)
	}
	defer producer.Close()
	for _, s := range []string{job.RequestSubject("media", "thumbnail"), job.AccountRequestSubject(f.b, "media", "thumbnail"), job.QueueSubject("media", "thumbnail"), job.StatusSubject("x"), subject} {
		if err := producer.Publish(s, nil); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case s := <-heard:
		if s != subject {
			t.Errorf("the producer reached %s", s)
		}
	case <-time.After(5 * time.Second):
		t.Error("the producer did not reach its own subject")
	}
}

// TestTheHostsSubmitRule: WithSubmitRule decides which account may ask for
// which job, over HTTP and over NATS alike.
func TestTheHostsSubmitRule(t *testing.T) {
	var billing string
	f := newTenancyFixture(t, func(ids *tenants, adminID string) []Option {
		return append(hosted(ids, adminID), WithSubmitRule(func(j *job.Job) bool {
			return j.Service != "billing" || j.AccountID == billing
		}))
	})
	billing = f.b
	next := f.offered()
	const close = `{"service":"billing","name":"close"}`
	if code, body := f.call(f.alice, "POST", "/api/v1/queue", close); code != http.StatusForbidden {
		t.Errorf("a's administrator: %d %s", code, body)
	}
	code, body := f.call(f.bob, "POST", "/api/v1/queue", close)
	var made struct{ ID string }
	if err := json.Unmarshal([]byte(body), &made); err != nil || code != http.StatusCreated {
		t.Fatalf("b's user: %d %s", code, body)
	}
	if got := next(); got.ID != made.ID {
		t.Errorf("the workers got %+v", got)
	}
	for _, account := range []string{f.a, "", f.b} {
		j := job.New("billing", "close", nil)
		j.AccountID = account
		if err := j.Dispatch(f.qs.MessengerClient); err != nil {
			t.Fatal(err)
		}
		if account == f.b {
			if got := next(); got.ID != j.ID {
				t.Errorf("the workers got %+v, want b's alone", got)
			}
		}
	}
	if ids := f.list(f.root, ""); len(ids) != 2 || !slices.Contains(ids, made.ID) {
		t.Errorf("on record: %v", ids)
	}
}

// TestAJobTooLargeForNATS answers 413 before it is read whole.
func TestAJobTooLargeForNATS(t *testing.T) {
	f := newTenancyFixture(t, hosted)
	max := int(f.qs.MessengerClient.Client.Conn.MaxPayload())
	if code, _ := f.call(f.alice, "POST", "/api/v1/queue", `{"service":"media","name":"thumbnail","payload":"`+strings.Repeat("x", max)+`"}`); code != http.StatusRequestEntityTooLarge {
		t.Errorf("%d, want 413", code)
	}
}

// TestARequestTakesNoStatusOfAnotherJob: a job sent straight to the workers
// is on record by its status alone. A producer that asks for a job of an
// account under that id would show the account its result, so the relay
// refuses it, on either request subject.
func TestARequestTakesNoStatusOfAnotherJob(t *testing.T) {
	f := newTenancyFixture(t, func(ids *tenants, adminID string) []Option {
		return append(hosted(ids, adminID), WithAccountRequests())
	})
	next := f.offered()
	direct := job.New("media", "thumbnail", nil)
	if err := direct.DispatchStatus(f.qs.MessengerClient, &job.StatusOptions{State: job.StateComplete, Result: "not b's"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the status", func() bool { st, _ := f.qs.st.GetJobStatus(direct.ID); return st != nil })

	taking := &job.Job{ID: direct.ID, Service: "media", Name: "thumbnail", AccountID: f.b}
	if err := taking.Dispatch(f.qs.MessengerClient); err != nil {
		t.Fatal(err)
	}
	if err := taking.DispatchForAccount(f.qs.MessengerClient); err != nil {
		t.Fatal(err)
	}
	// One request on each subject: the relay has a subscription for each.
	for _, dispatch := range []func(*job.Job) error{
		func(j *job.Job) error { return j.Dispatch(f.qs.MessengerClient) },
		func(j *job.Job) error { return j.DispatchForAccount(f.qs.MessengerClient) },
	} {
		last := job.New("media", "last", nil)
		last.AccountID = f.b
		if err := dispatch(last); err != nil {
			t.Fatal(err)
		}
		if got := next(); got.ID != last.ID {
			t.Errorf("the workers got %+v, want the last job alone", got)
		}
	}
	f.wantGet("b's user", f.bob, direct.ID, http.StatusNotFound)
}

// TestWorkersAreNotDividedByAccount states what a worker gets: the jobs of
// every account the server serves, on one subject and in one queue group,
// each with the account and the submitter the server wrote. What it reports
// is read by the job's account alone.
func TestWorkersAreNotDividedByAccount(t *testing.T) {
	f := newTenancyFixture(t, hosted)
	type run struct{ id, account, identity string }
	runs := make(chan run, 8)
	w := worker.New(&worker.Options{Service: "media", JobName: "thumbnail", MC: f.qs.MessengerClient})
	if _, err := w.Run(func(j *job.Job) (string, error) {
		runs <- run{j.ID, j.AccountID, j.Identity}
		return "for " + j.AccountID, nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []caller{f.alice, f.bob} {
		id := f.submit(c)
		select {
		case got := <-runs:
			if want := (run{id, c.account, c.publicKey}); got != want {
				t.Errorf("the worker got %+v, want %+v", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the worker got no job")
		}
		waitFor(t, "the result", func() bool {
			st, _ := f.qs.st.GetJobStatus(id)
			return st != nil && st.Result == "for "+c.account
		})
		f.wantGet("its submitter", c, id, http.StatusOK)
		other := f.bob
		if c == f.bob {
			other = f.alice
		}
		f.wantGet("the other account", other, id, http.StatusNotFound)
	}
}
