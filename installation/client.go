package installation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	// DefaultTimeout bounds a call that names no other.
	DefaultTimeout = 10 * time.Second
	// DefaultMaxAnswer bounds the answer read of a call that names no other.
	DefaultMaxAnswer = 8 << 20
	// accountHeader names the account of the bearer.
	accountHeader = "X-Blackbox-AccountID"
)

// ErrUnavailable is wrapped by every call the other service did not answer:
// no connection, a timeout, a 5xx, an answer past its bound or one that does
// not decode, and a refusal of this process's own token. It never means
// "no", "not found" or "empty". A route that rests on the call answers 503
// with Retry-After.
var ErrUnavailable = errors.New("the service does not answer now")

// ClientOptions are where another service is and who asks it.
type ClientOptions struct {
	// BaseURL is https://host[:port] of the service.
	BaseURL string
	// Token is this process's own bearer, read at each request
	// (Session.Token). Account is its identity's account.
	Token   func() (string, error)
	Account string
	// Client carries the trusted authorities (its Transport). Its redirect
	// policy is not used. Nil trusts the system's.
	Client *http.Client
}

// Call is one request to another service.
type Call struct {
	Method string
	// Path begins with "/". Each {name} in it stands for Vars[name], sent as
	// one escaped segment. Errors and log lines name the path as it is
	// written here, never a value.
	Path  string
	Vars  map[string]string
	Query url.Values
	// Body is sent as JSON; nil sends none.
	Body any

	// Bearer and Account forward a person's own bearer in place of the
	// process's token. Never both: with Bearer the process's token is not
	// read, and without it Account is not.
	Bearer  string
	Account string
	// Open sends no bearer: pairing, sign-in and renewal carry their proof
	// in the body. Account names the account, when the route asks for it.
	Open bool

	Timeout   time.Duration // DefaultTimeout when zero
	MaxAnswer int64         // DefaultMaxAnswer when zero
}

// Answer is what the other service said. A redirect is an answer like any
// other: it is not followed.
type Answer struct {
	Status int
	Header http.Header
	Body   []byte
}

// UnansweredError is a 5xx of the other service. It wraps ErrUnavailable:
// whatever the status, nothing was said. The status is for who waits, and for
// a log line: a 503 is a service that is there and asks to be asked again.
type UnansweredError struct {
	// Route is the method and the path as Call wrote it.
	Route  string
	Status int
}

func (e *UnansweredError) Error() string {
	return fmt.Sprintf("%s: %s: status %d", e.Route, ErrUnavailable, e.Status)
}

func (e *UnansweredError) Unwrap() error { return ErrUnavailable }

// Decode reads the answer's JSON into v. One that does not decode is no
// answer: the error wraps ErrUnavailable and quotes nothing of it.
func (a Answer) Decode(v any) error {
	if err := json.Unmarshal(a.Body, v); err != nil {
		return fmt.Errorf("%w: the answer (%d) does not decode", ErrUnavailable, a.Status)
	}
	return nil
}

// RefusedError is a 401 or 403 of the other service to this process's own
// token: it is about this process and wraps ErrUnavailable, so that it never
// reaches who asked as a refusal of theirs. Whoever sees one writes one
// error line with the route.
type RefusedError struct {
	// Route is the method and the path as Call wrote it.
	Route  string
	Status int
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("%s: this process is refused (%d)", e.Route, e.Status)
}

func (e *RefusedError) Unwrap() error { return ErrUnavailable }

var pathVar = regexp.MustCompile(`\{([^{}/]+)\}`)

// target builds the address of a call. Its errors name the path as written.
func (c Call) target(baseURL string) (string, error) {
	base, err := url.Parse(baseURL)
	if err != nil || base.Scheme != "https" || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return "", errors.New("installation: the address of a service is https://host[:port]")
	}
	if !strings.HasPrefix(c.Path, "/") || strings.ContainsAny(c.Path, "?#") {
		return "", fmt.Errorf("installation: %q is no path", c.Path)
	}
	bad := ""
	path := pathVar.ReplaceAllStringFunc(c.Path, func(m string) string {
		name := m[1 : len(m)-1]
		v := c.Vars[name]
		if v == "" || v == "." || v == ".." {
			bad = name
		}
		return url.PathEscape(v)
	})
	if bad != "" {
		return "", fmt.Errorf("installation: %s: {%s} is no segment of a path", c.Path, bad)
	}
	target := strings.TrimRight(baseURL, "/") + path
	if len(c.Query) > 0 {
		target += "?" + c.Query.Encode()
	}
	return target, nil
}

// Send makes one call. It answers an Answer for every status below 500, a
// 404 and a 409 as much as a 200, but for a 401 or a 403 to the process's
// own token, which is a *RefusedError. A 5xx is an *UnansweredError. Every
// other failure wraps ErrUnavailable, and the end of ctx besides. No error
// quotes a URL, a query, a body or a token.
func Send(ctx context.Context, o ClientOptions, c Call) (Answer, error) {
	route := c.Method + " " + c.Path
	target, err := c.target(o.BaseURL)
	if err != nil {
		return Answer{}, err
	}
	var body io.Reader
	if c.Body != nil {
		raw, err := json.Marshal(c.Body)
		if err != nil {
			return Answer{}, fmt.Errorf("installation: %s: the body does not encode", route)
		}
		body = bytes.NewReader(raw)
	}
	bearer, account := c.Bearer, c.Account
	own := !c.Open && bearer == ""
	if own {
		account = o.Account
		if o.Token == nil {
			return Answer{}, fmt.Errorf("%s: %w: this process has no token", route, ErrUnavailable)
		}
		if bearer, err = o.Token(); err != nil || bearer == "" {
			return Answer{}, fmt.Errorf("%s: %w: this process has no token now", route, ErrUnavailable)
		}
	}
	timeout, limit := c.Timeout, c.MaxAnswer
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if limit <= 0 {
		limit = DefaultMaxAnswer
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, c.Method, target, body)
	if err != nil {
		return Answer{}, fmt.Errorf("installation: %s: the request is not valid", route)
	}
	r.Header.Set("Accept", "application/json")
	if c.Body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if account != "" {
		r.Header.Set(accountHeader, account)
	}
	if !c.Open {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if o.Client != nil {
		client.Transport = o.Client.Transport
	}
	silent := func(why string) (Answer, error) {
		if err := parent.Err(); err != nil {
			return Answer{}, fmt.Errorf("%s: %w: %w", route, ErrUnavailable, err)
		}
		return Answer{}, fmt.Errorf("%s: %w: %s", route, ErrUnavailable, why)
	}
	resp, err := client.Do(r)
	if err != nil {
		// A url.Error quotes the address: its kind alone goes on.
		if ctx.Err() != nil {
			return silent("no answer in time")
		}
		return silent("no connection")
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusInternalServerError {
		if parent.Err() != nil {
			return silent("")
		}
		return Answer{}, &UnansweredError{Route: route, Status: resp.StatusCode}
	}
	if own && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
		return Answer{}, &RefusedError{Route: route, Status: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return silent("the answer broke off")
	}
	if int64(len(raw)) > limit {
		return silent("the answer is larger than its bound")
	}
	return Answer{Status: resp.StatusCode, Header: resp.Header, Body: raw}, nil
}
