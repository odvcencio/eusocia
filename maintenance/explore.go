package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/internal/parser"
)

const grammarFile = "grammar/eusocia.grammar"
const parserBlob = "internal/parser/eusocia.bin"

func trackedGo() ([]string, error) {
	data, err := exec.Command("git", "ls-files", "-z", "--", "*.go").Output()
	if err != nil {
		return nil, err
	}
	dirty, err := exec.Command("git", "diff", "--name-only", "-z", "HEAD", "--", "*.go").Output()
	if err != nil {
		return nil, err
	}
	skip := map[string]bool{"": true}
	for _, p := range strings.Split(string(dirty), "\x00") {
		skip[p] = true
	}
	var files []string
	for _, p := range strings.Split(string(data), "\x00") {
		if !skip[p] {
			files = append(files, p)
		}
	}
	return files, nil
}

type exploration struct {
	Why      string
	Rules    map[string]string
	Examples []example
	Moves    map[string]string
}
type example struct{ Before, After string }

const invitation = `Choose a worthwhile improvement yourself using these live sources. Identify the user problem, avoid stylistic churn and return null when no change earns its cost. Return null or one JSON object with "why" and the following evidence. Do not use markdown.
`
const syntaxBrief = `"rules": {"rule_name":"replacement right side"}, "examples":[{"before":"complete valid .eus recipe","after":"equivalent recipe with new syntax"}, ...]. Invent real target-neutral syntax. Keep the existing named tree shapes understood by the compiler. Do not add keywords specific to an adapter. Supply two examples with different node counts or kinds. Renaming steps does not count. Each AFTER must fail parsing today, then compile to exactly the same IR as its BEFORE, including after formatting. Original programs must still work. No precedence conflicts or external scanner.
`
const singleStep = `exec "build" { argv = ["true"] }`
const dependentSteps = `exec "build" { argv = ["true"] }
exec "publish" {
  after build
  argv = ["true"]
}`

const baselineExamples = `Use real steps in BEFORE. Bare names and invented adapters do not create executable nodes. Here are two valid starting points. Adapt them to your idea.

` + singleStep + "\n\n" + dependentSteps + "\n\nCurrent grammar:\n"

const layoutBrief = `"moves":{"package/path:function":"package/path/destination.go", ...}. Propose a package-level reorganization by moving related declarations between existing files. Copy the quoted keys and values exactly into moves. Parentheses give the source file and estimated edge reduction in isolation. Omit them from JSON. Combined moves may interact. Use full paths including directory for destinations. Cut at least two distinct cross-file call edges without growing the largest affected file. No new Go source. Group by responsibility. Consider downstream impact. 24 moves maximum.
`

func invitations() ([]goal, error) {
	src, err := os.ReadFile(grammarFile)
	if err != nil {
		return nil, err
	}
	l, err := inspectLayout()
	if err != nil {
		return nil, err
	}
	return l.areas(src), nil
}

// Use separate evidence and cooldown keys so edits in one package cannot
// reopen unrelated areas. Stable targets let Reeve rank each area independently.
func (l *layout) areas(src []byte) []goal {
	const limit = 14100
	var goals []goal
	add := func(area, path string, source []byte, body string, n int) {
		goals = append(goals, goal{Package: area, Design: &design{Evidence: digest([]byte(area + "\x00" + body)), Body: body}, File: path, End: len(source), SourceHash: digest(source), Signal: signal{Kind: "explore", Target: "eusocia/" + area, Occurrences: n}})
	}
	if body := invitation + syntaxBrief + baselineExamples + string(src); len(body) <= limit {
		add("grammar", grammarFile, src, body, 1)
	}
	packages := map[string]*layout{}
	for path, u := range l.files {
		pkg := filepath.Dir(path)
		if packages[pkg] == nil {
			packages[pkg] = &layout{files: map[string]unitFile{}, funcs: map[string]function{}}
		}
		packages[pkg].files[path] = u
	}
	for key, f := range l.funcs {
		packages[filepath.Dir(f.file)].funcs[key] = f
	}
	for pkg, part := range packages {
		prefix := invitation + layoutBrief + "Package: " + pkg + "\nPotential moves:\n"
		graph, gain := part.inventory(limit - len(prefix))
		if gain < 2 {
			continue
		}
		var first string
		for path := range part.files {
			if first == "" || path < first {
				first = path
			}
		}
		add(pkg, first, part.files[first].source, prefix+graph, part.cuts(nil))
	}
	sort.Slice(goals, func(i, j int) bool { return goals[i].Package < goals[j].Package })
	return goals
}

