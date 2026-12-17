package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStepAfterLoop(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "loop.eus")
	src := `pipeline "test" {
   loop "attempts"(max = 2) {
     shell "attempt" {
       command = "printf x >> result"
     }
   } until false
   shell "report" {
     after attempts
     command = "printf y >> result"
   }
   shell "publish" {
     after report
     command = "printf z >> result"
   }
 }`
	if err := os.WriteFile(path, []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	plan, msg, status := runCmd(t, "explain", path)
	a, b, c := strings.Index(plan, ".attempts.attempt"), strings.Index(plan, ".report"), strings.Index(plan, ".publish")
	if status != 0 || a < 0 || b <= a || c <= b {
		t.Errorf("explain ordering: %s %s", plan, msg)
	}
	out, msg, status := runCmd(t, "run", "--dir", dir, "--no-cache", path)
	if status != 0 {
		t.Fatalf("run ordering: %s %s", out, msg)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "result")); err != nil || string(b) != "xxyz" {
		t.Fatalf("order %q: %v", b, err)
	}
}
