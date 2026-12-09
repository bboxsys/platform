package admin

import (
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/bboxsys/platform/clientip"
)

// TestClientAddressSources: the access log, the login lines and the
// activity record take one address, the peer's, unless the peer is a
// trusted proxy.
func TestClientAddressSources(t *testing.T) {
	r := httptest.NewRequest("POST", "/api/v1/login", nil)
	r.RemoteAddr = "127.0.0.1:40000"
	r.Header.Set("X-Forwarded-For", "203.0.113.7")

	t.Cleanup(func() { clientip.SetTrustedProxies(nil) })
	for _, c := range []struct {
		trusted []netip.Prefix
		want    string
	}{
		{nil, "127.0.0.1"},
		{[]netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}, "127.0.0.1"},
		{[]netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, "203.0.113.7"},
	} {
		clientip.SetTrustedProxies(c.trusted)
		access := clientip.FromRequest(r).String()
		login := getClientIP(r).String()
		ip, ipv4 := getClientIPs(r)
		if access != c.want || login != c.want || ip.String() != c.want || ipv4 != c.want {
			t.Errorf("trusted %v: access log %s, login %s, activity %s %s; want %s", c.trusted, access, login, ip, ipv4, c.want)
		}
	}
}
