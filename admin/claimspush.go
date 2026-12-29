package admin

import (
	"errors"
	"sync"
	"time"

	"github.com/bboxsys/platform/messenger"
	"github.com/nats-io/nats.go"
)

// claimsPushService is the system account's service identity the admin's
// own claims connection signs in as.
const claimsPushService = "claims_push"

// claimsPusher keeps the admin's own connection in the system account and
// pushes the queued account JWTs on it, for a process that runs no
// collectors (StartClaimsPush).
type claimsPusher struct {
	as *AdminServer
	// open connects in the system account; the function it returns
	// closes the connection and its credentials' renewal.
	open func() (*nats.Conn, func(), error)

	mu        sync.Mutex
	nc        *nats.Conn
	closeConn func()
	lastOpen  time.Time

	stop chan struct{}
	done chan struct{}
	once sync.Once
}

// StartClaimsPush opens a connection of the admin's own in the system
// account, as its claims_push service identity (credentials renewed like a
// ServiceSession's), over opts' controller URL and TLS, and pushes on it
// the account JWTs the controller has not taken: the ones signed again at
// start and every later change a revocation or a deletion makes
// (pushAccountNow). What stays queued is pushed again when the connection
// comes back and every minute while it is up, and a connection that cannot
// be opened is tried again every minute. The admin server's Close stops it.
//
// The collectors do the same on their own system connection
// (StartCollectors): a process that runs them does not call this. A
// process that runs none calls it once its controller runs; without
// either, a revocation reaches a running controller only when it fetches
// the account again. opts.Application names the connection.
func (adminServer *AdminServer) StartClaimsPush(opts CollectorOptions) error {
	if opts.ControllerURL == "" {
		return errors.New("claims push: no controller URL")
	}
	return adminServer.startClaimsPush(func() (*nats.Conn, func(), error) {
		sys, err := adminServer.GetSysAccountID()
		if err != nil || sys == "" {
			return nil, nil, errors.New("claims push: no system account")
		}
		session, err := adminServer.newAccountServiceSession(sys, "SYS", claimsPushService)
		if err != nil {
			return nil, nil, err
		}
		sc := session.Credentials()
		mc, err := messenger.NewClient(&messenger.ClientOptions{
			Application:   opts.Application,
			Component:     claimsPushService,
			ControllerURL: opts.ControllerURL,
			AccountID:     sys,
			PrivateKey:    opts.PrivateKey,
			Certificate:   opts.Certificate,
			CA:            opts.CA,
			JWT:           sc.JWT,
			Seed:          sc.Seed,

			ReconnectForever: opts.ReconnectForever,
		})
		if err != nil {
			session.Close()
			return nil, nil, err
		}
		session.Attach(mc)
		return mc.Client.Conn, func() {
			mc.Close()
			session.Close()
		}, nil
	})
}

// startClaimsPush is StartClaimsPush with the connection's opening given.
func (adminServer *AdminServer) startClaimsPush(open func() (*nats.Conn, func(), error)) error {
	p := &claimsPusher{as: adminServer, open: open, stop: make(chan struct{}), done: make(chan struct{})}
	if !adminServer.claimsPush.CompareAndSwap(nil, p) {
		return errors.New("claims push: already started")
	}
	var r claimsRetry
	p.look(&r, time.Now())
	go p.loop(&r)
	return nil
}

// claimsConn is the admin's own system connection when it is up, else nil.
func (adminServer *AdminServer) claimsConn() *nats.Conn {
	p := adminServer.claimsPush.Load()
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.nc == nil || !p.nc.IsConnected() {
		return nil
	}
	return p.nc
}

// stopClaimsPush stops the loop and closes the connection. It may be
// called more than once.
func (adminServer *AdminServer) stopClaimsPush() {
	p := adminServer.claimsPush.Load()
	if p == nil {
		return
	}
	p.once.Do(func() {
		close(p.stop)
		<-p.done
		p.mu.Lock()
		closeConn := p.closeConn
		p.nc, p.closeConn = nil, nil
		p.mu.Unlock()
		if closeConn != nil {
			closeConn()
		}
	})
}

func (p *claimsPusher) loop(r *claimsRetry) {
	defer close(p.done)
	t := time.NewTicker(claimsRetryPoll)
	defer t.Stop()
	for {
		select {
		case <-p.stop:
			return
		case now := <-t.C:
			p.look(r, now)
		}
	}
}

// look opens the connection when there is none (at once the first time,
// then at most every claimsRetryEvery) and pushes the queue over it as
// the collectors' retry does (retryClaimsOn).
func (p *claimsPusher) look(r *claimsRetry, now time.Time) {
	p.mu.Lock()
	if p.nc != nil && p.nc.IsClosed() {
		// The client gave up reconnecting: open a new one.
		closeConn := p.closeConn
		p.nc, p.closeConn = nil, nil
		p.mu.Unlock()
		if closeConn != nil {
			closeConn()
		}
		p.mu.Lock()
	}
	if p.nc == nil && (p.lastOpen.IsZero() || now.Sub(p.lastOpen) >= claimsRetryEvery) {
		p.lastOpen = now
		p.mu.Unlock()
		nc, closeConn, err := p.open()
		p.mu.Lock()
		if err != nil {
			p.as.Logger.WarnE().Err(err).Msg("claims push: connecting in the system account failed; tried again in a minute")
		} else {
			p.nc, p.closeConn = nc, closeConn
		}
	}
	nc := p.nc
	p.mu.Unlock()
	p.as.retryClaimsOn(r, nc, now)
}
