package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const module = "github.com/odvcencio/eusocia"
const designAllowance = 24
const allowance = 96 // model requests per UTC day, reserved before dispatch
type signal struct {
	Occurrences int    `json:"occurrences,omitempty"`
	Allocations int    `json:"allocations,omitempty"`
	Kind        string `json:"kind"`
	Target      string `json:"target"`
	Missed      int    `json:"missed,omitempty"`
	Statements  int    `json:"statements,omitempty"`
}
type goal struct {
	Design                           *design `json:",omitempty"`
	Evidence                         string
	Baseline                         measurement
	Signal                           signal
	File, Package, Name, Destination string
	SourceHash                       string
	Start, End, First, Last          int
	Args                             []string
	Result                           string
	HasError                         bool
	Gaps                             []int
	Failure, Probe                   string
}
type observation struct {
	Workspace  string
	Packages   int
	Failures   int
	Candidates []goal
	Reason     string
}

type block struct {
	line, size int
	uncovered  bool
}

func coverage(file string) (map[string][]block, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	if !s.Scan() || !strings.HasPrefix(s.Text(), "mode: ") {
		return nil, errors.New("missing Go coverage profile")
	}
	result := make(map[string][]block)
	for s.Scan() {
		path, rest, ok := strings.Cut(s.Text(), ":")
		if !ok || !strings.HasPrefix(path, module+"/") {
			return nil, errors.New("unexpected coverage file")
		}
		path = strings.TrimPrefix(path, module+"/")
		if !filepath.IsLocal(path) || filepath.Clean(path) != path {
			return nil, errors.New("invalid coverage path")
		}
		var line, col, last, end, size, count int
		if _, err := fmt.Sscanf(rest, "%d.%d,%d.%d %d %d", &line, &col, &last, &end, &size, &count); err != nil {
			return nil, err
		}
		result[path] = append(result[path], block{line, size, count == 0})
	}
	return result, s.Err()
}

func (g goal) measure(blocks []block) (total, missed int, lines []int) {
	for _, b := range blocks {
		if b.line < g.First || b.line > g.Last {
			continue
		}
		total += b.size
		if b.uncovered && b.size > 0 {
			missed += b.size
			lines = append(lines, b.line-g.First+1)
		}
	}
	return
}

// Go source and module state are the baseline for both rounds. Never publish
// a proposal evaluated against a different checkout or a concurrent edit.
func snapshot() (string, map[string]bool, error) {
	git := func(args ...string) ([]byte, error) { return exec.Command("git", args...).Output() }
	files, err := git("ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "*.go", "*.eus", "go.mod", "go.sum", "*.arb", "*.grammar", "*.ebnf", "*.bin")
	if err != nil {
		return "", nil, err
	}
	modified, err := git("diff", "HEAD", "--name-only", "-z", "--", "*.go")
	if err != nil {
		return "", nil, err
	}
	dirty := map[string]bool{}
	for _, name := range bytes.Split(modified, []byte{0}) {
		dirty[string(name)] = true
	}
	head, err := git("rev-parse", "HEAD")
	if err != nil {
		return "", nil, err
	}
	sum := sha256.New()
	sum.Write(head)
	for _, p := range bytes.Split(files, []byte{0}) {
		if len(p) == 0 {
			continue
		}
		file := string(p)
		info, err := os.Lstat(file)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", nil, err
		}
		if !info.Mode().IsRegular() {
			dirty[file] = true
			continue
		}
		b, err := os.ReadFile(file)
		if err != nil {
			return "", nil, err
		}
		fmt.Fprintf(sum, "%s%c%s", p, 0, digest(b))
	}
	return fmt.Sprintf("%x", sum.Sum(nil)), dirty, nil
}

type failedTests map[string][]string

