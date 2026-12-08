package admin

import (
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/platform/logentry"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/storemetrics"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

// collectorService is the per-account service user the collectors connect as.
const collectorService = "log_collector"

// CollectorOptions configures the NATS connections the collectors open.
type CollectorOptions struct {
	// Application names the NATS connections ({Application}_log_collector).
	Application string
	// ControllerURL is the NATS URL of the controller.
	ControllerURL string
	// TLS client credentials the controller verifies, normally the admin
	// server's own certificate and the CA it trusts.
	PrivateKey  []byte
	Certificate []byte
	CA          []byte
}

// Collectors pull every service's log and metrics events into the admin
// server's log and metrics stores. NATS accounts isolate subjects, so a
// publisher inside a tenant account (a host agent, a tenant-scoped service)
// is invisible to a subscriber in SYS. The collectors therefore subscribe
// once per account, as that account's own log_collector service user, and
// follow accounts as they are created and deleted.
type Collectors struct {
	adminServer *AdminServer
	opts        CollectorOptions

	mu       sync.Mutex
	clients  map[string]*messenger.Client // by account ID
	sessions map[string]collectorSession  // by account ID
	closed   bool
	// stop ends the claims retry and the drop report; nil when none runs.
	stop chan struct{}
}

// collectorSession is what the collectors use of the service session of
// an account's log_collector identity: the credentials to connect with,
// kept current on the attached client, and a close.
//
// It is the part of AdminServer.NewServiceSession's ServiceSession that
// the collectors call (contract 1.4); until that type is built,
// openCollectorSession answers the stored credentials, not renewed.
type collectorSession interface {
	Credentials() user.Credentials
	Attach(mc *messenger.Client)
	Close()
}

// storedCollectorSession is a collectorSession over the credentials the
// store holds, as the collectors used before sessions: it renews nothing.
type storedCollectorSession struct{ creds user.Credentials }

func (s storedCollectorSession) Credentials() user.Credentials { return s.creds }
func (storedCollectorSession) Attach(*messenger.Client)        {}
func (storedCollectorSession) Close()                          {}

// openCollectorSession opens the session of the log_collector identity of
// an account. When ServiceSession is built it becomes
// adminServer.NewServiceSession(accountName, collectorService).
func (col *Collectors) openCollectorSession(accountID, accountName string) (collectorSession, error) {
	_ = accountName
	sc, err := col.adminServer.serviceCredentialsForAccount(accountID, collectorService)
	if err != nil {
		return nil, err
	}
	return storedCollectorSession{creds: *sc}, nil
}

// StartCollectors subscribes to the log and metrics subjects in every
// account known to the store and registers the collectors with the admin
// server so new and deleted accounts are followed. At least one of the log,
// metrics, and AI usage stores must be initialized, or the NATS API must
// have been started (StartNATSAPI): the per-account connections also serve
// it.
func (adminServer *AdminServer) StartCollectors(opts CollectorOptions) (*Collectors, error) {
	if adminServer.logStore == nil && adminServer.metricsStore == nil && adminServer.aiUsageStore == nil && adminServer.NATSAPI() == nil {
		return nil, errors.New("collectors: no log, metrics, or ai usage store initialized and no nats api")
	}
	accounts, err := adminServer.st.GetAccounts()
	if err != nil {
		return nil, err
	}
	col := &Collectors{
		adminServer: adminServer,
		opts:        opts,
		clients:     make(map[string]*messenger.Client),
		sessions:    make(map[string]collectorSession),
	}
	for _, account := range *accounts {
		col.AddAccount(account.ID, account.Name)
	}
	adminServer.collectors = col
	// The SYS connection is the one that may tell the controller of
	// accounts signed again at start.
	if systemAccountID, err := adminServer.GetSysAccountID(); err == nil && systemAccountID != "" {
		if nc := col.Conn(systemAccountID); nc != nil {
			if err := adminServer.PushAccountClaims(nc); err != nil {
				adminServer.Logger.ErrorE().Err(err).Msg("collectors: pushing account claims failed")
			}
		}
	}
	// What the controller did not take, now or later, is pushed again
	// without waiting for the next start.
	col.stop = make(chan struct{})
	go col.retryClaimsLoop(col.stop)
	go col.reportDropsLoop(col.stop)
	return col, nil
}

// Collectors returns the running collectors, or nil when none were started.
func (adminServer *AdminServer) Collectors() *Collectors {
	return adminServer.collectors
}

// AddAccount opens a collector connection inside the given account. It is
// idempotent per account ID and a no-op after Close.
func (col *Collectors) AddAccount(accountID, accountName string) {
	col.mu.Lock()
	defer col.mu.Unlock()
	if col.closed {
		return
	}
	if _, ok := col.clients[accountID]; ok {
		return
	}
	l := col.adminServer.Logger
	session, err := col.openCollectorSession(accountID, accountName)
	if err != nil {
		l.ErrorE().Str("accountID", accountID).Str("account", accountName).Err(err).Msg("collectors: service credentials failed")
		return
	}
	sc := session.Credentials()
	mc, err := messenger.NewClient(&messenger.ClientOptions{
		Application:   col.opts.Application,
		Component:     collectorService,
		ControllerURL: col.opts.ControllerURL,
		AccountID:     accountID,
		PrivateKey:    col.opts.PrivateKey,
		Certificate:   col.opts.Certificate,
		CA:            col.opts.CA,
		JWT:           sc.JWT,
		Seed:          sc.Seed,
	})
	if err != nil {
		session.Close()
		l.ErrorE().Str("accountID", accountID).Str("account", accountName).Err(err).Msg("collectors: connect failed")
		return
	}
	session.Attach(mc)
	if ls := col.adminServer.logStore; ls != nil {
		if err := subscribeLogs(mc.Client.Conn, accountID, ls); err != nil {
			l.ErrorE().Str("accountID", accountID).Str("account", accountName).Err(err).Msg("collectors: log subscribe failed")
		}
	}
	if ms := col.adminServer.metricsStore; ms != nil {
		mc.SubscribeRaw(storemetrics.NATSSubjectWildcard, func(data []byte) {
			var entry storemetrics.StoreMetricsEntry
			if err := json.Unmarshal(data, &entry); err != nil {
				return
			}
			_ = ms.PutMetricsEntry(&entry)
		})
	}
	if us := col.adminServer.aiUsageStore; us != nil {
		if err := subscribeAIUsage(mc.Client.Conn, accountID, us); err != nil {
			l.ErrorE().Str("accountID", accountID).Str("account", accountName).Err(err).Msg("collectors: ai usage subscribe failed")
		}
	}
	if api := col.adminServer.NATSAPI(); api != nil {
		if err := api.Serve(accountID, mc.Client.Conn); err != nil {
			l.ErrorE().Str("accountID", accountID).Str("account", accountName).Err(err).Msg("collectors: nats api serve failed")
		}
	}
	// The nodes account's connection also takes node statuses (nodes.go).
	col.adminServer.subscribeNodeStatus(accountID, mc.Client.Conn)
	col.clients[accountID] = mc
	if col.sessions == nil {
		col.sessions = make(map[string]collectorSession)
	}
	col.sessions[accountID] = session
	l.InfoE().Str("accountID", accountID).Str("account", accountName).Msg("collectors: subscribed to account logs and metrics")
}

// RemoveAccount closes the collector connection for a deleted account.
func (col *Collectors) RemoveAccount(accountID string) {
	col.mu.Lock()
	defer col.mu.Unlock()
	if mc, ok := col.clients[accountID]; ok {
		if api := col.adminServer.NATSAPI(); api != nil {
			_ = api.Stop(accountID)
		}
		mc.Close()
		delete(col.clients, accountID)
	}
	if s, ok := col.sessions[accountID]; ok {
		s.Close()
		delete(col.sessions, accountID)
	}
}

// Conn returns the collector connection inside an account, or nil when
// the account is not collected. The connection stays the collectors' own.
func (col *Collectors) Conn(accountID string) *nats.Conn {
	col.mu.Lock()
	defer col.mu.Unlock()
	if mc, ok := col.clients[accountID]; ok && mc.Client != nil {
		return mc.Client.Conn
	}
	return nil
}

// Accounts returns the IDs of the accounts currently being collected.
func (col *Collectors) Accounts() []string {
	col.mu.Lock()
	defer col.mu.Unlock()
	ids := make([]string, 0, len(col.clients))
	for id := range col.clients {
		ids = append(ids, id)
	}
	return ids
}

// Close closes every collector connection.
func (col *Collectors) Close() {
	col.mu.Lock()
	defer col.mu.Unlock()
	if col.stop != nil && !col.closed {
		close(col.stop)
	}
	col.closed = true
	for id, mc := range col.clients {
		mc.Close()
		delete(col.clients, id)
	}
	for id, s := range col.sessions {
		s.Close()
		delete(col.sessions, id)
	}
	col.reportDrops()
}

// reportDropsLoop writes the drop report once a minute until stop closes.
func (col *Collectors) reportDropsLoop(stop <-chan struct{}) {
	t := time.NewTicker(collectReportEvery)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			col.reportDrops()
		}
	}
}

