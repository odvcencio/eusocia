//go:build linux || darwin

package main

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWithLedgerSerializesConcurrentCalls(t *testing.T) {
	dir := t.TempDir()
	if err := save(ledgerFile(dir), &ledger{}); err != nil {
		t.Fatalf("initialize ledger: %v", err)
	}

	const workers = 16
	var active int32
	var overlapped int32
	var wg sync.WaitGroup
	errs := make(chan error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- withLedger(dir, func(*ledger) error {
				if atomic.AddInt32(&active, 1) != 1 {
					atomic.StoreInt32(&overlapped, 1)
				}
				time.Sleep(2 * time.Millisecond)
				atomic.AddInt32(&active, -1)
				return nil
			})
		}()
	}

	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("withLedger: %v", err)
		}
	}
	if atomic.LoadInt32(&overlapped) != 0 {
		t.Fatal("concurrent calls entered the ledger callback simultaneously")
	}
}