func tests(dir string) (int, failedTests, error) {
	profile := filepath.Join(dir, "base.out")
	cmd := exec.Command("go", "test", "-count=1", "-json", "-timeout=100s", "-coverprofile="+profile, "./...")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	stdout, runErr := cmd.Output()
	dec := json.NewDecoder(bytes.NewReader(stdout))
	failed := make(failedTests)
	n := 0
	for {
		var v struct{ Action, Package, Test string }
		if err := dec.Decode(&v); err == io.EOF {
			break
		} else if err != nil {
			return 0, nil, err
		}
		if v.Action == "start" {
			n++
		}
		if v.Action == "fail" && v.Test != "" {
			folder := strings.TrimPrefix(v.Package, module)
			folder = filepath.Clean(strings.TrimPrefix(folder, "/"))
			name, _, _ := strings.Cut(v.Test, "/")
			failed[folder] = append(failed[folder], name)
		}
	}
	if runErr != nil && len(failed) == 0 {
		return n, nil, fmt.Errorf("repository test infrastructure failed: %w", runErr)
	}
	if n == 0 {
		return 0, nil, errors.New("no packages tested")
	}
	return n, failed, nil
}

func matchedFailure(names []string, fn string) string {
	for _, name := range names {
		prefix := "test" + strings.ToLower(fn)
		if strings.HasPrefix(strings.ToLower(name), prefix) && (len(name) == len(prefix) || name[len(prefix)] == '_' || name[len(prefix)] >= 'A' && name[len(prefix)] <= 'Z') {
			return name
		}
	}
	return ""
}

