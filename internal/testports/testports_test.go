package testports

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// TestNoConnectionIsGivenAReservedPort: the kernel gives no connection, and
// no listener that names no port, one of these.
func TestNoConnectionIsGivenAReservedPort(t *testing.T) {
	first := 32768 // where there is no such file; macOS begins higher
	if data, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range"); err == nil {
		if first, err = strconv.Atoi(strings.Fields(string(data))[0]); err != nil {
			t.Fatal(err)
		}
	}
	if lastPort > first {
		t.Fatalf("the kernel gives ports from %d on, the reserved ones end at %d", first, lastPort)
	}
	if port := Reserve(t); port < firstPort || port >= lastPort || !Reserved(port) {
		t.Fatalf("%d is not one of the reserved ports", port)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if port := l.Addr().(*net.TCPAddr).Port; Reserved(port) {
		t.Fatalf("the kernel gave the reserved port %d", port)
	}
}

// portsOfARun, in the environment, makes TestNoPortIsReservedTwice one of
// the processes it starts: it says so many ports and keeps its blocks until
// its input ends.
const portsOfARun = "TESTPORTS_RESERVED_PORTS"

// TestNoPortIsReservedTwice: test processes that run at once are never given
// the same port, and one somebody listens on is given to nobody.
func TestNoPortIsReservedTwice(t *testing.T) {
	if n, err := strconv.Atoi(os.Getenv(portsOfARun)); err == nil {
		for range n {
			fmt.Println("port", Reserve(t))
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
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		// Each keeps its blocks until every one has been given its ports.
		defer func() { _ = in.Close(); _ = cmd.Wait() }()
		n := 0
		for lines := bufio.NewScanner(out); lines.Scan() && lines.Text() != "all"; {
			port, err := strconv.Atoi(strings.TrimPrefix(lines.Text(), "port "))
			if err != nil {
				continue
			}
			n++
			if other, twice := given[port]; twice {
				t.Fatalf("the port %d is given to the processes %d and %d", port, other, run)
			}
			given[port] = run
		}
		if n != each {
			t.Fatalf("process %d was given %d ports, want %d", run, n, each)
		}
	}

	next := Reserve(t) + 1
	if next%blockSize == 0 {
		next = Reserve(t) + 1
	}
	taken, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", next))
	if err != nil {
		t.Skipf("somebody else listens on %d", next)
	}
	defer taken.Close()
	if Reserve(t) == next {
		t.Fatal("a port somebody listens on is given")
	}
}

// TestAPortComesBackWithItsTest: a port is given again only once the test it
// was given to has ended, and then it is, so that a test run hundreds of
// times keeps to the blocks it needs at once.
func TestAPortComesBackWithItsTest(t *testing.T) {
	mine := Reserve(t)
	for range 5 {
		t.Run("", func(t *testing.T) {
			seen := map[int]bool{mine: true}
			for range blockSize {
				port := Reserve(t)
				if seen[port] {
					t.Fatalf("the port %d is given twice", port)
				}
				seen[port] = true
			}
		})
	}
	reserved.Lock()
	defer reserved.Unlock()
	if n := len(reserved.guards); n > 4 {
		t.Fatalf("%d blocks for %d ports at once", n, blockSize+1)
	}
}
