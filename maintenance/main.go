// Command maintain runs the opt-in Eusocia repository maintenance recipe from
// the root of a trusted checkout. It never stages, commits or pushes.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	target   = "internal/barrier/assign.go"
	model    = "openai/gpt-6-luna"
	stateEnv = "EUSOCIA_MAINTENANCE_DIR"
)
const task = `Repair the scheduling function in Eusocia. Return ONLY this complete Go function (no package, imports, helpers, markdown or prose).
func assign(n, m int, edges [][2]int) []int
Nodes 0..n-1 are direct steps. The m ordered child regions have indices n..n+m-1. Each [from,to] is a prerequisite edge. from may be any node or child. to is always a direct step. All indices are valid. Return one integer for each direct step: the earliest gap it can occupy. Gap 0 is before any child. Gap 1 is after child n, gap 2 after child n+1, etc. The answer is the maximum 1-based child position reaching that step along any path, or zero if none. For n=2,m=1, edges={{2,0},{0,1}} return []int{1,1}. Handle unsorted edges, multiple sources, zero counts, duplicates, cycles and long chains. The caller checks real cycles separately. Do not mutate inputs. Use linear time and space, no recursion, goroutines, nested functions or dependencies. Only standard built-in functions are available. Explain the invariant in a short Go comment inside the function.`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) > 0 && (args[0] == "hook" || args[0] == "watch" || args[0] == "wake" || args[0] == "subscribe") {
		return wakeCommand(args)
	}

	if len(args) == 1 && args[0] == "sync-buckley" {
		return syncBuckley()
	}
	if len(args) == 2 && args[0] == "preview" {
		return preview(args[1])
	}
	if len(args) == 1 && args[0] == "inventory" {
		goals, err := invitations()
		if err != nil {
			return err
		}
		for _, g := range goals {
			fmt.Printf("=== %s ===\n%s\n", g.Signal.Target, g.Design.Body)
		}
		return nil
	}
	if len(args) == 3 && args[0] == "baseline" {
		var pairs []example
		if err := readJSON(args[1], &pairs); err != nil {
			return err
		}
		ref, err := prepareReference(pairs)
		if err != nil {
			return err
		}
		return save(args[2], ref)
	}
	if len(args) == 2 && args[0] == "attest" {
		return attest(args[1])
	}
	if len(args) == 0 {
		if branch := os.Getenv("EUSOCIA_MAINTENANCE_BRANCH"); branch != "" {
			got, err := exec.Command("git", "branch", "--show-current").Output()
			if err != nil {
				return err
			}
			if strings.TrimSpace(string(got)) != branch {
				fmt.Println("Skipping maintenance on another branch")
				return nil
			}
		}
		base := ".eusocia/maintenance"
		if err := os.MkdirAll(base, 0700); err != nil {
			return err
		}
		dir, err := os.MkdirTemp(base, "pass-")
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "Maintenance evidence", dir)
		cmd := exec.Command("eusocia", "run", "--no-cache", "maintenance/improve.eus")
		if runtime.GOOS == "linux" {
			cmd = exec.Command("flock", "--nonblock", "--conflict-exit-code", "75", filepath.Join(base, "pass.lock"), "eusocia", "run", "--no-cache", "maintenance/improve.eus")
		}
		db, err := filepath.Abs(".eusocia/dispatch-db")
		if err != nil {
			return err
		}
		if err = os.MkdirAll(db, 0700); err != nil {
			return err
		}
		cmd.Env = append(os.Environ(), stateEnv+"="+dir, "BUCKLEY_DATA_DIR="+db)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		err = cmd.Run()
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 75 {
			fmt.Println("Skipping overlapping maintenance pass")
			return nil
		}
		var obs observation
		if readJSON(filepath.Join(dir, "scan.json"), &obs) == nil {
			fmt.Printf("Scanned %d packages, %d failing tests, %d eligible targets. %s\n", obs.Packages, obs.Failures, len(obs.Candidates), obs.Reason)
		}
		if result, e := os.ReadFile(filepath.Join(dir, "accepted.json")); e == nil {
			fmt.Print(string(result))
		}
		return err
	}
	dir := os.Getenv(stateEnv)
	if dir == "" {
		return errors.New("start with ./dist/maintain")
	}
	switch {
	case args[0] == "probe" && len(args) == 1:
		return probe(dir)
	case args[0] == "admit" && len(args) == 1:
		return admit(dir)
	case args[0] == "brief" && len(args) == 3:
		return brief(dir, args[1], args[2])
	case args[0] == "evaluate" && len(args) == 2:
		return evaluate(dir, args[1])
	case args[0] == "finish" && len(args) == 1:
		return finish(dir)
	}
	return errors.New("unknown maintenance operation")
}