func (g goal) scopedProposal(answer string) (exploration, error) {
	x, err := parseExploration(answer)
	if err != nil {
		return x, err
	}
	if (g.Package == "grammar") != (len(x.Rules) > 0) {
		return x, errors.New("proposal outside selected area")
	}
	for key, to := range x.Moves {
		pkg, _, ok := strings.Cut(key, ":")
		if !ok || pkg != g.Package || filepath.Dir(to) != g.Package {
			return x, errors.New("move outside selected package")
		}
	}
	return x, nil
}

func parseExploration(answer string) (exploration, error) {
	var x exploration
	if len(answer) > 18000 {
		return x, errors.New("oversized proposal")
	}
	dec := json.NewDecoder(strings.NewReader(unfence(answer)))
	dec.DisallowUnknownFields()
	if !json.Valid([]byte(unfence(answer))) || dec.Decode(&x) != nil || len(strings.TrimSpace(x.Why)) < 16 || len(x.Why) > 480 || (len(x.Rules) == 0) == (len(x.Moves) == 0) {
		return x, errors.New("no verifiable proposal")
	}
	if len(x.Rules) > 0 {
		if len(x.Rules) > 8 || len(x.Examples) < 2 || len(x.Examples) > 5 {
			return x, errors.New("need 2-5 syntax witnesses and at most eight rules")
		}
		for _, e := range x.Examples {
			if len(e.Before) > 1200 || len(e.After) > 1200 || e.After == "" || e.Before == "" {
				return x, errors.New("invalid example")
			}
		}
	} else if len(x.Examples) != 0 {
		return x, errors.New("unexpected syntax witnesses")
	}
	return x, nil
}

var targetKeyword = regexp.MustCompile(`(?i)"(slurm|githubactions|github_actions|local|irjson|aws|gcp|kubernetes|buckley)"`)
var ruleName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func changeGrammar(src []byte, rules map[string]string) ([]byte, error) {
	lines := strings.Split(strings.TrimSuffix(string(src), "\n"), "\n")
	var keys []string
	for k := range rules {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		rhs := rules[k]
		if targetKeyword.MatchString(rhs) || !ruleName.MatchString(k) || len(rhs) > 1400 || strings.TrimSpace(rhs) == "" || strings.ContainsAny(rhs, "\r\n\x00") {
			return nil, errors.New("invalid rule")
		}
		prefix := "rule " + k + " = "
		found := false
		for i, line := range lines {
			if strings.HasPrefix(line, prefix) {
				lines[i] = prefix + rhs
				found = true
				break
			}
		}
		if !found {
			lines = append(lines, prefix+rhs)
		}
	}
	result := []byte(strings.Join(lines, "\n") + "\n")
	if bytes.Equal(result, src) {
		return nil, errors.New("unchanged grammar")
	}
	return result, nil
}

func semantic(src string) (string, error) {
	ir, ds, err := compile.Source("proof.eus", []byte(src), compile.Options{})
	if err != nil || ir == nil || eusocia.HasErrors(ds) || len(ir.Root.Nodes)+len(ir.Root.Children) == 0 {
		return "", errors.New("expected a compilable recipe with nodes")
	}
	return ir.SemanticHash()
}

type reference struct {
	Examples []example
	Hashes   []string
	Corpus   map[string]string
}

// Step labels and argument values alone do not demonstrate a second use.
func witnessShape(region eusocia.Region) string {
	var b strings.Builder
	for _, n := range region.Nodes {
		fmt.Fprintf(&b, "%s.%s;", n.Kind.Dialect, n.Kind.Name)
	}
	for _, child := range region.Children {
		b.WriteString(witnessShape(child))
	}
	return b.String()
}

func prepareReference(pairs []example) (reference, error) {
	ref := reference{Examples: pairs, Corpus: map[string]string{}}
	seen := map[string]bool{}
	for _, pair := range pairs {
		ir, ds, err := compile.Source("proof.eus", []byte(pair.Before), compile.Options{})
		if err != nil || ir == nil || eusocia.HasErrors(ds) {
			return ref, errors.New("invalid baseline example")
		}
		shape := witnessShape(ir.Root)
		if shape == "" || seen[shape] {
			return ref, errors.New("examples must differ in node counts or kinds")
		}
		seen[shape] = true
		h, err := ir.SemanticHash()
		if err != nil {
			return ref, err
		}
		parsed, err := parser.Parse("novel.eus", []byte(pair.After))
		if err != nil {
			return ref, err
		}
		failed := eusocia.HasErrors(parsed.Diagnostics)
		parsed.Close()
		if !failed {
			return ref, errors.New("syntax already accepted")
		}
		ref.Hashes = append(ref.Hashes, h)
	}
	for _, glob := range []string{"examples/*.eus", "maintenance/*.eus", "testdata/examples/*.eus"} {
		files, _ := filepath.Glob(glob)
		for _, f := range files {
			data, err := os.ReadFile(f)
			if err != nil {
				return ref, err
			}
			if h, err := semantic(string(data)); err == nil {
				ref.Corpus[f] = h
			}
		}
	}
	if len(ref.Corpus) == 0 {
		return ref, errors.New("empty compatibility corpus")
	}
	return ref, nil
}

