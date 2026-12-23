package server

import (
	"net"
	"path/filepath"
	"testing"
	"time"
)

// TestTheListenerAddress: HTTPHost names the address the server binds, and
// without it nothing changes: every interface.
func TestTheListenerAddress(t *testing.T) {
	for host, want := range map[string]string{
		"":            ":8443",
		" ":           ":8443",
		"127.0.0.1":   "127.0.0.1:8443",
		"::1":         "[::1]:8443",
		"[::1]":       "[::1]:8443",
		"localhost":   "localhost:8443",
		"192.0.2.10 ": "192.0.2.10:8443",
	} {
		if got := (&ServerOptions{HTTPHost: host, HTTPPort: 8443}).GetConnectionString(); got != want {
			t.Errorf("host %q: %q, want %q", host, got, want)
		}
	}
}

// TestAServerOnLoopbackIsNotReachedFromOutside serves with HTTPHost
// 127.0.0.1: it answers there and refuses a connection to another address
// of the machine, which the same server without a host takes.
func TestAServerOnLoopbackIsNotReachedFromOutside(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	certPEM, keyPEM := namedPair(t, "host")
	writePairFiles(t, certFile, keyFile, certPEM, keyPEM)
	reached := func(address string) bool {
		conn, err := net.DialTimeout("tcp", address, time.Second)
		if err != nil {
			return false
		}
		conn.Close()
		return true
	}
	// An address of the machine a listener on every interface answers at,
	// which a tunnel's own is not.
	control, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	_, controlPort, _ := net.SplitHostPort(control.Addr().String())
	outside := ""
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.IP.To4() != nil && !n.IP.IsLinkLocalUnicast() && reached(net.JoinHostPort(n.IP.String(), controlPort)) {
			outside = n.IP.String()
			break
		}
	}
	for _, host := range []string{"127.0.0.1", ""} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		_, port, _ := net.SplitHostPort(l.Addr().String())
		l.Close()
		options := fileOptions(certFile, keyFile)
		options.HTTPHost = host
		options.HTTPPort, _ = net.LookupPort("tcp", port)
		s, err := NewServer(options)
		if err != nil {
			t.Fatal(err)
		}
		if want := net.JoinHostPort(host, port); s.Srv.Addr != want {
			t.Fatalf("host %q: the server's address is %q, want %q", host, s.Srv.Addr, want)
		}
		served := make(chan struct{})
		go func() { defer close(served); s.Serve() }()
		t.Cleanup(func() { s.Srv.Close(); <-served })
		eventually(t, "the server to listen", func() bool { return reached(net.JoinHostPort("127.0.0.1", port)) })
		if outside != "" && reached(net.JoinHostPort(outside, port)) != (host == "") {
			t.Errorf("host %q: reached from another address of the machine: %v", host, host != "")
		}
	}
}
