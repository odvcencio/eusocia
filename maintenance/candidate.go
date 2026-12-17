package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type worker struct {
	ID, Model, Answer, Error, State string
	Skipped                         bool
	Attempts                        int
	Usage                           struct {
		Calls    int `json:"tool_calls"`
		Requests int `json:"model_requests"`
	}
}

// The model can return one computation over integers and slices. Keep
// packages, imports, additional declarations and commands out of its output.
func candidate(answer string) ([]byte, error) {
	s := strings.TrimSpace(answer)
	if strings.HasPrefix(s, "\x60\x60\x60") && strings.HasSuffix(s, "\x60\x60\x60") {
		_, s, _ = strings.Cut(s, "\n")
		s = strings.TrimSpace(strings.TrimSuffix(s, "\x60\x60\x60"))
	}
	if len(s) > 8192 || strings.Contains(s, "//go:") || strings.Contains(s, "//line") || strings.Contains(s, "/*line") {
		return nil, errors.New("return one small plain function")
	}
	src := []byte("package barrier\n\n" + s + "\n")
	fs := token.NewFileSet()
	tree, err := parser.ParseFile(fs, "assign.go", src, 0)
	if err != nil || len(tree.Decls) != 1 {
		return nil, errors.New("expected one Go declaration")
	}
	f, ok := tree.Decls[0].(*ast.FuncDecl)
	if !ok || f.Recv != nil || f.Name.Name != "assign" || f.Body == nil || f.Type.TypeParams != nil {
		return nil, errors.New("expected only func assign")
	}
	valid := true
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.GoStmt, *ast.ChanType, *ast.DeferStmt, *ast.FuncLit, *ast.SendStmt, *ast.SelectStmt, *ast.StarExpr:
			valid = false
		case *ast.CallExpr:
			id, ok := x.Fun.(*ast.Ident)
			if !ok {
				valid = false
				break
			}
			switch id.Name {
			case "len", "cap", "make", "append", "copy", "max", "min", "int":
			default:
				valid = false
			}
		}
		return valid
	})
	if !valid {
		return nil, errors.New("use only integer and slice operations, without external calls")
	}
	// Type-check independently of the checkout. Fields on local structs
	// are fine, but no imported package or sibling declaration is available.
	pkg, err := (&types.Config{}).Check("barrier", fs, []*ast.File{tree}, nil)
	if err != nil {
		return nil, fmt.Errorf("standalone type check: %w", err)
	}
	sig := pkg.Scope().Lookup("assign").Type().(*types.Signature)
	if sig.Params().Len() != 3 || sig.Results().Len() != 1 || sig.Variadic() ||
		sig.Params().At(0).Type().String() != "int" || sig.Params().At(1).Type().String() != "int" ||
		sig.Params().At(2).Type().String() != "[][2]int" || sig.Results().At(0).Type().String() != "[]int" {
		return nil, errors.New("unexpected assign signature")
	}
	return format.Source(src)
}

func evaluate(base, raw string) error {
	var result struct {
		Success bool
		Data    struct{ Workers []worker }
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		return fmt.Errorf("Buckley receipt: %w", err)
	}
	if !result.Success || len(result.Data.Workers) != 2 {
		return errors.New("incomplete worker batch")
	}
	seen := map[string]bool{}
	for _, w := range result.Data.Workers {
		if w.Model != model || (w.ID != "birch" && w.ID != "cedar") || seen[w.ID] ||
			w.Skipped || w.Error != "" || w.State != "completed" || w.Attempts != 1 ||
			w.Usage.Calls != 0 || w.Usage.Requests != 1 {
			return errors.New("unexpected worker identity, model or result")
		}
		seen[w.ID] = true
	}
	dir, err := os.MkdirTemp(base, "round-")
	if err != nil {
		return err
	}
	if err := save(filepath.Join(dir, "workers.json"), json.RawMessage(raw)); err != nil {
		return err
	}
	var g goal
	if err := readJSON(filepath.Join(base, "selection.json"), &g); err != nil {
		return err
	}
	source, err := g.original()
	if err != nil {
		return err
	}
	if g.Signal.Kind == "explore" {
		if strings.HasPrefix(g.Package, "workload/") {
			return evaluateScenarios(base, result.Data.Workers, g)
		}
		return evaluateExploration(base, dir, result.Data.Workers, g)
	}

	round := 1
	if _, err := os.Stat(filepath.Join(base, "feedback")); err == nil {
		round = 2
	} else if !os.IsNotExist(err) {
		return err
	}
	var best proposal
	var feedback []string
	for _, w := range result.Data.Workers {
		sub := filepath.Join(dir, w.ID)
		if err := os.MkdirAll(sub, 0700); err != nil {
			return err
		}

		src, err := g.render(w.Answer, source)
		if err != nil {
			feedback = append(feedback, w.ID+": "+err.Error())
			continue
		}
		score, reason, err := g.verify(sub, src, false)
		if err != nil {
			return err
		}
		if reason != "" {
			feedback = append(feedback, w.ID+": "+reason+"\n"+w.Answer)
			continue
		}
		if score > best.Gain || score == best.Gain && len(src) < best.Size {
			best = proposal{Worker: w.ID, Answer: w.Answer, Gain: score, Size: len(src)}
		}
	}

	if len(feedback) > 0 {
		b := []byte(strings.Join(feedback, "\n"))
		if err := os.WriteFile(filepath.Join(dir, "rejected.txt"), b, 0600); err != nil {
			return err
		}
	}

	passed := best.Gain > 0
	retryable := g.fingerprint() == ""
	action, err := policyAction(base, g, "verify", policyEvent{Round: round, Passed: passed, Retryable: retryable})
	if err != nil {
		return err
	}
	if passed {
		if action != "finish" {
			return fmt.Errorf("unexpected verify decision: %q", action)
		}
		if err := save(filepath.Join(base, "pending.json"), best); err != nil {
			return err
		}
		fmt.Print("ready")
		return nil
	}

	switch action {
	case "retry":
		if !retryable || round != 1 {
			return errors.New("policy authorized retry for a non-repair proposal")
		}
		b := []byte(strings.Join(feedback, "\n"))
		if err := os.WriteFile(filepath.Join(base, "feedback"), b[:min(len(b), 3700)], 0600); err != nil {
			return err
		}
		fmt.Print("retry")
		return nil
	case "stop":
		if !retryable {
			if err := save(filepath.Join(base, "declined.json"), g.Signal); err != nil {
				return err
			}
		}
		fmt.Print("ready")
		return nil
	default:
		return fmt.Errorf("unexpected verify decision: %q", action)
	}
}

