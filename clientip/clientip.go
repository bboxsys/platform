package clientip

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
)

// trustedProxies are the networks whose X-Forwarded-For is believed. None
// by default: the address is the connection's peer.
var trustedProxies atomic.Pointer[[]netip.Prefix]

// SetTrustedProxies sets, for the whole process, the networks of the proxies
// in front of its servers. A request whose peer is in one of them is taken
// from the X-Forwarded-For entries those proxies appended; nil or empty
// trusts none. Call it at start, before the servers take requests.
func SetTrustedProxies(prefixes []netip.Prefix) {
	cleaned := make([]netip.Prefix, 0, len(prefixes))
	for _, p := range prefixes {
		if p.IsValid() {
			cleaned = append(cleaned, netip.PrefixFrom(p.Addr().Unmap(), unmappedBits(p)).Masked())
		}
	}
	trustedProxies.Store(&cleaned)
}

// unmappedBits is the prefix length of p once an IPv4-mapped address is
// written as IPv4.
func unmappedBits(p netip.Prefix) int {
	if p.Addr().Is4In6() {
		if b := p.Bits() - 96; b >= 0 {
			return b
		}
		return 0
	}
	return p.Bits()
}

func trusted(a netip.Addr) bool {
	list := trustedProxies.Load()
	if list == nil {
		return false
	}
	a = a.Unmap()
	for _, p := range *list {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

type ClientIP struct {
}

func (clientip *ClientIP) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(NewContext(r.Context(), FromRequest(r)))
		next.ServeHTTP(w, r)
	})
}

func NewClientIP(component string) *ClientIP {
	clientip := ClientIP{}
	return &clientip
}

// FromRequest returns the client address of r: the connection's peer,
// unless the peer is a trusted proxy (SetTrustedProxies). Then the
// X-Forwarded-For entries are walked from the right, the trusted ones
// skipped, and the first one that is not trusted is the client; when every
// entry is trusted, the left-most is. An entry that is not an address ends
// the walk at the peer. A request bridged from NATS has no peer address.
func FromRequest(r *http.Request) net.IP {
	peer, ok := peerAddr(r.RemoteAddr)
	if !ok {
		return peerFallback(r.RemoteAddr)
	}
	if !trusted(peer) {
		return toIP(peer)
	}
	var entries []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		entries = append(entries, strings.Split(v, ",")...)
	}
	client := peer
	for i := len(entries) - 1; i >= 0; i-- {
		e := strings.TrimSpace(entries[i])
		if e == "" {
			continue
		}
		a, err := netip.ParseAddr(e)
		if err != nil {
			return toIP(peer)
		}
		client = a
		if !trusted(a) {
			break
		}
	}
	return toIP(client)
}

// peerAddr parses RemoteAddr, "host:port" or a bare address.
func peerAddr(remote string) (netip.Addr, bool) {
	if remote == "" {
		return netip.Addr{}, false
	}
	if ap, err := netip.ParseAddrPort(remote); err == nil {
		return ap.Addr(), true
	}
	if a, err := netip.ParseAddr(remote); err == nil {
		return a, true
	}
	return netip.Addr{}, false
}

// peerFallback is what FromRequest answered before for a RemoteAddr that is
// not an address: nil for a host and port that are not one (a request
// bridged from NATS), 0.0.0.0 for anything else.
func peerFallback(remote string) net.IP {
	if remote == "" {
		return net.ParseIP("0.0.0.0")
	}
	if host, _, err := net.SplitHostPort(remote); err == nil {
		return net.ParseIP(host)
	}
	return net.ParseIP("0.0.0.0")
}

func toIP(a netip.Addr) net.IP {
	return net.ParseIP(a.WithZone("").String())
}

// FromRequestIPv4 extracts the IPv4 address from the request as a string.
// Returns the IPv4 string if the client IP is IPv4 or IPv4-mapped IPv6,
// otherwise returns an empty string.
func FromRequestIPv4(r *http.Request) string {
	ip := FromRequest(r)
	if ip == nil {
		return ""
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ""
}

// The key type is unexported to prevent collisions with context keys defined in
// other packages.
type key int

// clientIPkey is the context key for the client IP address.  Its value of zero is
// arbitrary.  If this package defined other context keys, they would have
// different integer values.
const clientIPKey key = 0

// NewContext returns a new Context carrying userIP.
func NewContext(ctx context.Context, clientIP net.IP) context.Context {
	return context.WithValue(ctx, clientIPKey, clientIP)
}

// FromContext extracts the user IP address from ctx, if present.
func FromContext(ctx context.Context) net.IP {
	// ctx.Value returns nil if ctx has no value for the key;
	// the net.IP type assertion returns ok=false for nil.
	clientIP, _ := ctx.Value(clientIPKey).(net.IP)
	return clientIP
}
