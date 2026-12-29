package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/odvcencio/eusocia/internal/stepenv"
)

// The owner claim excludes a second engine. Only go ahead with a retry
// once the workers from the interrupted attempt have released their locks.
func stopLeftovers(ctx context.Context, origins map[string]bool) error {
	dir, err := stepenv.WorkerDir()
	if err != nil {
		return err
	}
	prefixes := make(map[string]bool, len(origins))
	for origin := range origins {
		prefixes[stepenv.WorkerPrefix(origin)] = true
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		markers, err := activeMarkers(dir, prefixes)
		if err != nil {
			return fmt.Errorf("local-shell: inspect interrupted workers: %w", err)
		}
		if len(markers) == 0 {
			return nil
		}
		// Limit each invocation's argument size. Re-scan after stopping
		// workers in case an inner engine started another step in the meantime.
		args := []string{"-nP", "-a", "-u", strconv.Itoa(os.Geteuid()), "-FpfaDi", "--"}
		for _, path := range markers {
			args = append(args, path)
		}
		cmd := exec.CommandContext(ctx, "/usr/sbin/lsof", args...)
		cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
		out, err := cmd.Output()
		if ctx.Err() != nil {
			break
		}
		// lsof exits 1 if a file lost its last holder during the lookup.
		if err != nil && (cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1) {
			return fmt.Errorf("local-shell: identify interrupted workers: %w", err)
		}
		for pid := range markerWriters(out, markers) {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				return fmt.Errorf("local-shell: stop interrupted worker %d: %w", pid, err)
			}
		}
		if err := sleepCtx(ctx, 10*time.Millisecond); err != nil {
			break
		}
	}
	return fmt.Errorf("local-shell: could not confirm that interrupted workers stopped: %w", ctx.Err())
}

type markerID struct{ device, inode uint64 }

func activeMarkers(dir string, prefixes map[string]bool) (map[markerID]string, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	active := make(map[markerID]string)
	for _, e := range entries {
		prefix, _, ok := strings.Cut(e.Name(), "-")
		if !ok || !prefixes[prefix+"-"] {
			continue
		}
		path := filepath.Join(dir, e.Name())
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		info, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.Mode().IsRegular() || info.Size() != 0 || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 || info.Mode().Perm() != 0400 {
			_ = f.Close()
			return nil, fmt.Errorf("unexpected worker marker %s", path)
		}
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		_ = f.Close()
		switch {
		case errors.Is(err, syscall.EWOULDBLOCK):
			active[markerID{uint64(uint32(stat.Dev)), stat.Ino}] = path
			if len(active) == 128 {
				return active, nil
			}
		case err != nil:
			return nil, err
		default:
			// The worker finished after its engine died.
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return nil, err
			}
		}
	}
	return active, nil
}

// lsof groups descriptors by process. Only the inherited description was
// opened for update. Match the locked file itself in case its path changed
// between the lock check and the lookup.
func markerWriters(out []byte, markers map[markerID]string) map[int]bool {
	writers := make(map[int]bool)
	var pid int
	var id markerID
	var writable bool
	finish := func() {
		if writable && id.device != 0 && id.inode != 0 && markers[id] != "" && pid > 1 && pid != os.Getpid() {
			writers[pid] = true
		}
		id, writable = markerID{}, false
	}
	for line := range bytes.SplitSeq(out, []byte{'\n'}) {
		if len(line) < 2 {
			continue
		}
		switch line[0] {
		case 'p':
			finish()
			pid = 0
			if n, err := strconv.ParseInt(string(line[1:]), 10, 32); err == nil {
				pid = int(n)
			}
		case 'f':
			finish()
		case 'a':
			writable = string(line[1:]) == "u"
		case 'D':
			id.device, _ = strconv.ParseUint(string(line[1:]), 0, 64)
		case 'i':
			id.inode, _ = strconv.ParseUint(string(line[1:]), 10, 64)
		}
	}
	finish()
	return writers
}
