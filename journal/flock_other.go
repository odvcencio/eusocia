//go:build !unix

package journal

import (
	"path/filepath"
	"sync"
)

var (
	journalLockMu    sync.Mutex
	journalLockTable = make(map[string]*sync.Mutex)
)

func lockJournalFile(journalPath string) (func(), error) {
	key := filepath.Clean(journalPath)
	journalLockMu.Lock()
	mu, ok := journalLockTable[key]
	if !ok {
		mu = &sync.Mutex{}
		journalLockTable[key] = mu
	}
	journalLockMu.Unlock()
	mu.Lock()
	return mu.Unlock, nil
}
