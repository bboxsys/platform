package queue

import (
	"errors"
	"fmt"

	"github.com/bboxsys/platform/job"
	"github.com/bboxsys/store"
	badger "github.com/dgraph-io/badger/v4"
)

// ErrNotFound is returned when a job ID is unknown to the store.
var ErrNotFound = errors.New("queue: job not found")

// ErrIDInUse is returned by AddJob for an ID the job's account may not
// record a job under.
var ErrIDInUse = errors.New("queue: the job id is in use")

// Store records every job request and the latest status of each job.
type Store struct {
	*store.Store
}

// StoreOptions locate the queue store on disk.
type StoreOptions struct {
	Location    string `json:"location"`
	Application string `json:"application"`
	Component   string `json:"component"`
}

// Record is a stored job with its latest status, if a worker reported one.
type Record struct {
	Job    *job.Job    `json:"job"`
	Status *job.Status `json:"status,omitempty"`
}

func jobKey(id string) string       { return fmt.Sprintf("job:%s", id) }
func jobStatusKey(id string) string { return fmt.Sprintf("job_status:%s", id) }

// NewStore opens (or creates) the queue store.
func NewStore(options *StoreOptions) (*Store, error) {
	s, err := store.NewStore(&store.Options{
		Location:    options.Location,
		Application: options.Application,
		Component:   options.Component,
	})
	if err != nil {
		return nil, err
	}
	return &Store{s}, nil
}

// AddJob records a job request unless its ID is that of a stored job of
// another account (ErrIDInUse): a stored job keeps its owner, whose request
// may be recorded again. A job without an account is an owner of its own
// here, so nobody takes over such a job by its ID. An ID known by a status
// alone is refused to a job that names an account: the status is that of a
// job sent straight to the workers, whose result the account would then
// read. The relay is the one writer and records one request at a time.
func (s *Store) AddJob(j *job.Job) error {
	stored, err := s.GetJob(j.ID)
	switch {
	case errors.Is(err, ErrNotFound):
		if j.AccountID == "" {
			break
		}
		if st, err := s.GetJobStatus(j.ID); err != nil {
			return err
		} else if st != nil {
			return ErrIDInUse
		}
	case err != nil:
		return err
	case stored.AccountID != j.AccountID:
		return ErrIDInUse
	}
	return s.PutJob(j)
}

// PutJob records a job request, replacing any earlier one of its ID.
func (s *Store) PutJob(j *job.Job) error {
	return s.PutOne(jobKey(j.ID), j)
}

// PutJobStatus records the latest status of a job, replacing any earlier one.
func (s *Store) PutJobStatus(status *job.Status) error {
	return s.PutOne(jobStatusKey(status.JobID), status)
}

// GetJob returns a stored job request.
func (s *Store) GetJob(id string) (*job.Job, error) {
	var j job.Job
	if err := s.GetOne(jobKey(id), &j); err != nil {
		if errors.Is(err, badger.ErrKeyNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &j, nil
}

// GetJobStatus returns the latest status of a job, or nil when no worker
// has reported one yet.
func (s *Store) GetJobStatus(id string) (*job.Status, error) {
	var st job.Status
	if err := s.GetOne(jobStatusKey(id), &st); err != nil {
		if errors.Is(err, badger.ErrKeyNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &st, nil
}

// GetRecord returns a job with its latest status.
func (s *Store) GetRecord(id string) (*Record, error) {
	j, err := s.GetJob(id)
	if err != nil {
		return nil, err
	}
	st, err := s.GetJobStatus(id)
	if err != nil {
		return nil, err
	}
	return &Record{Job: j, Status: st}, nil
}

// ListAccountRecords is ListRecords for the jobs of one account. A job
// with no recorded account is no account's: it is in ListRecords alone.
func (s *Store) ListAccountRecords(accountID string) ([]*Record, error) {
	all, err := s.ListRecords()
	if err != nil {
		return nil, err
	}
	records := make([]*Record, 0, len(all))
	for _, r := range all {
		if ownedBy(r.Job, accountID) {
			records = append(records, r)
		}
	}
	return records, nil
}

// RemoveAccount deletes the jobs of an account with their statuses, and
// answers how many there were. A job with no recorded account stays.
func (s *Store) RemoveAccount(accountID string) (int, error) {
	records, err := s.ListAccountRecords(accountID)
	if err != nil {
		return 0, err
	}
	keys := make([][]byte, 0, 2*len(records))
	for _, r := range records {
		keys = append(keys, []byte(jobKey(r.Job.ID)), []byte(jobStatusKey(r.Job.ID)))
	}
	if len(keys) == 0 {
		return 0, nil
	}
	return len(records), s.DeleteKeys(keys)
}

// ownedBy reports whether the job is recorded as the account's. A job with
// no account is nobody's, whatever accountID is.
func ownedBy(j *job.Job, accountID string) bool {
	return accountID != "" && j.AccountID == accountID
}

// ListRecords returns every stored job with its latest status, oldest first
// (job IDs are ULIDs, so key order is creation order).
func (s *Store) ListRecords() ([]*Record, error) {
	var jobs []*job.Job
	if err := s.Get(jobKey(""), &jobs); err != nil {
		return nil, err
	}
	var statuses []*job.Status
	if err := s.Get(jobStatusKey(""), &statuses); err != nil {
		return nil, err
	}
	latest := make(map[string]*job.Status, len(statuses))
	for _, st := range statuses {
		latest[st.JobID] = st
	}
	records := make([]*Record, 0, len(jobs))
	for _, j := range jobs {
		records = append(records, &Record{Job: j, Status: latest[j.ID]})
	}
	return records, nil
}
