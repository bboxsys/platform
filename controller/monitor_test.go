package controller

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestMonitorOnLoopback starts a controller with a monitoring port and no
// host: the listener is on 127.0.0.1 alone, and a dial to an address of
// the machine that is not loopback is refused. A host set in the
// configuration is the one bound.
func TestMonitorOnLoopback(t *testing.T) {
	outside := nonLoopbackAddress(t)
	for _, tc := range []struct {
		name, host, bound string
		reachable         bool
	}{
		{name: "default", host: "", bound: "127.0.0.1", reachable: false},
		{name: "every interface", host: "0.0.0.0", bound: "0.0.0.0", reachable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := newTestOperator(t)
			cfg := op.config(t, newTestPKI(t), "")
			cfg.MonitorPort = reservedPort(t)
			cfg.MonitorHost = tc.host
			startTestController(t, &cfg)
			port := strconv.Itoa(cfg.MonitorPort)

			client := &http.Client{Timeout: 5 * time.Second}
			resp, err := client.Get("http://" + net.JoinHostPort("127.0.0.1", port) + "/varz")
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, http.StatusOK, resp.StatusCode)
			var varz struct {
				HTTPHost string `json:"http_host"`
				HTTPPort int    `json:"http_port"`
			}
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&varz))
			require.Equal(t, tc.bound, varz.HTTPHost)
			require.Equal(t, cfg.MonitorPort, varz.HTTPPort)

			if outside == "" {
				t.Log("the machine has no address but loopback: the dial from outside is not tried")
				return
			}
			conn, err := net.DialTimeout("tcp", net.JoinHostPort(outside, port), 2*time.Second)
			if tc.reachable {
				require.NoError(t, err, "the monitoring port on every interface is not reachable at an address of the machine")
				conn.Close()
				return
			}
			if err == nil {
				conn.Close()
			}
			require.Error(t, err, fmt.Sprintf("the monitoring port answered at %s", outside))
		})
	}
}

// nonLoopbackAddress is an address of an interface of the machine that is
// up and not loopback, IPv4 first; empty when there is none.
func nonLoopbackAddress(t *testing.T) string {
	t.Helper()
	ifaces, err := net.Interfaces()
	require.NoError(t, err)
	var v6 string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok || ipnet.IP.IsLoopback() || ipnet.IP.IsLinkLocalUnicast() {
				continue
			}
			if ipnet.IP.To4() != nil {
				return ipnet.IP.String()
			}
			if v6 == "" {
				v6 = ipnet.IP.String()
			}
		}
	}
	return v6
}
