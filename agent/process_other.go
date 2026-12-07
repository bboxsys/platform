//go:build !unix

package agent

import "os"

// processAlive reports whether a process with pid runs, as far as the
// system tells without signals.
func processAlive(pid int) bool {
	_, err := os.FindProcess(pid)
	return err == nil
}
