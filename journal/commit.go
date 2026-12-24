package journal

import (
	"fmt"
	"os"
	"sync"
	"time"
)

// The engine writes several events for every step, and a disk sync takes
// milliseconds. So a claimed run syncs only what it must, when it must:
//
//   - A step may run once its start is on disk. Steps that start at about the
//     same time share one sync.
//   - Everything else is synced along with the next start, or by a timer. If a
//     power failure comes first, the step looks cut off, just as if the failure
//     had come a moment earlier. A crash of the engine alone loses nothing.
//   - state.json is rewritten now and then, and whenever the run itself changes
//     status.
const (
	syncDelay     = 50 * time.Millisecond
	snapshotEvery = 200 * time.Millisecond
	// Rewriting the snapshot of a long run takes time in which nothing can be
	// appended. This keeps it below a twentieth of the total.
	snapshotShare = 20
)

// committer brings the appended lines of a claimed run to the disk.
type committer struct {
	fsync func() error

	mu      sync.Mutex
	changed sync.Cond
	written uint64 // the latest event in the file
	synced  uint64 // the latest event on disk
	busy    bool
	timer   *time.Timer
	err     error
}

func newCommitter(fsync func() error) *committer {
	c := &committer{fsync: fsync}
	c.changed.L = &c.mu
	return c
}

// failure returns the error of the first failed sync. The kernel may drop the
// data after one and report success the next time, so there is no way back.
func (c *committer) failure() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// wrote notes that event seq is in the file, and has it synced soon.
func (c *committer) wrote(seq uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.written = max(c.written, seq)
	if c.timer == nil {
		c.timer = time.AfterFunc(syncDelay, func() {
			c.mu.Lock()
			c.timer = nil
			seq := c.written
			c.mu.Unlock()
			_ = c.wait(seq)
		})
	}
}

// wait returns once event seq is on disk. One caller syncs for all those that
// are waiting by then.
func (c *committer) wait(seq uint64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.synced < seq && c.err == nil {
		if c.busy {
			c.changed.Wait()
			continue
		}
		c.busy = true
		covered := c.written
		c.mu.Unlock()
		err := c.fsync()
		c.mu.Lock()
		c.busy = false
		if err != nil {
			c.err = fmt.Errorf("journal: sync: %w", err)
		} else {
			c.synced = covered
		}
		c.changed.Broadcast()
	}
	if c.synced >= seq {
		return nil
	}
	return c.err
}

// close syncs what is left. Nothing may be written after it.
func (c *committer) close() {
	c.mu.Lock()
	if c.timer != nil && c.timer.Stop() {
		c.timer = nil
	}
	seq := c.written
	c.mu.Unlock()
	_ = c.wait(seq)
}

// openForOwner opens the journal once for all appends of the claim's owner.
func (l *RunLog) openForOwner() error {
	f, err := os.OpenFile(l.journalPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("journal: open %s: %w", l.journalPath, err)
	}
	l.file, l.commit = f, newCommitter(f.Sync)
	return nil
}

// snapshotSoon has state.json rewritten, but not more often than it is worth.
func (l *RunLog) snapshotSoon() {
	if l.snapshotDue {
		return
	}
	l.snapshotDue = true
	pause := max(snapshotEvery, snapshotShare*l.snapshotCost) - time.Since(l.snapshotAt)
	time.AfterFunc(max(pause, 0), func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.snapshotDue = false
		if l.file != nil {
			// The journal has it all, so a failure here can wait for the next try.
			_ = l.snapshotLocked(false)
		}
	})
}

// snapshotLocked brings state.json up to date with the journal, including what
// other processes appended. The journal lock keeps two writers from replacing
// a newer snapshot with an older one.
func (l *RunLog) snapshotLocked(durable bool) error {
	unlock, err := lockJournalFile(l.journalPath)
	if err != nil {
		return err
	}
	defer unlock()
	if err := l.syncExternalLocked(); err != nil {
		return err
	}
	return l.writeStateLocked(durable)
}
