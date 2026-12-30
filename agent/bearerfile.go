package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Bearer files for programs beside the agent. --bearer-file FILE keeps the
// agent's JWT, which is good at every service and reads the agent's secrets.
// --bearer-file NAME=FILE keeps a token that is good at the service NAME
// alone (docs/INSTALLATION.md, "Bearers for one service"), renewed at half
// of its life. The JWT never goes into such a file: an admin server that
// makes no such token leaves it unwritten, and the agent is not ready.

// bearerEvery is how often the agent looks whether a service's file wants
// another token.
const bearerEvery = 30 * time.Second

// serviceBearer is one --bearer-file NAME=FILE.
type serviceBearer struct {
	audience, file string
	// written is the token the file holds, "" for none (session.mu).
	written string
	// failed is set while no token can be had, so that a wait is logged once.
	failed bool
}

// parseBearerFiles reads the --bearer-file flags: a FILE for the JWT, the
// last one given, and a NAME=FILE for each service.
func parseBearerFiles(flags []string) (own string, services []*serviceBearer, err error) {
	files := map[string]bool{}
	for _, f := range flags {
		name, file, ok := strings.Cut(f, "=")
		if !ok || !audienceName.MatchString(name) {
			// A path that has a "=" further on is a path.
			own = f
			continue
		}
		if file == "" {
			return "", nil, fmt.Errorf("--bearer-file %s= names no file", name)
		}
		if files[cleanPath(file)] {
			return "", nil, errors.New("--bearer-file: two services cannot share a file")
		}
		files[cleanPath(file)] = true
		services = append(services, &serviceBearer{audience: name, file: file})
	}
	if own != "" && files[cleanPath(own)] {
		return "", nil, errors.New("--bearer-file: the agent's JWT and a service's token cannot share a file")
	}
	return own, services, nil
}

// keepServiceBearers keeps the services' files current over l until ctx
// ends.
func (a *app) keepServiceBearers(ctx context.Context, s *session, l *link) {
	tokens := s.serviceTokens(l)
	wait := a.attemptWait
	for {
		ok := true
		for _, b := range s.serviceBearers {
			ok = a.keepServiceBearer(ctx, s, tokens, b) && ok
		}
		if ctx.Err() != nil {
			return
		}
		a.bearersKept(s, l)
		next := a.bearerEvery
		if ok {
			wait = a.attemptWait
		} else {
			next = min(wait, a.bearerEvery)
			wait = 2 * next
		}
		if !sleep(ctx, next) {
			return
		}
	}
}

// keepServiceBearer writes the token of one service when it is another than
// the file holds. Without a token there is no file: one that is over tells
// its reader nothing.
func (a *app) keepServiceBearer(ctx context.Context, s *session, tokens *serviceTokens, b *serviceBearer) bool {
	token, err := tokens.token(ctx, b.audience)
	if ctx.Err() != nil {
		return false
	}
	s.mu.Lock()
	held := b.written
	s.mu.Unlock()
	switch {
	case err != nil:
		if held != "" {
			s.removeBearerFile(b.file)
		}
		token = ""
	case token != held:
		if err = writeFileAtomic(b.file, []byte(token)); err != nil {
			token = held
		}
	}
	s.mu.Lock()
	b.written = token
	s.mu.Unlock()
	if err != nil {
		if !b.failed {
			a.l.WarnE().Str("service", b.audience).Str("reason", errReason(err)).Msg("no bearer file for one service; trying again")
		}
		b.failed = true
		return false
	}
	if b.failed {
		a.l.InfoE().Str("service", b.audience).Msg("the bearer file for one service is written again")
	}
	b.failed = false
	return true
}

// dropEndedBearers removes the files whose token ran out while there is no
// link to ask for another over.
func (a *app) dropEndedBearers(s *session) {
	for _, b := range s.serviceBearers {
		s.mu.Lock()
		held := b.written
		s.mu.Unlock()
		if held == "" || s.bearerTokens.lasts(b.audience) {
			continue
		}
		s.removeBearerFile(b.file)
		s.mu.Lock()
		b.written = ""
		s.mu.Unlock()
	}
}

// bearersKept writes the status once the last bearer file is there, when
// nothing else the agent waits for would.
func (a *app) bearersKept(s *session, l *link) {
	a.statusMu.Lock()
	due := !a.ready && a.synced && s.bearerReady()
	a.statusMu.Unlock()
	if due {
		a.writeStatus(s, l)
	}
}