// Called in a separate process compiled against the candidate embedded blob.
// Compile and format only. Witness recipes must never be executed.
func attest(path string) error {
	var ref reference
	if err := readJSON(path, &ref); err != nil {
		return err
	}
	if len(ref.Hashes) != len(ref.Examples) || len(ref.Hashes) < 2 {
		return errors.New("invalid references")
	}
	for f, want := range ref.Corpus {
		data, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		if got, e := semantic(string(data)); e != nil || got != want {
			return fmt.Errorf("plan changed for %s", f)
		}
	}
	for n, p := range ref.Examples {
		formatted, err := compile.Format([]byte(p.After))
		if err != nil {
			return err
		}
		again, err := compile.Format(formatted)
		if err != nil || !bytes.Equal(again, formatted) {
			return errors.New("unstable formatter")
		}
		for _, s := range []string{p.Before, p.After, string(formatted)} {
			h, e := semantic(s)
			if e != nil || h != ref.Hashes[n] {
				return fmt.Errorf("witness %d changed plan", n+1)
			}
		}
	}
	return nil
}

func proofCommand(dir, label string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOMEMLIMIT=2GiB")
	out, err := cmd.CombinedOutput()
	if e := os.WriteFile(filepath.Join(dir, label+".log"), out, 0600); e != nil {
		return e
	}
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	return nil
}

func overlay(dir string, changes map[string][]byte) (string, error) {
	paths := map[string]string{}
	for path, data := range changes {
		dest, err := filepath.Abs(path)
		if err != nil {
			return "", err
		}
		staged, err := filepath.Abs(filepath.Join(dir, digest([]byte(path))[:16]+filepath.Ext(path)))
		if err != nil {
			return "", err
		}
		if err = os.WriteFile(staged, data, 0600); err != nil {
			return "", err
		}
		paths[dest] = staged
	}
	manifest := filepath.Join(dir, "overlay.json")
	return manifest, save(manifest, map[string]any{"Replace": paths})
}

type bundle struct {
	Evidence      string
	Before, After int
	Digests       map[string]string
}

func prove(dir string, x exploration, full bool) (bundle, map[string][]byte, error) {
	var b bundle
	changes := map[string][]byte{}
	var err error
	if len(x.Rules) > 0 {
		// Use the checkout's baseline, even when the timer runs an older binary.
		pairs := filepath.Join(dir, "examples.json")
		if err = save(pairs, x.Examples); err != nil {
			return b, nil, err
		}
		ref := filepath.Join(dir, "reference.json")
		if err = proofCommand(dir, "baseline", "run", "./maintenance", "baseline", pairs, ref); err != nil {
			return b, nil, err
		}
		src, err := os.ReadFile(grammarFile)
		if err != nil {
			return b, nil, err
		}
		changes[grammarFile], err = changeGrammar(src, x.Rules)
		if err != nil {
			return b, nil, err
		}
		manifest, err := overlay(dir, changes)
		if err != nil {
			return b, nil, err
		}
		blob := filepath.Join(dir, "generated.bin")
		if err = proofCommand(dir, "generate", "run", "-overlay="+manifest, "./cmd/eusocia-gen", "-out", blob, "-ebnf", filepath.Join(dir, "generated.ebnf")); err != nil {
			return b, nil, err
		}
		changes["grammar/eusocia.ebnf"], err = os.ReadFile(filepath.Join(dir, "generated.ebnf"))
		if err != nil {
			return b, nil, err
		}
		changes[parserBlob], err = os.ReadFile(blob)
		if err != nil {
			return b, nil, err
		}
		manifest, err = overlay(dir, changes)
		if err != nil {
			return b, nil, err
		}
		if err = proofCommand(dir, "equivalence", "run", "-overlay="+manifest, "./maintenance", "attest", ref); err != nil {
			return b, nil, err
		}
		b.Evidence = "new syntax witnesses with identical plans"
		b.After = len(x.Examples)
	} else {
		l, e := inspectLayout()
		if e != nil {
			return b, nil, e
		}
		b.Evidence = "cross-file call edges"
		b.Before = l.cuts(nil)
		var gain int
		changes, gain, err = l.relocate(x.Moves)
		if err != nil {
			return b, nil, err
		}
		b.After = b.Before - gain
	}
	manifest, err := overlay(dir, changes)
	if err != nil {
		return b, nil, err
	}
	b.Digests = map[string]string{}
	for p, data := range changes {
		b.Digests[p] = digest(data)
	}
	if err := save(filepath.Join(dir, "proof.json"), b); err != nil {
		return b, nil, err
	}
	args := []string{"test", "-count=1", "-timeout=110s", "-overlay=" + manifest}
	if full {
		args = append(args, "./...")
	} else if len(x.Rules) > 0 {
		args = append(args, "./grammar", "./internal/ast", "./internal/parser", "./compile")
	} else {
		packages := map[string]bool{}
		for path := range changes {
			packages["./"+filepath.Dir(path)] = true
		}
		for pkg := range packages {
			args = append(args, pkg)
		}
	}
	if err = proofCommand(dir, "checks", args...); err != nil {
		return b, nil, err
	}
	return b, changes, nil
}

