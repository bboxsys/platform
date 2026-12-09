package clientip

import (
	"net/http"
	"net/netip"
	"testing"
)

func TestFromRequest(t *testing.T) {
	proxies := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("2001:db8:1::/48"),
		netip.MustParsePrefix("198.51.100.7/32"),
	}
	cases := []struct {
		name    string
		trusted []netip.Prefix
		remote  string
		xff     []string
		want    string
	}{
		{"no proxy trusted: the peer", nil, "192.0.2.10:443", []string{"203.0.113.9"}, "192.0.2.10"},
		{"a peer outside the proxies: the peer", proxies, "192.0.2.10:443", []string{"203.0.113.9"}, "192.0.2.10"},
		{"one trusted proxy", proxies, "10.1.2.3:443", []string{"203.0.113.9"}, "203.0.113.9"},
		{"the caller's own entry on the left is not believed", proxies, "10.1.2.3:443", []string{"203.0.113.1, 203.0.113.9"}, "203.0.113.9"},
		{"trusted entries are skipped from the right", proxies, "10.1.2.3:443", []string{"203.0.113.1, 203.0.113.9, 198.51.100.7, 10.9.9.9"}, "203.0.113.9"},
		{"header lines are one list in order", proxies, "10.1.2.3:443", []string{"203.0.113.1", "203.0.113.9, 10.9.9.9"}, "203.0.113.9"},
		{"every entry trusted: the left-most", proxies, "10.1.2.3:443", []string{"10.4.4.4, 10.5.5.5"}, "10.4.4.4"},
		{"a malformed entry ends at the peer", proxies, "10.1.2.3:443", []string{"203.0.113.9, not-an-address"}, "10.1.2.3"},
		{"an entry with a port is malformed", proxies, "10.1.2.3:443", []string{"203.0.113.9:80"}, "10.1.2.3"},
		{"a trusted peer without a header", proxies, "10.1.2.3:443", nil, "10.1.2.3"},
		{"empty entries are skipped", proxies, "10.1.2.3:443", []string{"203.0.113.9, ,"}, "203.0.113.9"},
		{"IPv6 proxy and client", proxies, "[2001:db8:1::5]:443", []string{"2001:db8:2::9"}, "2001:db8:2::9"},
		{"an IPv4-mapped peer is matched as IPv4", proxies, "[::ffff:10.1.2.3]:443", []string{"203.0.113.9"}, "203.0.113.9"},
		{"a bare peer address", proxies, "192.0.2.10", nil, "192.0.2.10"},
		{"no peer", proxies, "", []string{"203.0.113.9"}, "0.0.0.0"},
		{"a request bridged from NATS has no address", proxies, "nats:ACCOUNT", []string{"203.0.113.9"}, "<nil>"},
	}
	t.Cleanup(func() { SetTrustedProxies(nil) })
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			SetTrustedProxies(c.trusted)
			r, _ := http.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = c.remote
			for _, v := range c.xff {
				r.Header.Add("X-Forwarded-For", v)
			}
			if got := FromRequest(r).String(); got != c.want {
				t.Fatalf("FromRequest = %s, want %s", got, c.want)
			}
		})
	}
}

func TestSetTrustedProxiesMappedPrefix(t *testing.T) {
	t.Cleanup(func() { SetTrustedProxies(nil) })
	SetTrustedProxies([]netip.Prefix{netip.MustParsePrefix("::ffff:10.0.0.0/104")})
	r, _ := http.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "10.1.2.3:443"
	r.Header.Set("X-Forwarded-For", "203.0.113.9")
	if got := FromRequest(r).String(); got != "203.0.113.9" {
		t.Fatalf("FromRequest = %s", got)
	}
}
