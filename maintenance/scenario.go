package main

import (
	"bytes"

	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"path/filepath"

	"strings"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
)

type scenario struct {
	Why    string `json:"why"`
	Recipe string `json:"recipe"`
}

func verifyScenario(g goal, answer string) (scenario, string, error) {
	var s scenario
	dec := json.NewDecoder(strings.NewReader(unfence(answer)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return scenario{}, "", fmt.Errorf("invalid scenario JSON: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return scenario{}, "", errors.New("scenario JSON contains trailing data")
	}

	s.Why = strings.TrimSpace(s.Why)
	if len(s.Why) < 20 || len(s.Why) > 350 {
		return scenario{}, "", errors.New("scenario reason must contain 20 to 350 bytes")
	}
	src := strings.TrimSpace(unfence(s.Recipe))
	if len(src) > 3200 || src == "" {
		return scenario{}, "", errors.New("scenario recipe must be source code of at most 3200 bytes")
	}
	if g.Design == nil || !coversPair(src, g.Design.Marker, g.Design.Operator) {
		return scenario{}, "", errors.New("scenario recipe does not cover the required pair")
	}

	hash, err := semantic(src)
	if err != nil {
		return scenario{}, "", fmt.Errorf("scenario semantic check: %w", err)
	}
	formatted, err := compile.Format([]byte(src))
	if err != nil {
		return scenario{}, "", fmt.Errorf("format scenario: %w", err)
	}
	formattedHash, err := semantic(string(formatted))
	if err != nil || formattedHash != hash {
		return scenario{}, "", errors.New("formatting changed scenario semantics")
	}
	again, err := compile.Format(formatted)
	if err != nil || !bytes.Equal(again, formatted) {
		return scenario{}, "", errors.New("scenario formatting is not idempotent")
	}
	if !coversPair(string(formatted), g.Design.Marker, g.Design.Operator) {
		return scenario{}, "", errors.New("formatted scenario does not cover the required pair")
	}

	ir, ds, err := compile.Source("proof.eus", formatted, compile.Options{TargetName: "local-shell"})
	if eusocia.HasErrors(ds) {
		return scenario{}, "", fmt.Errorf("local-shell: %v", ds)
	}
	if err != nil {
		return scenario{}, "", fmt.Errorf("compile scenario: %w", err)
	}
	if err := validateScenarioIR(ir); err != nil {
		return scenario{}, "", err
	}
	s.Recipe = string(formatted)
	return s, hash, nil
}

func validateScenarioIR(ir *eusocia.IR) error {
	if ir == nil {
		return fmt.Errorf("scenario IR is nil")
	}

	execCount := 0
	var walk func(eusocia.Region) error
	walk = func(region eusocia.Region) error {
		execs := make(map[string]bool)
		approves := make(map[string]bool)

		for _, node := range region.Nodes {
			if node.Kind.Dialect != "core" {
				return fmt.Errorf("node %q uses non-core dialect %q", node.ID, node.Kind.Dialect)
			}

			switch node.Kind.Name {
			case "exec":
				execCount++
				execs[node.ID] = true

				var argv *eusocia.Expr
				for _, config := range node.Config {
					if config.Name == "command" || config.Name == "shell" {
						return fmt.Errorf("exec node %q cannot configure %q", node.ID, config.Name)
					}
					if config.Name == "argv" {
						value := config.Value
						argv = &value
					}
				}
				if argv == nil {
					return fmt.Errorf("exec node %q is missing argv config", node.ID)
				}

				validFirstArg := false
				if argv.Kind == "list" && len(argv.List) > 0 {
					first := argv.List[0]
					validFirstArg = first.Kind == "literal" &&
						first.Literal != nil &&
						first.Literal.Kind == "string" &&
						(first.Literal.String == "echo" || first.Literal.String == "printf")
				} else if argv.Kind == "literal" &&
					argv.Literal != nil &&
					argv.Literal.Kind == "list" &&
					len(argv.Literal.List) > 0 {
					first := argv.Literal.List[0]
					validFirstArg = first.Kind == "string" &&
						(first.String == "echo" || first.String == "printf")
				}
				if !validFirstArg {
					return fmt.Errorf("exec node %q argv must begin with literal echo or printf", node.ID)
				}
			case "approve":
				approves[node.ID] = true
			default:
				return fmt.Errorf("node %q has disallowed kind %q", node.ID, node.Kind.Name)
			}
		}

		for approveID := range approves {
			hasSuccessEdgeToExec := false
			for _, edge := range region.Edges {
				if edge.From.Node == approveID &&
					edge.Kind == eusocia.EdgeRequiresSuccess &&
					execs[edge.To.Node] {
					hasSuccessEdgeToExec = true
					break
				}
			}
			if !hasSuccessEdgeToExec {
				return fmt.Errorf("approve node %q must have a requires_success edge to an exec node in the same region", approveID)
			}
		}

		for _, child := range region.Children {
			if err := walk(child); err != nil {
				return err
			}
		}
		return nil
	}

	if err := walk(ir.Root); err != nil {
		return err
	}
	if execCount == 0 {
		return fmt.Errorf("scenario IR must contain at least one exec node")
	}
	return nil
}

func evaluateScenarios(dir string, workers []worker, g goal) error {
	var best proposal
	for _, w := range workers {
		sub := filepath.Join(dir, w.ID)
		if err := os.Mkdir(sub, 0700); err != nil {
			return err
		}
		s, hash, err := verifyScenario(g, w.Answer)
		if err != nil {
			if e := save(filepath.Join(sub, "declined.json"), map[string]string{"reason": err.Error()}); e != nil {
				return e
			}
			continue
		}
		if err = save(filepath.Join(sub, "verified.json"), map[string]string{"hash": hash, "model": w.Model}); err != nil {
			return err
		}
		size := len(s.Recipe)
		if best.Worker == "" || size < best.Size {
			best = proposal{Worker: w.ID, Answer: w.Answer, Size: size}
		}
	}
	action, policyErr := policyAction(dir, g, "verify", policyEvent{Round: 1, Passed: best.Worker != ""})
	if policyErr != nil {
		return policyErr
	}
	if (action == "finish") != (best.Worker != "") || action == "retry" {
		return fmt.Errorf("unexpected exploration decision %q", action)
	}
	if best.Worker == "" {
		if err := save(filepath.Join(dir, "declined.json"), "no independently verified scenario"); err != nil {
			return err
		}
	} else if err := save(filepath.Join(dir, "pending.json"), best); err != nil {
		return err
	}
	fmt.Print("ready")
	return nil
}

func finishScenario(dir string, p proposal, obs observation, g goal) error {
	if p.Worker != "birch" && p.Worker != "cedar" {
		return errors.New("invalid scenario worker")
	}

	s, hash, err := verifyScenario(g, p.Answer)
	if err != nil {
		return err
	}

	var verified struct {
		Hash  string
		Model string
	}
	if err := readJSON(filepath.Join(dir, p.Worker, "verified.json"), &verified); err != nil {
		return err
	}
	if verified.Hash != hash {
		return errors.New("scenario semantic hash did not reproduce")
	}
	if verified.Model != model {
		return errors.New("scenario model did not reproduce")
	}

	before, _, err := snapshot()
	if err != nil {
		return err
	}
	if before != obs.Workspace {
		return errors.New("workspace changed before scenario verification")
	}

	manifest, err := overlay(dir, map[string][]byte{})
	if err != nil {
		return err
	}

	if err := proofCommand(dir, "checks", "test", "-overlay="+manifest, "./..."); err != nil {
		return err
	}
	if err := finalChecks(dir); err != nil {
		return err
	}

	after, _, err := snapshot()
	if err != nil {
		return err
	}
	if after != obs.Workspace {
		return errors.New("workspace changed during scenario verification")
	}

	for _, path := range []string{"testdata", filepath.Join("testdata", "workloads")} {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			if err := os.Mkdir(path, 0755); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
			info, err = os.Lstat(path)
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("refusing unsafe scenario directory %q", path)
		}
	}

	name := digest([]byte(g.Package))[:16] + ".json"
	targetDir := filepath.Join("testdata", "workloads")
	fixture, err := json.MarshalIndent(map[string]string{
		"why":    s.Why,
		"recipe": s.Recipe,
		"first":  g.Design.Marker,
		"second": g.Design.Operator,
		"hash":   hash,
	}, "", "  ")
	if err != nil {
		return err
	}
	fixture = append(fixture, '\n')

	tmp, err := os.CreateTemp(targetDir, ".scenario-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(fixture); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Link(tmpName, filepath.Join(targetDir, name)); err != nil {
		return fmt.Errorf("publish new scenario fixture: %w", err)
	}

	return save(filepath.Join(dir, "accepted.json"), map[string]string{"kind": "scenario", "area": g.Package, "worker": p.Worker, "model": model, "file": filepath.Join(targetDir, name), "hash": hash})
}