func discover(dir string) (observation, error) {
	var obs observation
	work, dirty, err := snapshot()
	if err != nil {
		return obs, err
	}
	obs.Workspace = work
	packages, failed, err := tests(dir)
	if err != nil {
		return obs, err
	}
	obs.Packages = packages
	for _, names := range failed {
		obs.Failures += len(names)
	}
	profile, err := coverage(filepath.Join(dir, "base.out"))
	if err != nil {
		return obs, err
	}
	tracked, err := exec.Command("git", "ls-files", "-z", "--", "*.go").Output()
	if err != nil {
		return obs, err
	}
	var gaps map[string]opportunity
	if obs.Failures == 0 {
		gaps, err = opportunities(dir)
		if err != nil {
			return obs, err
		}
	}
	if obs.Failures == 0 {
		planned, e := features()
		if e != nil {
			return obs, e
		}
		obs.Candidates = append(obs.Candidates, planned...)
		open, err := invitations()
		if err != nil {
			return obs, err
		}
		obs.Candidates = append(obs.Candidates, open...)
	}
	trackedFiles := map[string]bool{}
	for _, p := range bytes.Split(tracked, []byte{0}) {
		trackedFiles[string(p)] = true
	}
	for file, blocks := range profile {
		if (!trackedFiles[file] && file != target) || strings.HasPrefix(file, "maintenance/") || strings.HasSuffix(file, "_test.go") {
			continue
		}
		info, err := os.Lstat(file)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			return obs, err
		}
		fs := token.NewFileSet()
		tree, err := parser.ParseFile(fs, file, src, parser.ParseComments)
		if err != nil {
			return obs, err
		}
		if ast.IsGenerated(tree) {
			continue
		}
		if obs.Failures == 0 {
			plans := architecture(file, src, tree, fs)
			if dirty[file] && len(plans) > 0 {
				head, e := exec.Command("git", "show", "HEAD:"+file).Output()
				if e != nil {
					return obs, e
				}
				hs := token.NewFileSet()
				orig, e := parser.ParseFile(hs, file, head, 0)
				if e != nil {
					return obs, e
				}
				existing := map[string]int{}
				for _, plan := range architecture(file, head, orig, hs) {
					existing[plan.Design.Evidence] = len(plan.Design.Sites)
				}
				for _, plan := range plans {
					if existing[plan.Design.Evidence] == len(plan.Design.Sites) {
						obs.Candidates = append(obs.Candidates, plan)
					}
				}
			} else {
				obs.Candidates = append(obs.Candidates, plans...)
			}
		}
		for _, d := range tree.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Body == nil || fn.Type.TypeParams != nil || fn.Name.Name == "init" || fn.Name.Name == "main" {
				continue
			}
			start, end := fs.Position(fn.Pos()), fs.Position(fn.End())
			if end.Offset-start.Offset > 3800 {
				continue
			}
			g := goal{File: file, Name: fn.Name.Name, Package: tree.Name.Name, Start: start.Offset, End: end.Offset, First: start.Line, Last: end.Line, SourceHash: digest(src)}
			g.Signal.Target = file + "#" + g.Name
			g.Evidence = digest(src[g.Start:g.End])
			isAssign := file == target && g.Name == "assign"
			gap, measured := gaps[filepath.Dir(file)+"#"+g.Name]
			if dirty[file] && (!measured || !matchesHead(g, src)) {
				continue
			}
			if measured {
				g.Probe = gap.Test
				g.Failure = gap.Brief
				g.Signal.Kind = gap.Kind
				g.Destination = file
				if !g.eligible(tree, fn) && !(file == "target/local/execute.go" && g.Name == "backoffDelay" && safeBody(tree, fn)) {
					continue
				}
				obs.Candidates = append(obs.Candidates, g)
				continue
			}
			if !isAssign && !g.eligible(tree, fn) {
				continue
			}
			if obs.Failures > 0 {
				names := failed[filepath.Dir(file)]
				g.Failure = matchedFailure(names, g.Name)
				if isAssign {
					for _, name := range names {
						if name == "TestAssignments" || name == "TestReverseChain" {
							g.Failure = name
							break
						}
					}
				}
				if g.Failure == "" {
					continue
				}
				g.Signal.Kind = "go-test"
				g.Destination = file
			} else {
				if isAssign {
					continue
				}
				if !dirty[file] && g.measurable() {
					before, err := g.sample(dir, "")
					if err != nil {
						return obs, fmt.Errorf("sample %s: %w", g.Signal.Target, err)
					}
					if before.Allocations >= 64 {
						g.Baseline = before
						g.Signal.Kind = "allocation"
						g.Signal.Allocations = before.Allocations
						g.Destination = file
						obs.Candidates = append(obs.Candidates, g)
						continue
					}
				}
				if os.Getenv("EUSOCIA_MAINTENANCE_COVERAGE") != "1" {
					continue
				}
				g.Signal.Kind = "go-coverage"
				g.Signal.Statements, g.Signal.Missed, g.Gaps = g.measure(blocks)
				if g.Signal.Missed == 0 {
					continue
				}
				g.Destination = strings.TrimSuffix(file, ".go") + "_" + strings.ToLower(g.Name) + "_test.go"
				if _, err := os.Lstat(g.Destination); !os.IsNotExist(err) {
					continue
				}
			}
			obs.Candidates = append(obs.Candidates, g)
		}
	}
	sort.Slice(obs.Candidates, func(i, j int) bool { return obs.Candidates[i].Signal.Target < obs.Candidates[j].Signal.Target })
	return obs, nil
}

type ledger struct {
	Charges        map[string]string `json:",omitempty"`
	DesignPass     *plannerReservation
	DesignRequests int
	Seen           map[string]bool
	Day            string
	Requests       int
	Tried          map[string]time.Time
}

