package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/odvcencio/eusocia/execution"
)

func TestCLIBackfillDryRunAndSkipCompleted(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "part.eus")
	src := `
param day: string = "2026-12-01"

pipeline "daily" {
  exec "mark" {
    argv = ["sh", "-c", "printf '%s\n' \"$1\" >> ran.log", "sh", day]
  }
}
`
	if err := os.WriteFile(script, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Pure dry-run must plan 3 partitions and never execute the command.
	var out, errB bytes.Buffer
	code := run([]string{
		"backfill", "--dir", dir, "--partition", "day", "--range", "2026-12-01..2026-12-03",
		"--dry-run", "--format", "json", script,
	}, &out, &errB)
	if code != 0 {
		t.Fatalf("dry-run backfill code=%d stderr=%s", code, errB.String())
	}
	var dryRep execution.BackfillReport
	if err := json.Unmarshal(out.Bytes(), &dryRep); err != nil {
		t.Fatalf("decode dry-run report: %v\n%s", err, out.String())
	}
	if dryRep.Total != 3 || dryRep.Planned != 3 || dryRep.Succeeded != 0 {
		t.Fatalf("unexpected dry-run report: %+v", dryRep)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran.log")); !os.IsNotExist(err) {
		t.Fatalf("dry-run executed side effects on disk!")
	}

	// 2. First real backfill runs days 01..02.
	out.Reset()
	errB.Reset()
	code = run([]string{
		"backfill", "--dir", dir, "--partition", "day", "--range", "2026-12-01..2026-12-02",
		"--concurrency", "1", "--format", "json", script,
	}, &out, &errB)
	if code != 0 {
		t.Fatalf("first backfill code=%d stderr=%s", code, errB.String())
	}
	var firstRep execution.BackfillReport
	if err := json.Unmarshal(out.Bytes(), &firstRep); err != nil {
		t.Fatal(err)
	}
	if firstRep.Succeeded != 2 || firstRep.Failed != 0 {
		t.Fatalf("unexpected first backfill report: %+v", firstRep)
	}

	// 3. Expanding range 01..03 with --skip-completed skips 01 & 02 and runs only 03.
	out.Reset()
	errB.Reset()
	code = run([]string{
		"backfill", "--dir", dir, "--partition", "day", "--range", "2026-12-01..2026-12-03",
		"--skip-completed", "--format", "json", script,
	}, &out, &errB)
	if code != 0 {
		t.Fatalf("second backfill code=%d stderr=%s", code, errB.String())
	}
	var secondRep execution.BackfillReport
	if err := json.Unmarshal(out.Bytes(), &secondRep); err != nil {
		t.Fatal(err)
	}
	if secondRep.Skipped != 2 || secondRep.Succeeded != 1 {
		t.Fatalf("expected 2 skipped and 1 succeeded, got %+v", secondRep)
	}
	logRaw, err := os.ReadFile(filepath.Join(dir, "ran.log"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(logRaw))
	if len(lines) != 3 {
		t.Fatalf("expected exactly 3 executions total across both runs, got %v", lines)
	}
}

func TestCLIExplainSubgraphSlice(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "dag.eus")
	src := `
pipeline "dag" {
  exec "ingest" { argv = ["echo", "ingest"] }
  exec "branch_a" {
    after ingest
    argv = ["echo", "a"]
  }
  exec "branch_b" {
    after ingest
    argv = ["echo", "b"]
  }
  exec "publish" {
    after [branch_a, branch_b]
    argv = ["echo", "pub"]
  }
}
`
	if err := os.WriteFile(script, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errB bytes.Buffer
	if code := run([]string{"explain", "--target-node", "branch_a", script}, &out, &errB); code != 0 {
		t.Fatalf("explain slice code=%d stderr=%s", code, errB.String())
	}
	txt := out.String()
	if !strings.Contains(txt, "ingest") || !strings.Contains(txt, "branch_a") {
		t.Fatalf("expected ingest and branch_a in sliced explain:\n%s", txt)
	}
	if strings.Contains(txt, "branch_b") || strings.Contains(txt, "publish") {
		t.Fatalf("expected branch_b and publish pruned from sliced explain:\n%s", txt)
	}
}
