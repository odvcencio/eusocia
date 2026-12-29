package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/odvcencio/eusocia/internal/stepenv"
	"github.com/odvcencio/eusocia/journal"
)

func TestDarwinRecoveryChecksEachOpenFile(t *testing.T) {
	markers := map[markerID]string{{0x12, 123}: "locked"}
	// A writer to a replacement at the same path, another volume, and
	// separate read-only and writable descriptors in the same process.
	out := fmt.Sprintf("p21\nf3\nau\nD0x12\ni999\n"+
		"p22\nf3\nau\nD0x13\ni123\n"+
		"p23\nf3\nar\nD0x12\ni123\nf4\nau\n"+
		"p%d\nf3\nau\nD0x12\ni123\n"+
		"p%d\nf4\nau\nD0x12\ni123\n", os.Getpid(), os.Getpid()+1)
	writers := markerWriters([]byte(out), markers)
	if len(writers) != 1 || !writers[os.Getpid()+1] {
		t.Fatalf("unexpected writers: %v", writers)
	}
}

func TestDarwinRecoveryOnlyStopsInterruptedWriters(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	exited := make(map[*exec.Cmd]chan struct{})
	start := func(cmd *exec.Cmd) {
		t.Helper()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		exited[cmd] = done
		go func() { _ = cmd.Wait(); close(done) }()
		t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	}
	worker := func(chain string) *exec.Cmd {
		t.Helper()
		cmd := exec.Command("/bin/sleep", "45")
		cmd.Env = []string{originEnv + "=" + chain}
		release, err := stepenv.TrackWorker(cmd)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
		start(cmd)
		// Simulate the engine's exit without unlinking its recovery markers.
		for _, f := range cmd.ExtraFiles {
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
		return cmd
	}
	interrupted := worker("myrun/step")
	nested := worker("myrun/step,inner/other")
	adapter := worker("myrun/adapter")
	other := worker("other/step")
	similar := worker("myrun/step-extra")
	finished := worker("myrun/finished")
	reader := exec.Command("/bin/sleep", "45")
	f, err := os.Open(interrupted.ExtraFiles[0].Name())
	if err != nil {
		t.Fatal(err)
	}
	reader.ExtraFiles = []*os.File{f}
	start(reader)
	_ = f.Close()

	state := journal.RunState{Token: "myrun", Started: map[string]journal.StartedNode{"action": {IdempotencyKey: "r:step"}}}
	if err := StopLeftovers(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []*exec.Cmd{interrupted, nested, adapter} {
		select {
		case <-exited[cmd]:
			if cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Errorf("worker ended %v", cmd.ProcessState)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("worker survived recovery")
		}
	}
	for _, cmd := range []*exec.Cmd{other, similar, finished, reader} {
		select {
		case <-exited[cmd]:
			t.Errorf("bystander stopped: %v", cmd.ProcessState)
		default:
		}
	}
	if err := StopLeftovers(t.Context(), state); err != nil {
		t.Fatal(err)
	}
}

func TestDarwinRecoveryRefusesUnexpectedMarker(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir, err := stepenv.WorkerDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "unrelated")
	if err := os.WriteFile(target, []byte("live"), 0400); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, stepenv.WorkerPrefix("r/adapter")+"12345")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if err := StopLeftovers(t.Context(), journal.RunState{Token: "r"}); err == nil {
		t.Fatal("accepted symlink")
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "live" {
		t.Fatal("changed symlink target")
	}
}

func TestDarwinRecoveryWaitsForUnidentifiedHolder(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir, err := stepenv.WorkerDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, stepenv.WorkerPrefix("r/adapter")+"12345")
	if err := os.WriteFile(path, nil, 0400); err != nil {
		t.Fatal(err)
	}
	// The marker is locked, but there is no inherited writer to signal.
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := syscall.Flock(int(reader.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	state := journal.RunState{Token: "r"}
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	if err := StopLeftovers(ctx, state); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("recovery with a locked marker: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(reader.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if err := StopLeftovers(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("unlocked marker remains: %v", err)
	}
}

func TestDarwinRecoveryRefusesRedirectedDirectory(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir, err := stepenv.WorkerDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), dir); err != nil {
		t.Fatal(err)
	}
	if err := StopLeftovers(t.Context(), journal.RunState{Token: "r"}); err == nil {
		t.Fatal("accepted redirected directory")
	}
}
