//go:build linux || darwin

package main

import (
	"os"
	"syscall"
	"time"
)

func withLedger(dir string, apply func(*ledger) error) (err error) {
	lock, err := os.OpenFile(ledgerFile(dir)+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()

	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() {
		if unlockErr := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err == nil {
			err = unlockErr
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
