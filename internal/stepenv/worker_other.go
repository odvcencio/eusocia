//go:build !darwin

package stepenv

import "os/exec"

// TrackWorker is a no-op where workers do not need a descriptor for recovery.
func TrackWorker(*exec.Cmd) (func(), error) {
	return func() {}, nil
}