// reportDrops writes one warn line for each account and kind that had
// drops since the last report.
func (col *Collectors) reportDrops() {
	if ls := col.adminServer.logStore; ls != nil {
		ls.gate.report(col.adminServer.Logger, ls.now())
	}
	if us := col.adminServer.aiUsageStore; us != nil {
		us.gate.report(col.adminServer.Logger, us.now())
	}
}

// subscribeLogs collects every log entry published in the account nc
// belongs to. What it drops is counted for the drop report, never logged
// one by one: that would recurse into the log collector.
func subscribeLogs(nc *nats.Conn, accountID string, ls *LogStore) error {
	_, err := nc.Subscribe(logentry.NATSSubjectWildcard, func(msg *nats.Msg) {
		_ = ls.Collect(accountID, msg.Subject, msg.Data)
	})
	return err
}

// subscribeAIUsage stores every AI usage record and heartbeat published in
// the account nc belongs to. What it drops is counted for the drop report,
// never logged one by one: that would recurse into the log collector.
func subscribeAIUsage(nc *nats.Conn, accountID string, us *AIUsageStore) error {
	_, err := nc.Subscribe(usage.SubjectWildcard, func(msg *nats.Msg) {
		_ = us.handleAIUsageMessage(accountID, msg.Subject, msg.Data)
	})
	return err
}

