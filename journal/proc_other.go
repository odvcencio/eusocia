//go:build !unix

package journal

import "os"

// ProcessAlive reports whether a local OS process with pid appears reachable.
func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	return err == nil && p != nil
}
