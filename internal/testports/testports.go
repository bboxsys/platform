// Package testports gives a test a port for a server it starts later. A
// test that opens a port, closes it and hands its number on may lose it:
// until the server binds it, the kernel may give it to any connection of the
// machine. A server that can say what it bound takes port 0 (nats-server:
// -1) and is asked; Reserve is for a port that has to be known before, or
// that a server leaves and takes again.
package testports

import (
	"fmt"
	"net"
	"os"
	"sync"
	"testing"
	"time"
)

// The ports are below the range a kernel gives to connections and to
// listeners that name no port (it begins at 32768 on Linux and at 49152 on
// macOS). Each test process has blocks of them to itself: it listens on the
// first port of a block for as long as it lives, which no other process can
// then do.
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
	returned  []int          // the ports of tests that ended, oldest first
	guards    []net.Listener // the first port of each block, held to the end
}

// Reserve is a port nobody listens on, on any interface, which no other
// process that asks here is given, nor any test of this one before t has
// ended.
func Reserve(t testing.TB) int {
	t.Helper()
	reserved.Lock()
	defer reserved.Unlock()
	for {
		port, ok := nextPort()
		if !ok {
			t.Fatal("no free port")
		}
		// macOS lets one listen on every interface beside a listener on
		// 127.0.0.1, so ask for one first.
		if conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second); err == nil {
			conn.Close()
			continue
		}
		if l, err := net.Listen("tcp", fmt.Sprintf(":%d", port)); err == nil {
			l.Close()
			// Runs after the cleanups of the servers t starts on it.
			t.Cleanup(func() {
				reserved.Lock()
				defer reserved.Unlock()
				reserved.returned = append(reserved.returned, port)
			})
			return port
		}
	}
}

// Reserved reports whether port is one Reserve gives this process.
func Reserved(port int) bool {
	reserved.Lock()
	defer reserved.Unlock()
	for _, guard := range reserved.guards {
		if first := guard.Addr().(*net.TCPAddr).Port; port > first && port < first+blockSize {
			return true
		}
	}
	return false
}

// nextPort is the next port of the block in use, then the one returned
// longest ago, then one of a new block; false when there is none. Called
// with reserved locked.
func nextPort() (port int, ok bool) {
	if reserved.next == reserved.end {
		if len(reserved.returned) > 0 {
			port, reserved.returned = reserved.returned[0], reserved.returned[1:]
			return port, true
		}
		if !reserveBlock() {
			return 0, false
		}
	}
	port = reserved.next
	reserved.next++
	return port, true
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
