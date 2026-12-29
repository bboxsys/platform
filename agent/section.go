package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/bboxsys/platform/host"
)

// The product section on the agent: the copy it keeps of the last one it
// read, the run of the product from that copy without the hub, and
// what the product says it applied (docs/AGENT_PAIRING_AND_SECRETS.md,
// "The copy, live sections and the report, on the agent").
const (
	// SectionFileName is the copy of the product section in the
	// configuration directory. It holds the section as the admin answered
	// it, so it is written mode 0600 and never logged.
	SectionFileName = "section.json"
	// DefaultSectionMaxAge is how old a copy may be for the product to run
	// from it.
	DefaultSectionMaxAge = 24 * time.Hour
	// DefaultOfflineAfter is how long the agent goes without reading its
	// section, at start or after a link was lost, before it runs the
	// product from the copy.
	DefaultOfflineAfter = 30 * time.Second
	// offlineAgeCheck bounds the wait between two looks at the copy's age:
	// a timer may not count the time a host slept, the wall clock does.
	offlineAgeCheck = time.Minute
	// copyReads is how many times within the copy's age the section is read
	// again over NATS, where only a notice or a reconnect would.
	copyReads = 24
)

// Where the section a product runs came from.
const (
	sourceHub  = "hub"
	sourceCopy = "copy"
)

// Section is a product section as Env.Sections delivers it.
type Section struct {
	Config     json.RawMessage // nil when the agent has no section any more
	Version    string          // hex SHA-256 of the section; "" when none
	Generation int64           // the admin's count of its changes; 0 when unknown or none
}

// sectionCopy is the content of the copy's file.
type sectionCopy struct {
	// PublicKey is the agent the section is of.
	PublicKey  string          `json:"public_key"`
	Config     json.RawMessage `json:"config"`
	Version    string          `json:"version"`
	Generation int64           `json:"generation"`
	ReadAt     time.Time       `json:"read_at"`
}

var (
	errCopyVersion = errors.New("its version is not the hash of its config")
	errCopyAge     = errors.New("it is older than --section-max-age")
	errCopyKey     = errors.New("it does not name this agent")
)

// sectionHash is the version of a section's bytes, as the admin computes
// it (admin.ConfigVersion).
func sectionHash(config []byte) string {
	sum := sha256.Sum256(config)
	return hex.EncodeToString(sum[:])
}

// hashedBytes answers the bytes of config whose hash is version: the
// admin hashes the section as it is stored, compacted, and its JSON encoder
// may write <, >, &, U+2028 and U+2029 of a string as escapes on the way.
func hashedBytes(config json.RawMessage, version string) (json.RawMessage, bool) {
	var b bytes.Buffer
	if json.Compact(&b, config) != nil {
		return nil, false
	}
	if sectionHash(b.Bytes()) == version {
		return b.Bytes(), true
	}
	if raw := unescapeHTML(b.Bytes()); sectionHash(raw) == version {
		return raw, true
	}
	return nil, false
}

// unescapeHTML undoes what json.HTMLEscape does.
func unescapeHTML(data []byte) []byte {
	out := make([]byte, 0, len(data))
	for i := 0; i < len(data); {
		if data[i] != '\\' || i+1 >= len(data) {
			out = append(out, data[i])
			i++
			continue
		}
		if data[i+1] == 'u' && i+6 <= len(data) {
			var raw string
			switch string(data[i+2 : i+6]) {
			case "003c":
				raw = "<"
			case "003e":
				raw = ">"
			case "0026":
				raw = "&"
			case "2028":
				raw = "\u2028"
			case "2029":
				raw = "\u2029"
			}
			if raw != "" {
				out = append(out, raw...)
				i += 6
				continue
			}
		}
		// Any other escape is kept whole, so that the second backslash of
		// an escaped one starts none.
		out = append(out, data[i], data[i+1])
		i += 2
	}
	return out
}

// left is how much longer the copy may be used, zero or less for one past
// maxAge. A read time ahead of the clock counts as now.
func (c *sectionCopy) left(maxAge time.Duration) time.Duration {
	return maxAge - max(time.Since(c.ReadAt), 0)
}

// keepsCopy reports whether this agent keeps a copy of its section.
func (a *app) keepsCopy() bool { return !a.noSectionCopy && a.sectionFile != "" }

// runsOffline reports whether the product may run from the copy.
func (a *app) runsOffline() bool {
	return a.opts.Run != nil && a.opts.RunOffline && a.keepsCopy()
}