// The kinds and the reasons of the drop report.
const (
	collectKindLog       = "log"
	collectKindUsage     = "usage"
	collectKindHeartbeat = "heartbeat"

	dropSubject  = "subject"
	dropSize     = "size"
	dropDecode   = "decode"
	dropRate     = "rate"
	dropReserved = "reserved"
	dropAhead    = "ahead"
	dropOld      = "old"
	dropSender   = "sender"
)

// collectReportEvery is how often the drop report is written.
const collectReportEvery = time.Minute

// collectReportSenders bounds the senders a report keeps apart for an
// account and kind; the rest are counted in the total alone.
const collectReportSenders = 64

// collectAhead is how far past its arrival a message may be dated.
const collectAhead = time.Minute

// collectNamePattern is what a service or instance token must be.
var collectNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// collectSender reports whether a subject's last token is a sender: the
// public key of a user identity.
func collectSender(token string) bool {
	return nkeys.IsValidPublicUserKey(token)
}

// collectDrop is the error of a message a collector dropped.
type collectDrop struct{ kind, reason string }

func (d *collectDrop) Error() string {
	return "collectors: " + d.kind + " dropped: " + d.reason
}

// collectLimits are a collector's rates, per second, and bursts.
type collectLimits struct {
	senderRate, senderBurst   float64
	accountRate, accountBurst float64
}

var (
	// logCollectLimits: per sender 100 entries a second with a burst of
	// 300; per account 1,000 a second.
	logCollectLimits = collectLimits{senderRate: 100, senderBurst: 300, accountRate: 1000, accountBurst: 1000}
	// usageCollectLimits: per sender 50 messages a second with a burst of
	// 1,000 (an outbox flush is 500); per account 500 a second, with the
	// same burst so that one flush and its heartbeat pass.
	usageCollectLimits = collectLimits{senderRate: 50, senderBurst: 1000, accountRate: 500, accountBurst: 1000}
)

// tokenBucket is a rate limit: tokens refill at a rate up to a burst.
type tokenBucket struct {
	tokens float64
	last   time.Time
}

// refill adds what the time since the last call earned, up to burst, and
// reports whether a token is there.
func (b *tokenBucket) refill(now time.Time, rate, burst float64) bool {
	if b.last.IsZero() {
		b.tokens = burst
	} else if el := now.Sub(b.last).Seconds(); el > 0 {
		b.tokens = min(burst, b.tokens+el*rate)
	}
	if now.After(b.last) {
		b.last = now
	}
	return b.tokens >= 1
}

// take refills the bucket and takes a token if one is there.
func (b *tokenBucket) take(now time.Time, rate, burst float64) bool {
	if !b.refill(now, rate, burst) {
		return false
	}
	b.tokens--
	return true
}