func ledgerFile(dir string) string { return filepath.Join(filepath.Dir(dir), "usage.json") }
func loadLedger(dir string, now time.Time) (ledger, error) {
	var l ledger
	b, err := os.ReadFile(ledgerFile(dir))
	if err == nil {
		if err = json.Unmarshal(b, &l); err != nil {
			return l, err
		}
	} else if !os.IsNotExist(err) {
		return l, err
	}
	day := now.UTC().Format(time.DateOnly)
	if l.Day != day {
		l.Day = day
		l.Charges = nil
		l.Requests = 0
		l.DesignRequests = 0
	}
	if l.Seen == nil {
		l.Seen = map[string]bool{}
	}
	if l.Tried == nil {
		l.Tried = map[string]time.Time{}
	}
	return l, nil
}
func (g goal) key() string { return g.Signal.Target + "@" + g.SourceHash }
func (g goal) fingerprint() string {
	if g.Design != nil {
		return g.Signal.Kind + ":" + g.Design.Evidence
	}
	if g.Signal.Kind == "allocation" || g.Signal.Kind == "go-coverage" {
		return g.Signal.Kind + ":" + g.Signal.Target + ":" + g.Evidence
	}
	return ""
}
func (l ledger) ready(g goal, now time.Time) bool {
	actions, err := decideEvents("", "admit", []policyEvent{{
		Goal: g, Ledger: l, Now: now, Round: 1,
	}})
	if err != nil || len(actions) != 1 {
		return false
	}
	if g.innovative() {
		return actions[0] == "recon"
	}
	return actions[0] == "repair"
}

func reserve(dir string, g goal) error {
	if g.innovative() {
		return errors.New("design requires recon")
	}

	return withLedger(dir, func(l *ledger) error {
		now := time.Now()
		if l.Charges == nil {
			l.Charges = map[string]string{}
		}

		chargeKey := filepath.Clean(dir)
		chargeValue := digest([]byte(g.key() + "\x00" + g.Signal.Kind + "\x00" + g.fingerprint()))
		_, err := os.Stat(filepath.Join(dir, "feedback"))
		if err == nil {
			if l.Charges[chargeKey] != chargeValue || g.fingerprint() != "" {
				return errors.New("retry missing matching first charge")
			}
			actions, e := decideEvents(dir, "verify", []policyEvent{{Goal: g, Ledger: *l, Now: now, Retryable: true, Round: 1}})
			if e != nil {
				return e
			}
			if actions[0] != "retry" {
				return errors.New("retry denied")
			}
			chargeKey += "/retry"
		} else if !os.IsNotExist(err) {
			return err
		} else {
			actions, e := decideEvents(dir, "admit", []policyEvent{{Goal: g, Ledger: *l, Now: now}})
			if e != nil {
				return e
			}
			if actions[0] != "repair" {
				return errors.New("ordinary repair denied")
			}
		}
		if _, ok := l.Charges[chargeKey]; ok {
			return errors.New("repair already reserved")
		}
		if l.Requests+2 > allowance {
			return errors.New("daily Luna request limit reached")
		}
		if k := g.fingerprint(); k != "" {
			l.Seen[k] = true
		}

		l.Requests += 2
		l.Tried[g.key()] = now
		l.Charges[chargeKey] = chargeValue
		for k, t := range l.Tried {
			if now.Sub(t) > 7*24*time.Hour {
				delete(l.Tried, k)
			}
		}
		return nil
	})
}

func save(file string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err = os.WriteFile(file+".next", append(b, '\n'), 0600); err != nil {
		return err
	}
	return os.Rename(file+".next", file)
}
func readJSON(file string, v any) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func admitBatch(dir string, goals []goal, l ledger, now time.Time) ([]goal, error) {
	unique := make([]goal, 0, len(goals))
	seen := make(map[string]bool, len(goals))
	for _, g := range goals {
		key := g.Signal.Kind + "@" + g.Signal.Target
		if seen[key] {
			return nil, fmt.Errorf("ambiguous signal %q", key)
		}
		seen[key] = true
		unique = append(unique, g)
	}
	if len(unique) == 0 {
		return nil, nil
	}

	events := make([]policyEvent, 0, len(unique))
	for _, g := range unique {
		events = append(events, policyEvent{
			Goal: g, Ledger: l, Now: now, Round: 1,
		})
	}
	actions, err := decideEvents(dir, "admit", events)
	if err != nil {
		return nil, err
	}
	if len(actions) != len(unique) {
		return nil, fmt.Errorf("admission returned %d decisions for %d events", len(actions), len(unique))
	}

	ready := make([]goal, 0, len(unique))
	for i, action := range actions {
		switch action {
		case "recon":
			if !unique[i].innovative() {
				return nil, fmt.Errorf("invalid admission action %q for ordinary goal", action)
			}
			ready = append(ready, unique[i])
		case "repair":
			if unique[i].innovative() {
				return nil, fmt.Errorf("invalid admission action %q for design goal", action)
			}
			ready = append(ready, unique[i])
		case "hold":
		default:
			return nil, fmt.Errorf("invalid admission action %q", action)
		}
	}
	return ready, nil
}

