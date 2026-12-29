package stepenv

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// WorkerDir is shared by invocations for the same macOS user, even when
// their temporary directories differ.
func WorkerDir() (string, error) {
	root, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, "eusocia", "workers")
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return dir, nil
	}
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm()&0077 != 0 || stat.Uid != uint32(os.Geteuid()) {
		return "", fmt.Errorf("expected a private worker directory at %s", dir)
	}
	return dir, nil
}

// WorkerPrefix names an exact origin. The filename never includes a
// command, a run token, or a user-provided path.
func WorkerPrefix(origin string) string {
	return fmt.Sprintf("%x-", sha256.Sum256([]byte(origin)))
}

// TrackWorker passes a locked file to a worker before it starts. A hard
// kill of the parent leaves the file locked until the last inheriting
// process exits. Normal completion unlinks it, so a finished step can
// leave a background service running. Call release after Wait or Start failure.
func TrackWorker(cmd *exec.Cmd) (release func(), err error) {
	var chain string
	for i := len(cmd.Env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(cmd.Env[i], "EUSOCIA_ORIGIN="); ok {
			chain = v
			break
		}
	}
	var files []*os.File
	cleanup := func() {
		for _, f := range files {
			_ = os.Remove(f.Name())
			_ = f.Close()
		}
	}
	defer func() {
		if err != nil {
			cleanup()
		}
	}()
	// An inner engine starts its own commands with fresh descriptors. Give
	// them a marker for each enclosing step as well as their own origin.
	for origin := range strings.SplitSeq(chain, ",") {
		token, key, ok := strings.Cut(origin, "/")
		if !ok || token == "" || key == "" {
			continue
		}
		dir, err := WorkerDir()
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
		f, err := os.CreateTemp(dir, WorkerPrefix(origin)+"*")
		if err != nil {
			return nil, err
		}
		files = append(files, f)
		// Only the inherited description has read-write access. Other readers
		// of this path (e.g. an indexer) must never be mistaken for step children.
		if err := f.Chmod(0400); err != nil {
			return nil, err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return nil, err
		}
		cmd.ExtraFiles = append(cmd.ExtraFiles, f)
	}
	return cleanup, nil
}