type proposal struct {
	Proof          *bundle `json:",omitempty"`
	Worker, Answer string
	Gain, Size     int
}

func finish(dir string) error {
	var p proposal
	err := readJSON(filepath.Join(dir, "pending.json"), &p)
	if os.IsNotExist(err) {
		if _, e := os.Stat(filepath.Join(dir, "declined.json")); e == nil {
			fmt.Print("declined")
			return nil
		}
		if _, e := os.Stat(filepath.Join(dir, "decision.json")); !os.IsNotExist(e) {
			return errors.New("repair allowance exhausted without a passing candidate")
		}
		fmt.Print("idle")
		return nil
	}
	if err != nil {
		return err
	}
	var g goal
	if err = readJSON(filepath.Join(dir, "selection.json"), &g); err != nil {
		return err
	}
	var obs observation
	if err = readJSON(filepath.Join(dir, "scan.json"), &obs); err != nil {
		return err
	}
	if g.Signal.Kind == "explore" {
		if strings.HasPrefix(g.Package, "workload/") {
			return finishScenario(dir, p, obs, g)
		}
		return finishExploration(dir, p, obs, g)
	}
	b, err := g.original()
	if err != nil {
		return err
	}
	src, err := g.render(p.Answer, b)
	if err != nil {
		return err
	}
	gain, reason, err := g.verify(dir, src, true)
	if err != nil {
		return err
	}
	if reason != "" || gain != p.Gain {
		return fmt.Errorf("repository verification failed: %s, gain %d", reason, gain)
	}
	if err = finalChecks(dir); err != nil {
		return err
	}
	current, _, err := snapshot()
	if err != nil {
		return err
	}
	if current != obs.Workspace {
		return errors.New("checkout changed during verification")
	}
	if err = publish(g.Destination, []byte(g.SourceHash), src); err != nil {
		return err
	}
	receipt := map[string]any{"worker": p.Worker, "model": model, "kind": g.Signal.Kind, "target": g.Signal.Target, "file": g.Destination, "source_sha256": g.SourceHash, "result_sha256": digest(src)}
	if g.Signal.Kind == "go-coverage" {
		receipt["additional_statements"] = gain
	}
	if g.Signal.Kind == "allocation" {
		receipt["allocations_before"] = g.Baseline.Allocations
		receipt["allocations_after"] = g.Baseline.Allocations - gain
	}
	if g.innovative() {
		var plan idea
		if err = json.Unmarshal([]byte(unfence(p.Answer)), &plan); err != nil {
			return err
		}
		receipt["proposal"] = plan.Name
		receipt["why"] = plan.Why
		receipt["occurrences"] = g.Signal.Occurrences
	}
	if g.Probe != "" {
		receipt["passed_probe"] = g.Probe
	}
	if err = save(filepath.Join(dir, "accepted.json"), receipt); err != nil {
		return err
	}
	fmt.Print("accepted")
	return nil
}

func publish(path string, before, src []byte) error {
	stat, err := os.Lstat(path)
	fresh := strings.HasSuffix(path, "_test.go")
	mode := os.FileMode(0644)
	if fresh {
		if !os.IsNotExist(err) {
			return errors.New("test destination already exists")
		}
	} else {
		if err != nil || !stat.Mode().IsRegular() {
			return errors.New("expected regular source file")
		}
		mode = stat.Mode().Perm()
	}
	out, err := os.CreateTemp(filepath.Dir(path), ".maintenance-*")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	if err = out.Chmod(mode); err == nil {
		_, err = out.Write(src)
	}
	closed := out.Close()
	if err != nil {
		return err
	}
	if closed != nil {
		return closed
	}
	if fresh {
		return os.Link(out.Name(), path)
	}
	old, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal([]byte(digest(old)), before) {
		return errors.New("source changed during verification")
	}
	return os.Rename(out.Name(), path)
}

func finalChecks(dir string) error {
	for _, args := range [][]string{
		{"vet", "-overlay=" + filepath.Join(dir, "overlay.json"), "./..."},
		{"test", "-race", "-count=1", "-overlay=" + filepath.Join(dir, "overlay.json"), "./..."},
	} {
		cmd := exec.Command("go", args...)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=1")
		log, checkErr := cmd.CombinedOutput()
		if err := os.WriteFile(filepath.Join(dir, args[0]+".log"), log, 0600); err != nil {
			return err
		}
		if checkErr != nil {
			return fmt.Errorf("go %s: %w", args[0], checkErr)
		}
	}
	return nil
}