// full reports whether the bucket has refilled by now, so forgetting it
// changes nothing.
func (b *tokenBucket) full(now time.Time, rate, burst float64) bool {
	return b.tokens+now.Sub(b.last).Seconds()*rate >= burst
}

type gateSender struct{ account, sender string }

type gateDropKey struct{ account, kind string }

type gateDrops struct {
	total   int
	senders map[string]int
	reasons map[string]int
}

// collectGate holds a collector's rate buckets, per sender and per
// account, and the drops not yet reported.
type collectGate struct {
	limits   collectLimits
	mu       sync.Mutex
	senders  map[gateSender]*tokenBucket
	accounts map[string]*tokenBucket
	drops    map[gateDropKey]*gateDrops
}

func newCollectGate(limits collectLimits) *collectGate {
	return &collectGate{
		limits:   limits,
		senders:  map[gateSender]*tokenBucket{},
		accounts: map[string]*tokenBucket{},
		drops:    map[gateDropKey]*gateDrops{},
	}
}

// allow takes a token of the sender's bucket, then of the account's. A
// sender over its own rate takes nothing of the account's, and an account
// over its rate makes no bucket for a new sender.
func (g *collectGate) allow(account, sender string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	a := g.accounts[account]
	if a == nil {
		a = &tokenBucket{}
		g.accounts[account] = a
	}
	if !a.refill(now, g.limits.accountRate, g.limits.accountBurst) {
		return false
	}
	k := gateSender{account, sender}
	b := g.senders[k]
	if b == nil {
		b = &tokenBucket{}
		g.senders[k] = b
	}
	if !b.take(now, g.limits.senderRate, g.limits.senderBurst) {
		return false
	}
	return a.take(now, g.limits.accountRate, g.limits.accountBurst)
}

// drop counts a dropped message and returns its error.
func (g *collectGate) drop(account, sender, kind, reason string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	k := gateDropKey{account, kind}
	d := g.drops[k]
	if d == nil {
		d = &gateDrops{senders: map[string]int{}, reasons: map[string]int{}}
		g.drops[k] = d
	}
	d.total++
	if _, ok := d.senders[sender]; ok || len(d.senders) < collectReportSenders {
		d.senders[sender]++
	}
	d.reasons[reason]++
	return &collectDrop{kind: kind, reason: reason}
}

// most is the key with the largest count, the least key among equals.
func most(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	best := ""
	for i, k := range keys {
		if i == 0 || m[k] > m[best] {
			best = k
		}
	}
	return best
}

// report writes one warn line, collectors: dropped, for each account and
// kind with drops since the last report, and forgets the buckets that
// have refilled. The line names the account, the sender and the reason
// with the most drops, the kind and the count; never a field of a
// message.
func (g *collectGate) report(l *logger.Logger, now time.Time) {
	g.mu.Lock()
	drops := g.drops
	g.drops = map[gateDropKey]*gateDrops{}
	for k, b := range g.senders {
		if b.full(now, g.limits.senderRate, g.limits.senderBurst) {
			delete(g.senders, k)
		}
	}
	for k, b := range g.accounts {
		if b.full(now, g.limits.accountRate, g.limits.accountBurst) {
			delete(g.accounts, k)
		}
	}
	g.mu.Unlock()
	if l == nil {
		return
	}
	keys := make([]gateDropKey, 0, len(drops))
	for k := range drops {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].account != keys[j].account {
			return keys[i].account < keys[j].account
		}
		return keys[i].kind < keys[j].kind
	})
	for _, k := range keys {
		d := drops[k]
		l.WarnE().Str("account", k.account).Str("sender", most(d.senders)).Str("kind", k.kind).
			Str("reason", most(d.reasons)).Int("count", d.total).Int("senders", len(d.senders)).
			Msg("collectors: dropped")
	}
}

// parseCollectSubject splits a subject of the form
// {prefix}.{name}.{sender} into the name and the sender, the sender ""
// for the legacy form {prefix}.{name}. It reports false for anything else.
func parseCollectSubject(subject, prefix string) (name, sender string, ok bool) {
	rest, found := strings.CutPrefix(subject, prefix+".")
	if !found {
		return "", "", false
	}
	name, sender, keyed := strings.Cut(rest, ".")
	if !collectNamePattern.MatchString(name) {
		return "", "", false
	}
	if keyed && !collectSender(sender) {
		return "", "", false
	}
	return name, sender, true
}

// legacySender is the rate bucket of a message on a legacy subject, which
// names no sender: one per account and name.
func legacySender(name string) string { return "legacy:" + name }