func evaluateExploration(base, dir string, workers []worker, g goal) error {
	var best proposal
	for _, w := range workers {
		sub := filepath.Join(dir, w.ID)
		if err := os.Mkdir(sub, 0700); err != nil {
			return err
		}
		x, err := g.scopedProposal(w.Answer)
		var b bundle
		if err == nil {
			b, _, err = prove(sub, x, false)
		}
		if err != nil {
			if e := save(filepath.Join(sub, "declined.json"), map[string]string{"reason": err.Error()}); e != nil {
				return e
			}
			continue
		}
		// Prefer the smaller change surface among independently proven plans.
		if best.Worker == "" || len(b.Digests) < best.Size {
			best = proposal{Worker: w.ID, Answer: w.Answer, Size: len(b.Digests), Proof: &b}
		}
	}
	action, policyErr := policyAction(base, g, "verify", policyEvent{Round: 1, Passed: best.Worker != ""})
	if policyErr != nil {
		return policyErr
	}
	if (action == "finish") != (best.Worker != "") || action == "retry" {
		return fmt.Errorf("unexpected exploration decision %q", action)
	}
	if best.Worker == "" {
		if err := save(filepath.Join(base, "declined.json"), "no independently verified gain"); err != nil {
			return err
		}
	} else if err := save(filepath.Join(base, "pending.json"), best); err != nil {
		return err
	}
	fmt.Print("ready")
	return nil
}

func finishExploration(dir string, p proposal, obs observation, g goal) error {
	x, err := g.scopedProposal(p.Answer)
	if err != nil {
		return err
	}
	verified, changes, err := prove(dir, x, true)
	if err != nil {
		return err
	}
	if p.Proof == nil || !reflect.DeepEqual(*p.Proof, verified) {
		return errors.New("proof did not reproduce")
	}
	if err = finalChecks(dir); err != nil {
		return err
	}
	if err = publishBundle(dir, obs.Workspace, changes); err != nil {
		return err
	}
	// A successful change alters its own evidence. Suppress the resulting
	// inventory too, so the next clock tick cannot feed on its own output.
	next, err := invitations()
	if err != nil {
		return err
	}
	l, err := loadLedger(dir, time.Now())
	if err != nil {
		return err
	}
	for _, area := range next {
		if area.Package == g.Package {
			l.Seen[area.fingerprint()] = true
		}
	}
	if err = save(ledgerFile(dir), l); err != nil {
		return err
	}
	return save(filepath.Join(dir, "accepted.json"), map[string]any{"kind": "explore", "area": g.Package, "worker": p.Worker, "model": model, "why": x.Why, "proof": verified, "proposal": x})
}

func publishBundle(dir, workspace string, changes map[string][]byte) error {
	var paths []string
	original := map[string][]byte{}
	for path := range changes {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("invalid publish target %s", path)
		}
		old, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		original[path] = old
		paths = append(paths, path)
	}
	sort.Strings(paths)
	if err := save(filepath.Join(dir, "originals.json"), original); err != nil {
		return err
	}
	current, _, err := snapshot()
	if err != nil {
		return err
	}
	if current != workspace {
		return errors.New("checkout changed during verification")
	}
	return replaceAll(paths, original, changes)
}

func replaceAll(paths []string, original, changes map[string][]byte) error {
	for n, path := range paths {
		if err := publish(path, []byte(digest(original[path])), changes[path]); err != nil {
			// Undo only our own writes, never a subsequent edit.
			for j := n - 1; j >= 0; j-- {
				f := paths[j]
				if rollback := publish(f, []byte(digest(changes[f])), original[f]); rollback != nil {
					err = errors.Join(err, fmt.Errorf("restore %s from originals.json: %w", f, rollback))
				}
			}
			return err
		}
	}
	return nil
}

// preview exercises the production proof gates without contacting workers
// or publishing any files. Its artifacts stay in the private run directory.
func preview(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	x, err := parseExploration(string(raw))
	if err != nil {
		return err
	}
	if err = os.MkdirAll(".eusocia/maintenance", 0700); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(".eusocia/maintenance", "preview-")
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, dir)
	b, _, err := prove(dir, x, true)
	if err != nil {
		return err
	}
	if err = finalChecks(dir); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(b)
}
