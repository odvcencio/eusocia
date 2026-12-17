//go:build unix

package journal

import (
	"errors"
	"syscall"
)

// ProcessAlive reports whether a local OS process with pid is currently alive.
func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil || errors.Is(err, syscall.EPERM) {
		return true
	}
	return false
}
