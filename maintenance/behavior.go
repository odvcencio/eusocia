package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// A tagged Go test defines the desired behavior independently of either
// worker. Only a deliberately marked diagnostic goes into a worker brief.
type opportunity struct{ Kind, Test, Brief string }

func opportunities(dir string) (map[string]opportunity, error) {
	cmd := exec.Command("go", "test", "-tags=reeve", "-run=^TestReeve", "-count=1", "-timeout=45s", "-json", "./...")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	data, runErr := cmd.Output()
	if err := os.WriteFile(filepath.Join(dir, "probes.jsonl"), data, 0600); err != nil {
		return nil, err
	}
	return parseProbes(data, runErr)
}

func parseProbes(data []byte, runErr error) (map[string]opportunity, error) {
	gaps := map[string]opportunity{}
	brief := map[string]string{}
	failed := map[string]bool{}
	known := map[string]bool{}
	for _, line := range bytes.Split(data, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var e struct{ Action, Package, Test, Output string }
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, err
		}
		if e.Action == "fail" && e.Test == "" {
			failed[e.Package] = true
			continue
		}
		if !strings.HasPrefix(e.Test, "TestReeve") || strings.Contains(e.Test, "/") {
			continue
		}
		id := e.Package + "/" + e.Test
		if e.Action == "output" {
			if _, s, ok := strings.Cut(e.Output, ": reeve: "); ok && len(s) <= 900 {
				brief[id] = strings.TrimSpace(s)
			}
		}
		if e.Action != "fail" {
			continue
		}
		kind, fn, _ := strings.Cut(strings.TrimPrefix(e.Test, "TestReeve"), "_")
		kind = strings.ToLower(kind)
		if (kind != "runtime" && kind != "language" && kind != "performance") || !token.IsIdentifier(fn) || brief[id] == "" {
			return nil, fmt.Errorf("unclassified probe failure in %s", id)
		}
		folder := strings.TrimPrefix(e.Package, module+"/")
		gaps[folder+"#"+fn] = opportunity{kind, e.Test, brief[id]}
		known[e.Package] = true
	}
	for p := range failed {
		if !known[p] {
			return nil, fmt.Errorf("probe infrastructure failed in %s", p)
		}
	}
	if runErr != nil && len(gaps) == 0 {
		return nil, fmt.Errorf("behavior probes: %w", runErr)
	}
	return gaps, nil
}

// Background work may share a file with unrelated edits. Only consider a
// measured change when the entire target declaration still matches HEAD.
func matchesHead(g goal, src []byte) bool {
	old, err := exec.Command("git", "show", "HEAD:"+g.File).Output()
	if err != nil {
		return false
	}
	fs := token.NewFileSet()
	tree, err := parser.ParseFile(fs, g.File, old, 0)
	if err != nil {
		return false
	}
	for _, d := range tree.Decls {
		if f, ok := d.(*ast.FuncDecl); ok && f.Recv == nil && f.Name.Name == g.Name {
			return bytes.Equal(src[g.Start:g.End], old[fs.Position(f.Pos()).Offset:fs.Position(f.End()).Offset])
		}
	}
	return false
}

func (g goal) checkProbe(dir, manifest string) error {
	if g.Probe == "" {
		return nil
	}
	cmd := exec.Command("go", "test", "-tags=reeve", "-count=1", "-timeout=30s", "-run=^"+g.Probe+"$", "-v", "-overlay="+manifest, "./"+filepath.Dir(g.File))
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	data, err := cmd.CombinedOutput()
	if writeErr := os.WriteFile(filepath.Join(dir, "probe.log"), data, 0600); writeErr != nil {
		return writeErr
	}
	if err != nil || !bytes.Contains(data, []byte("--- PASS: "+g.Probe+" (")) {
		return errors.New("candidate failed the independent behavior probe")
	}
	return nil
}