// keepSection brings the copy in step with a read of the section by the
// agent with publicKey: written for one, removed for none. A copy that
// cannot be kept is one warning.
func (a *app) keepSection(sec Section, publicKey string, at time.Time) {
	if !a.keepsCopy() {
		return
	}
	a.copyMu.Lock()
	defer a.copyMu.Unlock()
	if sec.Config == nil {
		a.unlinkCopy()
		return
	}
	config, ok := hashedBytes(sec.Config, sec.Version)
	if !ok || publicKey == "" {
		// It would never be used, and the one before it is not wanted.
		if ok {
			a.warnCopy(errCopyKey)
		} else {
			a.warnCopy(errCopyVersion)
		}
		a.unlinkCopy()
		return
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	// The bytes are kept as they are, or the hash would not hold.
	enc.SetEscapeHTML(false)
	err := enc.Encode(sectionCopy{PublicKey: publicKey, Config: config, Version: sec.Version, Generation: sec.Generation, ReadAt: at.UTC()})
	if err == nil {
		err = writeFileAtomic(a.sectionFile, b.Bytes())
	}
	if err != nil {
		a.warnCopy(err)
		return
	}
	a.copyRefused = false
}

// warnCopy logs the first failure to keep the copy.
func (a *app) warnCopy(err error) {
	a.statusMu.Lock()
	warned := a.copyWarned
	a.copyWarned = true
	a.statusMu.Unlock()
	if !warned {
		a.l.WarnE().Str("reason", errReason(err)).Msg("the product section's copy cannot be kept; without the hub the product may not run")
	}
}

// removeCopy removes the copy, if there is one.
func (a *app) removeCopy() {
	a.copyMu.Lock()
	defer a.copyMu.Unlock()
	a.unlinkCopy()
}

// unlinkCopy is removeCopy with copyMu held.
func (a *app) unlinkCopy() {
	if a.sectionFile == "" {
		return
	}
	if err := os.Remove(a.sectionFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		a.warnCopy(err)
	}
}

// dropForeignCopy removes a copy that does not name the agent with
// publicKey, so that another agent's section does not stay beside it.
func (a *app) dropForeignCopy(publicKey string) {
	if publicKey == "" || !a.keepsCopy() {
		return
	}
	a.copyMu.Lock()
	defer a.copyMu.Unlock()
	if _, err := a.readCopy(publicKey); errors.Is(err, errCopyKey) {
		a.l.WarnE().Str("reason", errReason(err)).Msg("the product section's copy is removed")
		a.unlinkCopy()
	}
}

// refused is what follows the admin's 401 to a call of the agent
// (identityRefused): the identity is not on record, so the product does not
// run in its name. The wait or the offline run ends, its Run waited for, the
// copy goes, and none is used until a good read has written another. off is
// nil before there is one. A product that runs on a link goes on: it is the
// link's to lose.
func (a *app) refused(s *session, off *offline) {
	if a.opts.Run == nil || !a.keepsCopy() {
		return
	}
	if off != nil {
		off.end()
	}
	a.copyMu.Lock()
	first := !a.copyRefused
	a.copyRefused = true
	a.unlinkCopy()
	a.copyMu.Unlock()
	if !first {
		return
	}
	a.l.Warn("the admin refused this agent's identity; the product section's copy is removed, and nothing runs from one until the section is read again")
	if off != nil {
		a.writeStatus(s, nil)
	}
}

// readCopy reads the copy and answers it when it names the agent with
// publicKey and its version is the hash of its config, whatever its age.
func (a *app) readCopy(publicKey string) (*sectionCopy, error) {
	data, err := os.ReadFile(a.sectionFile)
	if err != nil {
		return nil, err
	}
	var c sectionCopy
	if err := json.Unmarshal(data, &c); err != nil {
		// Not err: it may quote what the file holds.
		return nil, errors.New("it is not the expected JSON")
	}
	if publicKey == "" || c.PublicKey != publicKey {
		return nil, errCopyKey
	}
	if !isObject(c.Config) || sectionHash(c.Config) != c.Version {
		return nil, errCopyVersion
	}
	return &c, nil
}

// usableCopy is readCopy for a copy the product may run from now.
func (a *app) usableCopy(publicKey string) (*sectionCopy, error) {
	a.copyMu.Lock()
	refused := a.copyRefused
	a.copyMu.Unlock()
	if refused || !a.runsOffline() {
		return nil, os.ErrNotExist
	}
	c, err := a.readCopy(publicKey)
	if err != nil {
		return nil, err
	}
	if c.left(a.sectionMaxAge) <= 0 {
		return nil, errCopyAge
	}
	return c, nil
}

// sectionRun is what one call of Run applied, guarded by app.statusMu.
type sectionRun struct {
	version    string
	generation int64
	source     string
}

// beginRun records that Run is about to be called with sec; the answer
// stands for that call in setApplied. readAt is when sec was read from the
// hub.
func (a *app) beginRun(s *session, l *link, sec Section, source string, readAt time.Time) *sectionRun {
	r := &sectionRun{version: sec.Version, generation: sec.Generation, source: source}
	a.statusMu.Lock()
	a.applied = r
	a.sectionReadAt = readAt
	a.reporter.pokeApplied()
	a.statusMu.Unlock()
	a.writeStatus(s, l)
	return r
}

// setApplied records what the call r says it runs now (Env.Applied). A
// call that has been replaced says nothing any more.
func (a *app) setApplied(s *session, l *link, r *sectionRun, version string, generation int64) {
	a.statusMu.Lock()
	if a.applied != r || (r.version == version && r.generation == generation) {
		a.statusMu.Unlock()
		return
	}
	r.version, r.generation = version, generation
	a.reporter.pokeApplied()
	a.statusMu.Unlock()
	a.writeStatus(s, l)
}

// sectionSeen records a read that answered the section the agent knows. A
// new generation of the same bytes is what the product runs already.
func (a *app) sectionSeen(s *session, l *link, sec Section, readAt time.Time) {
	a.statusMu.Lock()
	a.sectionReadAt = readAt
	if r := a.applied; r != nil && r.version == sec.Version && r.generation != sec.Generation {
		r.generation = sec.Generation
		a.reporter.pokeApplied()
	}
	a.statusMu.Unlock()
	a.writeStatus(s, l)
}

// endRun records that the product of the call r does not run any more; a
// call that followed it stands.
func (a *app) endRun(r *sectionRun) {
	a.statusMu.Lock()
	defer a.statusMu.Unlock()
	if a.applied == r {
		a.applied = nil
	}
}

// productRuns reports whether a product runs, on a link or from the copy.
func (a *app) productRuns() bool {
	a.statusMu.Lock()
	defer a.statusMu.Unlock()
	return a.applied != nil
}

// sameIdentity reports whether two configurations are the same agent's: a
// copy is of one agent's section and never another's.
func sameIdentity(a, b *host.AgentConfig) bool {
	return a.AccountID == b.AccountID && a.Seed == b.Seed
}

// offline runs the product from the copy until the section is read from
// the hub. A link alone does not end it: a proxy in front of a hub that is
// down is one, and so is a NATS server whose admin does not answer yet.
type offline struct {
	a      *app
	s      *session
	cancel context.CancelFunc
	done   chan struct{}
	// stopped is set by stop. The product's loop on a link stops it at the
	// first good read, and app.run reads it once that loop has ended.
	stopped bool
}

// startOffline starts the wait for a good read of the section: after
// offlineAfter without one the product runs from the copy, until stop or
// until the copy is too old.
func (a *app) startOffline(ctx context.Context, s *session) *offline {
	octx, cancel := context.WithCancel(ctx)
	o := &offline{a: a, s: s, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(o.done)
		if !a.runsOffline() || !sleep(octx, a.offlineAfter) {
			return
		}
		o.run(octx)
	}()
	return o
}

// stop cancels the wait or the offline run and waits for it; one that has
// ended is nothing to do.
func (o *offline) stop() {
	o.stopped = true
	o.end()
}

// end is stop without the good read: the next wait begins only after one.
// Any goroutine may call it.
func (o *offline) end() {
	o.cancel()
	<-o.done
}

func (o *offline) run(ctx context.Context) {
	a := o.a
	publicKey := o.s.publicKey()
	c, err := a.usableCopy(publicKey)
	if errors.Is(err, errCopyKey) {
		a.dropForeignCopy(publicKey)
		return
	}
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			a.l.WarnE().Str("reason", errReason(err)).Msg("the product section was not read from the hub, and its copy is not used")
		}
		return
	}
	a.l.InfoE().Str("version", c.Version).Int64("generation", c.Generation).Time("read_at", c.ReadAt).
		Msg("the product section was not read from the hub; running the product from its copy")

	sec := Section{Config: c.Config, Version: c.Version, Generation: c.Generation}
	var (
		cur *runCall
		r   *sectionRun
	)
	retry := newRetry(a.runRetry)
	defer retry.clear()
	defer func() { a.endRun(r) }()
	defer func() { cur.stop() }()
	start := func() {
		retry.clear()
		r = a.beginRun(o.s, nil, sec, sourceCopy, c.ReadAt)
		cur = a.callProduct(ctx, a.env(o.s, nil, sec, r, nil))
	}
	start()
	for {
		age := time.NewTimer(min(max(c.left(a.sectionMaxAge), 0), offlineAgeCheck))
		var exited <-chan error
		if cur != nil {
			exited = cur.exited
		}
		select {
		case <-ctx.Done():
			age.Stop()
			return
		case err := <-exited:
			cur = nil
			if err != nil && ctx.Err() == nil {
				a.l.WarnE().Str("reason", errReason(err)).Dur("retry", a.runRetry).Msg("product run failed; running it again later")
				retry.set()
			}
		case <-retry.c:
			retry.clear()
			start()
		case <-age.C:
			if c.left(a.sectionMaxAge) > 0 {
				continue
			}
			cur.stop()
			cur = nil
			a.endRun(r)
			a.writeStatus(o.s, nil)
			a.l.WarnE().Time("read_at", c.ReadAt).Msg("the product section's copy is too old; the product is stopped until the section is read from the hub")
			return
		}
		age.Stop()
	}
}