func probe(dir string) error {
	observedFile := filepath.Join(dir, "observed.json")
	var obs observation
	if err := readJSON(observedFile, &obs); os.IsNotExist(err) {
		now := time.Now()
		l, err := loadLedger(dir, now)
		if err != nil {
			return err
		}
		if l.Requests+2 > allowance {
			obs.Reason = "daily request limit"
			if err := save(filepath.Join(dir, "scan.json"), obs); err != nil {
				return err
			}
		} else {
			obs, err = discover(dir)
			if err != nil {
				return err
			}
		}
		if err := save(observedFile, obs); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return nil
}

func admit(dir string) error {
	scanFile := filepath.Join(dir, "scan.json")
	var obs observation
	err := readJSON(scanFile, &obs)
	if err == nil {
		if len(obs.Candidates) == 0 {
			if obs.Failures > 0 {
				return fmt.Errorf("%d failing tests have no eligible repair", obs.Failures)
			}
			return json.NewEncoder(os.Stdout).Encode([]signal{})
		}

		if _, err := os.Stat(filepath.Join(dir, "feedback")); err != nil {
			return fmt.Errorf("retry requires feedback: %w", err)
		}
		var selected goal
		if err := readJSON(filepath.Join(dir, "selection.json"), &selected); err != nil {
			return err
		}
		if selected.Signal.Kind == "" || selected.Signal.Target == "" {
			return fmt.Errorf("invalid selection feedback")
		}
		for _, candidate := range obs.Candidates {
			if candidate.Signal == selected.Signal && candidate.SourceHash == selected.SourceHash && candidate.fingerprint() == selected.fingerprint() {
				return json.NewEncoder(os.Stdout).Encode([]signal{candidate.Signal})
			}
		}
		return fmt.Errorf("selection does not match a scan candidate")
	}
	if !os.IsNotExist(err) {
		return err
	}

	if err := readJSON(filepath.Join(dir, "observed.json"), &obs); err != nil {
		return err
	}
	now := time.Now()
	l, err := loadLedger(dir, now)
	if err != nil {
		return err
	}
	ready, err := admitBatch(dir, obs.Candidates, l, now)
	if err != nil {
		return err
	}
	if len(ready) == 0 && obs.Failures == 0 && obs.Reason != "daily request limit" {
		src, err := os.ReadFile(grammarFile)
		if err != nil {
			return err
		}
		goals, err := workloadGoals(src)
		if err != nil {
			return err
		}
		eligible, err := admitBatch(dir, goals, l, now)
		if err != nil {
			return err
		}
		for _, g := range eligible {
			ready = append(ready, g)
			if len(ready) >= 40 {
				break
			}
		}
	}
	obs.Candidates = ready
	if len(obs.Candidates) == 0 && obs.Reason == "" {
		obs.Reason = "no eligible changes"
	}
	if err := save(scanFile, obs); err != nil {
		return err
	}
	if len(obs.Candidates) == 0 && obs.Failures > 0 {
		return fmt.Errorf("%d failing tests have no eligible repair", obs.Failures)
	}
	items := make([]signal, 0, len(obs.Candidates))
	for _, g := range obs.Candidates {
		items = append(items, g.Signal)
	}
	return json.NewEncoder(os.Stdout).Encode(items)
}