func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func brief(dir, pick, route string) error {
	var item struct {
		Target, Kind string
		Score        float64
		Key          string `json:"dedup_key"`
	}
	var permit struct {
		Count                     int
		Role, Tier, Profile, Rule string
		Policy                    string `json:"policy_sha256"`
		Brief                     int    `json:"brief_bytes"`
		Turns                     int    `json:"max_turns"`
		Minutes                   int    `json:"timeout_minutes"`
	}
	if decodeTool([]byte(route), &permit) != nil || permit.Brief != 16384 || permit.Count != 2 || permit.Role != "worker" || permit.Profile != "execution" || permit.Tier != "execute" || len(permit.Policy) != 64 || permit.Turns < 1 || permit.Minutes < 3 || permit.Rule == "" {
		return errors.New("no applicable Tiller route")
	}
	if decodeTool([]byte(pick), &item) != nil || len(item.Key) != 40 {
		return errors.New("invalid Reeve selection")
	}
	var obs observation
	if err := readJSON(filepath.Join(dir, "scan.json"), &obs); err != nil {
		return err
	}
	workspace, _, err := snapshot()
	if err != nil {
		return err
	}
	if workspace != obs.Workspace {
		return errors.New("maintenance scan is stale")
	}
	for _, g := range obs.Candidates {
		if g.Signal.Target != item.Target || g.Signal.Kind != item.Kind {
			continue
		}
		source, err := g.original()
		if err != nil {
			return err
		}
		message := g.prompt(source)
		recipe, err := os.ReadFile("maintenance/candidates.eus")
		if err != nil {
			return err
		}
		remain := permit.Brief - len(recipe) - len(message) - 32
		if remain < 0 {
			return errors.New("brief exceeds Tiller request")
		}
		if b, e := os.ReadFile(filepath.Join(dir, "feedback")); e == nil {
			message += "\nLast attempt:\n" + string(b[:min(len(b), remain)])
		} else if !os.IsNotExist(e) {
			return e
		}
		if err = save(filepath.Join(dir, "selection.json"), g); err != nil {
			return err
		}
		if err = save(filepath.Join(dir, "decision.json"), map[string]json.RawMessage{"reeve": json.RawMessage(pick), "tiller": json.RawMessage(route)}); err != nil {
			return err
		}
		if g.innovative() {
			directive, e := planDesign(dir, g, message)
			if e != nil {
				return e
			}
			if directive == "" {
				fmt.Print("null")
				return nil
			}
			message = "Implement this task within the proof constraints below.\n" + directive + "\n" + message
			if len(message)+len(recipe)+32 > permit.Brief {
				return errors.New("planned task exceeds Tiller request")
			}
			err = reserveImplementers(dir, g)
		} else {
			err = reserve(dir, g)
		}
		if err != nil {
			return err
		}
		fmt.Print("brief=" + message)
		return nil
	}
	return errors.New("Reeve chose a target outside the measured candidates")
}

func (g goal) original() ([]byte, error) {
	b, err := os.ReadFile(g.File)
	if err != nil {
		return nil, err
	}
	if digest(b) != g.SourceHash || g.Start < 0 || g.End > len(b) || g.End <= g.Start {
		return nil, errors.New("selected source changed")
	}
	return b, nil
}

// The overlay points at exactly one proposed file. Compare the target's
// covered statements, never the package percentage rounded by go test.
func (g goal) verify(dir string, src []byte, full bool) (int, string, error) {
	path, err := filepath.Abs(filepath.Join(dir, "candidate.go"))
	if err != nil {
		return 0, "", err
	}
	if err = os.WriteFile(path, src, 0600); err != nil {
		return 0, "", err
	}
	dest, err := filepath.Abs(g.Destination)
	if err != nil {
		return 0, "", err
	}
	manifest := filepath.Join(dir, "overlay.json")
	if err = save(manifest, map[string]any{"Replace": map[string]string{dest: path}}); err != nil {
		return 0, "", err
	}
	if err := g.checkProbe(dir, manifest); err != nil {
		return 0, err.Error(), nil
	}
	pkg := "./" + filepath.Dir(g.File)
	if full {
		pkg = "./..."
	}
	profile := filepath.Join(dir, "coverage.out")
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-count=1", "-timeout=110s", "-coverprofile="+profile, "-overlay="+manifest, pkg)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	log, err := cmd.CombinedOutput()
	if e := os.WriteFile(filepath.Join(dir, "checks.log"), log, 0600); e != nil {
		return 0, "", e
	}
	if ctx.Err() != nil {
		return 0, "", ctx.Err()
	}
	if err != nil {
		// Return only the failed assertion from a generated test. Other test
		// logs can contain private workspace data.
		for _, line := range strings.Split(string(log), "\n") {
			if strings.Contains(line, filepath.Base(g.Destination)+":") || strings.Contains(line, "slots n=") {
				return 0, strings.TrimSpace(line), nil
			}
		}
		return 0, "failed independent Go checks", nil
	}
	if g.Signal.Kind == "allocation" {
		after, err := g.sample(dir, path)
		if err != nil {
			return 0, "failed allocation sample", nil
		}
		gain, reason := g.Baseline.gain(after)
		return gain, reason, nil
	}
	if g.Signal.Kind != "go-coverage" {
		return 1, "", nil
	}
	blocks, err := coverage(profile)
	if err != nil {
		return 0, "", err
	}
	total, missed, _ := g.measure(blocks[g.File])
	if total != g.Signal.Statements || missed >= g.Signal.Missed {
		return 0, "no additional statements covered", nil
	}
	return g.Signal.Missed - missed, "", nil
}
