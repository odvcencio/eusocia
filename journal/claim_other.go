//go:build !unix

package journal

import (
	"path/filepath"
	"sync"
)

// Without flock, a claim covers executors in this process only.
var (
	claimMu sync.Mutex
	claims  = map[string]bool{}
)

func tryClaim(path string) (func(), error) {
	claimMu.Lock()
	defer claimMu.Unlock()
	if claims[path] {
		return nil, ErrRunActive
	}
	claims[path] = true
	return func() {
		claimMu.Lock()
		defer claimMu.Unlock()
		delete(claims, path)
	}, nil
}

func runDirClaimed(dir string) bool {
	claimMu.Lock()
	defer claimMu.Unlock()
	return claims[filepath.Join(dir, ownerLockName)]
}
