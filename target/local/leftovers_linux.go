package local

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const leftoverPatience = 5 * time.Second

// stopLeftovers ends processes that outlived a crashed engine. It recognizes
// them by the origins in their environment, which every descendant inherits and
// which no other run shares.
func stopLeftovers(ctx context.Context, origins map[string]bool) error {
	deadline := time.Now().Add(leftoverPatience)
	for {
		pids := processesFrom(origins)
		if len(pids) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("local-shell: processes %v of an interrupted run are still running", pids)
		}
		for _, pid := range pids {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		// Look again: a process can start a child just before it is stopped.
		if err := sleepCtx(ctx, 10*time.Millisecond); err != nil {
			return err
		}
	}
}

func processesFrom(origins map[string]bool) []int {
	paths, _ := filepath.Glob("/proc/[0-9]*/environ")
	var pids []int
	for _, path := range paths {
		pid, err := strconv.Atoi(filepath.Base(filepath.Dir(path)))
		if err != nil || pid == os.Getpid() {
			continue
		}
		// Processes of other users, and ones that just ended, are unreadable.
		env, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for kv := range bytes.SplitSeq(env, []byte{0}) {
			chain, ok := bytes.CutPrefix(kv, []byte(originEnv+"="))
			if !ok {
				continue
			}
			if slices.ContainsFunc(strings.Split(string(chain), ","), func(o string) bool { return origins[o] }) {
				pids = append(pids, pid)
			}
			break
		}
	}
	return pids
}
