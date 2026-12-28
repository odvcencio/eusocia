package journal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ErrRunActive reports that another executor holds the run.
var ErrRunActive = errors.New("run is already executing")

const (
	ownerLockName = "owner.lock"
	// A status probe holds the lock for an instant, so a claim that finds it
	// taken retries for this long before it reports an active run.
	claimPatience = 250 * time.Millisecond
	claimRetry    = 10 * time.Millisecond
)

// StartRun creates a run and claims it for this process. The claim lasts until
// Release or until the process exits, however it exits, so a crash can never
// leave a run locked.
func (s *Store) StartRun(meta RunMeta) (*RunLog, error) {
	if s == nil {
		return nil, fmt.Errorf("journal: nil store")
	}
	if strings.TrimSpace(meta.RunID) == "" {
		meta.RunID = newRunID()
	}
	dir, err := s.runDir(meta.RunID)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("journal: create run dir %s: %w", meta.RunID, err)
	}
	release, err := claimRunDir(dir)
	if err != nil {
		return nil, fmt.Errorf("journal: start run %s: %w", meta.RunID, err)
	}
	rl, err := s.createRun(meta, release)
	if err != nil {
		release()
		return nil, err
	}
	return rl, nil
}

// ClaimRun opens an existing run for execution. It returns ErrRunActive while
// another executor, in this process or any other, still holds the run.
func (s *Store) ClaimRun(runID string) (*RunLog, RunState, error) {
	// Open first, so that a mistyped run ID does not create a directory.
	if _, _, err := s.OpenRun(runID); err != nil {
		return nil, RunState{}, err
	}
	dir, err := s.runDir(runID)
	if err != nil {
		return nil, RunState{}, err
	}
	release, err := claimRunDir(dir)
	if err != nil {
		return nil, RunState{}, fmt.Errorf("journal: claim run %s: %w", runID, err)
	}
	// Reopen under the claim: the previous owner may have just finished.
	rl, st, err := s.OpenRun(runID)
	if err != nil {
		release()
		return nil, RunState{}, err
	}
	if !st.OwnerLock && st.Status == StatusRunning && st.ActivePID != os.Getpid() && ProcessAlive(st.ActivePID) {
		release()
		return nil, RunState{}, fmt.Errorf("journal: claim run %s: %w as process %d", runID, ErrRunActive, st.ActivePID)
	}
	rl.release = release
	// A crash right after an append leaves an old snapshot behind.
	if err := rl.repairSnapshot(); err != nil {
		rl.Release()
		return nil, RunState{}, err
	}
	return rl, st, nil
}

func (l *RunLog) repairSnapshot() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.snapshotLocked(true)
}

// Release gives up the claim taken by StartRun or ClaimRun, after everything
// that was recorded has reached the disk.
func (l *RunLog) Release() {
	l.mu.Lock()
	release := l.release
	l.release = nil
	if l.file != nil {
		l.commit.close()
		_ = l.file.Close()
		l.file, l.commit = nil, nil
		_ = l.syncExternalLocked()
		if l.nextSeq != l.snapshotSeq {
			_ = l.snapshotLocked(true)
		}
	}
	l.mu.Unlock()
	if release != nil {
		release()
	}
}

// RunActive reports whether an executor is working on the run right now. Runs
// started before claims existed fall back to alive, a check on the recorded PID.
func (s *Store) RunActive(st RunState, alive func(int) bool) bool {
	if s == nil {
		return false
	}
	if st.OwnerLock {
		dir, err := s.runDir(st.RunID)
		return err == nil && runDirClaimed(dir)
	}
	if alive == nil {
		alive = ProcessAlive
	}
	return st.ActivePID > 0 && alive(st.ActivePID)
}

func claimRunDir(dir string) (func(), error) {
	path := filepath.Join(dir, ownerLockName)
	deadline := time.Now().Add(claimPatience)
	for {
		release, err := tryClaim(path)
		if !errors.Is(err, ErrRunActive) || time.Now().After(deadline) {
			return release, err
		}
		time.Sleep(claimRetry)
	}
}
