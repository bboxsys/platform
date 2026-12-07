//go:build unix

package agent

import (
	"errors"
	"os"
	"syscall"
)

// processAlive reports whether a process with pid runs: signal 0 checks
// without sending anything. EPERM is a process of another user, alive.
func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}
