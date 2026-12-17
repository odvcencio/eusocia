//go:build !linux && !darwin

package main

import (
	"os"
	"time"
)

func withLedger(dir string, apply func(*ledger) error) (err error) {
	lockPath := ledgerFile(dir) + ".lock"
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := lock.Close(); err == nil && closeErr != nil {
			err = closeErr
		}
		if removeErr := os.Remove(lockPath); err == nil && removeErr != nil {
			err = removeErr
		}
	}()

	l, err := loadLedger(dir, time.Now())
	if err != nil {
		return err
	}
	if err = apply(&l); err != nil {
		return err
	}
	return save(ledgerFile(dir), l)
}
