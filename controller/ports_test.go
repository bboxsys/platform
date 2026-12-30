package controller

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"
)

// No test here opens a port, closes it and gives its number to a server:
// until the server binds it, the kernel may give it to any connection of
// the machine. A client or WebSocket listener is configured with anyPort,
// so the kernel chooses as the server binds, and setBoundPorts asks the
// server what it was. A port that has to be known before (the admin
// server's, which is in its own URLs; a leaf listener's, which a node may
// dial first and which has no such setting; the monitoring listener's,
// which /varz answers as configured; a controller's that starts again where
// it was) comes from reservedPort.

// anyPort, as ControllerConfig's Port or WebsocketPort, lets the kernel
// choose the port when the server binds it.
const anyPort = natsd.RANDOM_PORT

// setBoundPorts writes the ports ctrl, which has started, took for anyPort
// into cfg.
func setBoundPorts(ctrl *Controller, cfg *ControllerConfig) {
	if cfg.Port == anyPort {
		cfg.Port = ctrl.natsdserver.Addr().(*net.TCPAddr).Port
	}
	if cfg.WebsocketPort == anyPort {
		cfg.WebsocketPort = ctrl.Options.Websocket.Port
	}
}

// The reserved ports are below the range a kernel gives to connections and
// to listeners that name no port (it begins at 32768 on Linux and at 49152
// on macOS). Each test process has blocks of them to itself: it listens on
// the first port of a block for as long as it lives, which no other process
// can then do.
const (
	firstPort = 20000
	lastPort  = 32000
	blockSize = 100
)

// reserved are the blocks of this process and how far they are handed out.
var reserved struct {
	sync.Mutex
	next, end int
	tried     int            // the blocks looked at
	guards    []net.Listener // the first port of each block, held to the end
}

// reservedPort is a port nobody listens on, on any interface, which neither
// this process nor another that asks here is given again.
func reservedPort(t *testing.T) int {
	t.Helper()
	reserved.Lock()
	defer reserved.Unlock()
	for {
		if reserved.next == reserved.end && !reserveBlock() {
			t.Fatal("no free port")
		}
		port := reserved.next
		reserved.next++
		// macOS lets one listen on every interface beside a listener on
		// 127.0.0.1, so ask for one first.
		if conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second); err == nil {
			conn.Close()
			continue
		}
		if l, err := net.Listen("tcp", fmt.Sprintf(":%d", port)); err == nil {
			l.Close()
			return port
		}
	}
}

// reserveBlock takes the next block no other process holds, beginning at a
// place of this process's own; false once every one was tried. Called with
// reserved locked.
func reserveBlock() bool {
	const blocks = (lastPort - firstPort) / blockSize
	for reserved.tried < blocks {
		first := firstPort + (os.Getpid()+reserved.tried)%blocks*blockSize
		reserved.tried++
		guard, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", first))
		if err != nil {
			continue
		}
		reserved.guards = append(reserved.guards, guard)
		reserved.next, reserved.end = first+1, first+blockSize
		return true
	}
	return false
}

// firstConnectionPort is where the range the kernel gives to connections
// begins.
func firstConnectionPort(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	if err != nil {
		return 32768 // not Linux; macOS begins higher
	}
	first, err := strconv.Atoi(strings.Fields(string(data))[0])
	require.NoError(t, err)
	return first
}

// TestNoConnectionTakesAPortOfATest: no port a test names before its server
// binds it is one the kernel gives to connections, and one the kernel
// chooses is read from the server that holds it.
func TestNoConnectionTakesAPortOfATest(t *testing.T) {
	kernels := firstConnectionPort(t)
	op, p := newTestOperator(t), newTestPKI(t)
	hub := (&leafWorld{hubOp: op, hubPKI: p}).hubConfig(t)
	hub.MonitorPort = reservedPort(t)
	for name, port := range map[string]int{
		"client":    hub.Port,
		"websocket": hub.WebsocketPort,
		"leaf":      hub.LeafPort,
		"monitor":   hub.MonitorPort,
		"reserved":  reservedPort(t),
	} {
		if port != anyPort {
			require.Less(t, port, kernels, "a connection can take the %s port before the server does", name)
		}
	}

	startTestController(t, &hub)
	for name, port := range map[string]int{
		"client":    hub.Port,
		"websocket": hub.WebsocketPort,
		"leaf":      hub.LeafPort,
		"monitor":   hub.MonitorPort,
	} {
		require.Positive(t, port, name)
		require.True(t, answers("127.0.0.1", port), "the %s listener does not answer", name)
	}
}

// portsOfARun, in the environment, makes TestNoPortIsReservedTwice one of
// the processes it starts: it says so many ports and keeps its blocks until
// its input ends.
const portsOfARun = "CONTROLLER_TEST_RESERVED_PORTS"

// TestNoPortIsReservedTwice: test processes that run at once are never given
// the same port, and one somebody listens on is given to nobody.
func TestNoPortIsReservedTwice(t *testing.T) {
	if n, err := strconv.Atoi(os.Getenv(portsOfARun)); err == nil {
		for range n {
			fmt.Println("port", reservedPort(t))
		}
		fmt.Println("all")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		return
	}
	const runs, each = 3, blockSize + 20
	given := map[int]int{}
	for run := range runs {
		cmd := exec.Command(os.Args[0], "-test.run=^TestNoPortIsReservedTwice$")
		cmd.Env = append(os.Environ(), fmt.Sprintf("%s=%d", portsOfARun, each))
		in, err := cmd.StdinPipe()
		require.NoError(t, err)
		out, err := cmd.StdoutPipe()
		require.NoError(t, err)
		require.NoError(t, cmd.Start())
		// Each keeps its blocks until every one has been given its ports.
		defer func() { _ = in.Close(); _ = cmd.Wait() }()
		n := 0
		for lines := bufio.NewScanner(out); lines.Scan() && lines.Text() != "all"; {
			port, err := strconv.Atoi(strings.TrimPrefix(lines.Text(), "port "))
			if err != nil {
				continue
			}
			n++
			other, twice := given[port]
			require.False(t, twice, "the port %d is given to the processes %d and %d", port, other, run)
			given[port] = run
		}
		require.Equal(t, each, n, "the ports of process %d", run)
	}

	next := reservedPort(t) + 1
	if next%blockSize == 0 {
		next = reservedPort(t) + 1
	}
	taken, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", next))
	if err != nil {
		t.Skipf("somebody else listens on %d", next)
	}
	defer taken.Close()
	require.NotEqual(t, next, reservedPort(t), "a port somebody listens on is given")
}
