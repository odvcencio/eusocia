//go:build unix

package main

import (
	"errors"
	"os"
	"syscall"
)

func signalRunProcess(pid int) (bool, error) {
	if pid <= 0 || pid == os.Getpid() {
		return false, nil
	}
	err := syscall.Kill(pid, syscall.SIGTERM)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	return false, err
}
