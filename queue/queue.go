// Package queue is the job relay service: it records every job request and
// status update in a store and republishes requests to the worker queue, so
// that job history survives and workers never need to see job.request.*.
//
// Subscribes to:
//   - job.request.*.*   (stores the job, republishes it with Job.Enqueue)
//   - job.status.*      (stores the latest status per job)
//   - job.request.*.*.* (with AccountRequests: a request whose subject names
//     the account it is for)
//
// Publishes to:
//   - job.queue.{service}.{name}
//
// The relay does not know who published a message; NATS permissions alone
// say who can. What it checks is on the message: the subject and the body
// agree, the job's account is one it serves (Queue.ServesAccount) and the
// host's own rule (Queue.MayRun). docs/DEVELOPER.md section 9 lists who may
// publish in each deployment.
//
// QueueServer wraps the relay in an authenticated HTTPS service with a small
// REST surface for submitting jobs and reading their status. Products that
// want the bookkeeping run one QueueServer per deployment; products that do
// not can call Job.Enqueue directly and skip this package.
//
// Deprecated: core NATS loses a job no worker hears and never retries it.
// Use package jobs, its JetStream form; this package goes one release
// after jobs ships.
package queue

import (
	"errors"
	"strings"

	"github.com/bboxsys/platform/job"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/messenger"
	"github.com/nats-io/nats.go"
)

// Queue is the relay between job requests and the worker queue.
type Queue struct {
	Store           *Store
	MessengerClient *messenger.Client
	Logger          *logger.Logger
	// ServesAccount reports whether the relay takes jobs for the account a
	// request states (Job.AccountID); a request for another is refused, and
	// one that states none passes. Nil serves any account. QueueServer sets
	// it to the accounts its bearer check trusts.
	ServesAccount func(accountID string) bool
	// MayRun is the host's own rule over a request, asked last with its
	// account, service and name set. Nil refuses nothing (WithSubmitRule).
	MayRun func(j *job.Job) bool
	// AccountRequests has the relay listen on job.AccountRequestWildcard
	// too (WithAccountRequests).
	AccountRequests bool
	subs            []*nats.Subscription
}

// Why a relay refuses a message.
var (
	errSubject = errors.New("the body does not say what the subject says")
	errToken   = errors.New("service, name, id and account must each be one subject token")
	errAccount = errors.New("the account is not one this relay serves")
	errRule    = errors.New("the host's rule refuses the job")
)

// checkRequest holds a request to the subject it came on and to the relay's
// rules. The subject is what NATS permissions bind a producer to, so a body
// that names another service, job or account than its subject is refused. It
// fills the id, and the account of a request bound to one, when the body has
// none.
func (q *Queue) checkRequest(subject string, j *job.Job) error {
	token := strings.Split(subject, ".")
	if len(token) == 5 {
		if j.AccountID == "" {
			j.AccountID = token[2]
		}
		if j.AccountID != token[2] {
			return errSubject
		}
		token = append(token[:2:2], token[3:]...)
	}
	if len(token) != 4 || j.Service != token[2] || j.Name != token[3] {
		return errSubject
	}
	if j.ID == "" {
		j.ID = job.NewID()
	}
	if !subjectToken(j.Service) || !subjectToken(j.Name) || !subjectToken(j.ID) || (j.AccountID != "" && !subjectToken(j.AccountID)) {
		return errToken
	}
	if j.AccountID != "" && q.ServesAccount != nil && !q.ServesAccount(j.AccountID) {
		return errAccount
	}
	if q.MayRun != nil && !q.MayRun(j) {
		return errRule
	}
	return nil
}

// Start subscribes to job requests and status updates.
func (q *Queue) Start() error {
	q.Logger.Info("queue: starting relay")
	if err := q.SubscribeJobRequest(); err != nil {
		return err
	}
	return q.SubscribeJobStatus()
}

// Stop drops the relay's subscriptions; the store and client stay open.
func (q *Queue) Stop() {
	for _, sub := range q.subs {
		if err := sub.Unsubscribe(); err != nil {
			q.Logger.ErrorE().Err(err).Msg("queue: error unsubscribing")
		}
	}
	q.subs = nil
}

// SubscribeJobRequest stores every job request that passes the relay's
// checks and hands it to the workers.
func (q *Queue) SubscribeJobRequest() error {
	q.Logger.Info("queue: listening for job requests")
	if q.MessengerClient == nil || q.MessengerClient.Client == nil {
		return job.ErrNotConnected
	}
	subjects := []string{job.RequestWildcard}
	if q.AccountRequests {
		subjects = append(subjects, job.AccountRequestWildcard)
	}
	for _, subject := range subjects {
		sub, err := q.MessengerClient.Client.Subscribe(subject, q.request)
		if err != nil {
			return err
		}
		q.subs = append(q.subs, sub)
	}
	return nil
}

// request takes one job request.
func (q *Queue) request(subject, _ string, j *job.Job) {
	if err := q.checkRequest(subject, j); err != nil {
		// Nothing of the body is written: it is what is refused.
		q.Logger.WarnE().Str("subject", subject).Str("reason", err.Error()).Msg("queue: job request refused")
		return
	}
	q.Logger.InfoE().Str("service", j.Service).Str("job", j.Name).Str("id", j.ID).
		Msg("queue: received job request")
	if err := q.Store.AddJob(j); errors.Is(err, ErrIDInUse) {
		// Run, it would report its status into the other job, or show its
		// account the status of a job that is not on record as anyone's.
		q.Logger.ErrorE().Str("id", j.ID).Msg("queue: job refused: its id is that of another job")
		return
	} else if err != nil {
		q.Logger.ErrorE().Str("id", j.ID).Err(err).Msg("queue: error storing job")
	}
	if err := j.Enqueue(q.MessengerClient); err != nil {
		q.Logger.ErrorE().Str("id", j.ID).Err(err).Msg("queue: error publishing job to worker queue")
	}
}

// SubscribeJobStatus stores the latest status of every job. A status whose
// job_id is not the one its subject names is refused.
func (q *Queue) SubscribeJobStatus() error {
	q.Logger.Info("queue: listening for job status updates")
	if q.MessengerClient == nil || q.MessengerClient.Client == nil {
		return job.ErrNotConnected
	}
	sub, err := q.MessengerClient.Client.Subscribe(job.StatusWildcard, func(subject, _ string, status *job.Status) {
		if !subjectToken(status.JobID) || job.StatusSubject(status.JobID) != subject {
			q.Logger.WarnE().Str("subject", subject).Str("reason", errSubject.Error()).Msg("queue: job status refused")
			return
		}
		q.Logger.InfoE().Str("id", status.JobID).Str("state", string(status.State)).
			Msg("queue: received job status update")
		if err := q.Store.PutJobStatus(status); err != nil {
			q.Logger.ErrorE().Str("id", status.JobID).Err(err).Msg("queue: error storing job status")
		}
	})
	if err != nil {
		return err
	}
	q.subs = append(q.subs, sub)
	return nil
}
