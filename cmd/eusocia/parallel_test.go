package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The steps fail if they ever overlap, so the runs succeed only when the limit
// reaches the engine.
const neverTogether = `pipeline "p" {
  pause "hold" { signal = "go" }
  for_each part in ["a", "b", "c"] {
    exec "work" { after hold argv = ["sh", "-c", "mkdir busy && sleep 0.05 && rmdir busy"] }
  }
}`

func TestMaxParallelReachesTheEngine(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "w.eus")
	if err := os.WriteFile(file, []byte(strings.Replace(neverTogether, `pause "hold" { signal = "go" }`, `exec "hold" { argv = ["true"] }`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, msg, code := runCmd(t, "run", "--dir", dir, "--max-parallel", "1", file); code != 0 {
		t.Errorf("run --max-parallel 1: exit %d\n%s%s", code, out, msg)
	}
	if out, msg, code := runCmd(t, "backfill", "--dir", dir, "--partition", "x", "--values", "1", "--max-parallel", "1", file); code != 0 {
		t.Errorf("backfill --max-parallel 1: exit %d\n%s%s", code, out, msg)
	}

	if err := os.WriteFile(file, []byte(neverTogether), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, command := range [][]string{{"resume"}, {"recover", "--resume"}} {
		runs := filepath.Join(dir, "runs-"+command[0])
		out, msg, _ := runCmd(t, "run", "--dir", dir, "--runs-dir", runs, file)
		entries, err := os.ReadDir(runs)
		if err != nil || len(entries) != 1 {
			t.Fatalf("no waiting run: %v\n%s%s", err, out, msg)
		}
		id := entries[0].Name()
		if out, msg, code := runCmd(t, "signal", "--dir", dir, "--runs-dir", runs, id, "go"); code != 0 {
			t.Fatalf("signal: %s%s", out, msg)
		}
		args := append(command, "--dir", dir, "--runs-dir", runs, "--max-parallel", "1")
		if command[0] == "resume" {
			args = append(args, id)
		}
		if out, msg, code := runCmd(t, args...); code != 0 {
			t.Errorf("%s --max-parallel 1: exit %d\n%s%s", command[0], code, out, msg)
		}
	}
}

func TestMaxParallelIsCheckedByEveryCommandThatRunsSteps(t *testing.T) {
	for _, command := range []string{"run", "resume", "backfill", "recover", "serve", "ui"} {
		for _, value := range []string{"0", "-1", "many"} {
			args := []string{command, "--max-parallel", value}
			switch command {
			case "run", "resume":
				args = append(args, "x.eus")
			case "backfill":
				args = append(args, "--partition", "x", "--values", "1", "x.eus")
			}
			_, msg, code := runCmd(t, args...)
			if code == 0 || !strings.Contains(msg, "invalid --max-parallel") {
				t.Errorf("%s --max-parallel %s: exit %d, %s", command, value, code, msg)
			}
		}
	}
}
