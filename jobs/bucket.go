package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/workqueue"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// bucketStream is the stream behind the bucket.
const bucketStream = "KV_" + BucketName

// queueConfig is the stream of the runs.
func queueConfig(cfg Config) workqueue.Config {
	return workqueue.Config{
		Stream: StreamName, Subjects: []string{RunPrefix + ">"}, Domain: cfg.Domain, Logger: cfg.Logger,
		MaxBytes: 256 << 20, Existing: cfg.Existing,
	}
}

// Ensure makes the stream and the bucket of a jobs service on nc's account,
// or brings them to this version's configuration, as New does, and starts
// nothing. A host whose jobs service runs in a process that may not change
// streams (Config.Existing) calls it with Domain and MaxAge, before that
// process needs them and at every start: it is safe to call again.
func Ensure(ctx context.Context, nc *nats.Conn, cfg Config) error {
	cfg.Existing = false
	_, _, err := open(ctx, nc, cfg)
	return err
}

// open opens the stream and the bucket, and makes or updates them first
// unless cfg.Existing.
func open(ctx context.Context, nc *nats.Conn, cfg Config) (*workqueue.Queue, *bucket, error) {
	if nc == nil {
		return nil, nil, errors.New("jobs: no NATS connection")
	}
	if cfg.Logger == nil {
		cfg.Logger = logger.NewLogger("platform", "jobs")
	}
	if cfg.MaxAge <= 0 {
		cfg.MaxAge = DefaultMaxAge
	}
	q, err := workqueue.New(ctx, nc, queueConfig(cfg))
	if err != nil {
		return nil, nil, err
	}
	var js jetstream.JetStream
	if cfg.Domain != "" {
		js, err = jetstream.NewWithDomain(nc, cfg.Domain)
	} else {
		js, err = jetstream.New(nc)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("jobs: jetstream: %w", err)
	}
	b := &bucket{nc: nc, js: js, api: "$JS.API."}
	if cfg.Domain != "" {
		b.api = "$JS." + cfg.Domain + ".API."
	}
	if cfg.Existing {
		b.kv, err = js.KeyValue(ctx, BucketName)
		if errors.Is(err, jetstream.ErrBucketNotFound) {
			return nil, nil, fmt.Errorf("jobs: bucket: %w", workqueue.ErrStreamNotReady)
		}
	} else {
		b.kv, err = js.CreateOrUpdateKeyValue(ctx, jetstream.KeyValueConfig{
			Bucket: BucketName, History: History, TTL: cfg.MaxAge, Storage: jetstream.FileStorage,
			MaxValueSize: 4 * MaxPayload, Description: "job records",
		})
	}
	if err != nil {
		return nil, nil, fmt.Errorf("jobs: bucket: %w", err)
	}
	return q, b, nil
}

// PublishSubjects are what a jobs service opened with Config.Existing
// publishes, and all it needs besides its own inbox: the runs, the notices,
// the records, and of the JetStream API what reads the bucket and works the
// queue. It hears ChangedSubject and CancelPrefix + ">". Neither the stream
// nor the bucket can be changed with them. workqueue.PublishSubjects says
// why DIRECT.GET is not among them, and what no list holds.
func PublishSubjects(domain string) []string {
	records := []string{keyPrefix + ">"}
	if domain != "" {
		records = append(records, "$JS."+domain+".API."+keyPrefix+">") // where the client writes them then
	}
	return slices.Concat([]string{ChangedSubject, CancelPrefix + ">"},
		workqueue.PublishSubjects(queueConfig(Config{Domain: domain})), records,
		workqueue.APISubjects(domain, "STREAM.INFO."+bucketStream, "STREAM.MSG.GET."+bucketStream))
}

// keyPrefix + key is the subject of a record.
const keyPrefix = "$KV." + BucketName + "."

// readTimeout bounds a read whose context has no deadline, as the JetStream
// client bounds its own.
const readTimeout = 5 * time.Second

// bucket reads and writes the records. The client's KeyValue would read
// with DIRECT.GET and list through a consumer it makes on the bucket; this
// asks for neither right, whoever runs it, so that there is one way to a
// record: STREAM.MSG.GET, answered by the stream's leader, and the
// subjects of STREAM.INFO.
type bucket struct {
	nc  *nats.Conn
	js  jetstream.JetStream
	kv  jetstream.KeyValue
	api string // the prefix of the JetStream API
}

// create writes a key that is not there; isRevisionMismatch tells the error
// of one that is.
func (b *bucket) create(ctx context.Context, key string, value []byte) (uint64, error) {
	return b.kv.Update(ctx, key, value, 0)
}

// update writes a key whose revision is still last.
func (b *bucket) update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	return b.kv.Update(ctx, key, value, last)
}

// get answers a key's value and its revision, or ErrKeyNotFound.
func (b *bucket) get(ctx context.Context, key string) ([]byte, uint64, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, readTimeout)
		defer cancel()
	}
	req, err := json.Marshal(map[string]string{"last_by_subj": keyPrefix + key})
	if err != nil {
		return nil, 0, err
	}
	m, err := b.nc.RequestWithContext(ctx, b.api+"STREAM.MSG.GET."+bucketStream, req)
	if err != nil {
		return nil, 0, err
	}
	var answer struct {
		Error   *jetstream.APIError `json:"error"`
		Message *struct {
			Seq  uint64 `json:"seq"`
			Hdrs []byte `json:"hdrs"`
			Data []byte `json:"data"`
		} `json:"message"`
	}
	if err := json.Unmarshal(m.Data, &answer); err != nil {
		return nil, 0, errors.New("the answer of the bucket does not decode")
	}
	if answer.Error != nil {
		if answer.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound {
			return nil, 0, jetstream.ErrKeyNotFound
		}
		return nil, 0, answer.Error
	}
	if answer.Message == nil {
		return nil, 0, errors.New("the bucket answered without a message")
	}
	if len(answer.Message.Hdrs) > 0 {
		// Nothing here deletes a key; one a person deleted leaves a marker.
		h, err := nats.DecodeHeadersMsg(answer.Message.Hdrs)
		if err != nil {
			return nil, 0, errors.New("the headers of a record do not decode")
		}
		if h.Get("KV-Operation") != "" || h.Get(jetstream.MarkerReasonHeader) != "" {
			return nil, 0, jetstream.ErrKeyNotFound
		}
	}
	return answer.Message.Data, answer.Message.Seq, nil
}

// keys answers the keys that match filter.
func (b *bucket) keys(ctx context.Context, filter string) ([]string, error) {
	s, err := b.js.Stream(ctx, bucketStream) // its own each time: Info writes it without a lock
	if err != nil {
		return nil, err
	}
	info, err := s.Info(ctx, jetstream.WithSubjectFilter(keyPrefix+filter))
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(info.State.Subjects))
	for subject := range info.State.Subjects {
		out = append(out, strings.TrimPrefix(subject, keyPrefix))
	}
	return out, nil
}
