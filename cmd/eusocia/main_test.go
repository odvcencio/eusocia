package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/history"
	"github.com/odvcencio/eusocia/target/irjson"
)

func examplePath(name string) string {
	return filepath.Join("..", "..", "testdata", "examples", name)
}

func runCmd(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	code = run(args, &outBuf, &errBuf)
	return outBuf.String(), errBuf.String(), code
}

func combined(stdout, stderr string) string {
	return stdout + "\n" + stderr
}

func TestParse(t *testing.T) {
	path := examplePath("ci.eus")

	stdout, stderr, code := runCmd(t, "parse", path)
	if code != 0 {
		t.Fatalf("parse code = %d, want 0 (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stdout, "source") {
		t.Errorf("parse sexpr output %q does not contain %q", stdout, "source")
	}

	stdout, stderr, code = runCmd(t, "parse", "--format", "json", path)
	if code != 0 {
		t.Fatalf("parse --format json code = %d, want 0 (stderr: %s)", code, stderr)
	}
	var out struct {
		File        string               `json:"file"`
		SExpr       string               `json:"sexpr"`
		Diagnostics []eusocia.Diagnostic `json:"diagnostics"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("parse --format json produced invalid JSON: %v\n%s", err, stdout)
	}
	if out.SExpr == "" || !strings.Contains(out.SExpr, "source") {
		t.Errorf("parse json sexpr = %q, want non-empty containing %q", out.SExpr, "source")
	}
	if len(out.Diagnostics) != 0 {
		t.Errorf("parse json diagnostics = %v, want none", out.Diagnostics)
	}

	// Missing file and bad format are failures.
	if _, _, code := runCmd(t, "parse", filepath.Join(t.TempDir(), "nope.eus")); code == 0 {
		t.Error("parse of missing file: code = 0, want nonzero")
	}
	if _, _, code := runCmd(t, "parse", "--format", "yaml", path); code == 0 {
		t.Error("parse --format yaml: code = 0, want nonzero")
	}
}

func TestCheck(t *testing.T) {
	ci := examplePath("ci.eus")
	stdout, stderr, code := runCmd(t, "check", ci)
	if code != 0 {
		t.Fatalf("check ci.eus code = %d, want 0 (stdout: %s stderr: %s)", code, stdout, stderr)
	}

	sunset := examplePath("sunset_example.eus")
	stdout, stderr, code = runCmd(t, "check", sunset)
	if code == 0 {
		t.Fatal("check sunset_example.eus without --allow-sunset: code = 0, want nonzero")
	}
	if !strings.Contains(combined(stdout, stderr), "EUS1702") {
		t.Errorf("check sunset output %q does not contain EUS1702", combined(stdout, stderr))
	}

	stdout, stderr, code = runCmd(t, "check", "--allow-sunset", sunset)
	if code != 0 {
		t.Fatalf("check sunset_example.eus --allow-sunset code = %d, want 0 (stdout: %s stderr: %s)", code, stdout, stderr)
	}

	// JSON diagnostics mode.
	stdout, stderr, code = runCmd(t, "check", "--format", "json", sunset)
	if code == 0 {
		t.Fatal("check --format json sunset: code = 0, want nonzero")
	}
	var diags []eusocia.Diagnostic
	if err := json.Unmarshal([]byte(stdout), &diags); err != nil {
		t.Fatalf("check --format json produced invalid JSON: %v\n%s\nstderr: %s", err, stdout, stderr)
	}
	found := false
	for _, d := range diags {
		if d.Code == "EUS1702" {
			found = true
		}
	}
	if !found {
		t.Errorf("check --format json diagnostics %v do not contain EUS1702", diags)
	}

	// JSON mode on a clean file yields exit 0; ci.eus may carry
	// warnings, but no error-severity diagnostics.
	stdout, _, code = runCmd(t, "check", "--format=json", ci)
	if code != 0 {
		t.Fatalf("check --format=json ci.eus code = %d, want 0", code)
	}
	diags = nil
	if err := json.Unmarshal([]byte(stdout), &diags); err != nil {
		t.Fatalf("check --format=json ci.eus invalid JSON: %v\n%s", err, stdout)
	}
	for _, d := range diags {
		if d.Severity == eusocia.SeverityError {
			t.Errorf("check ci.eus error diagnostic = %v, want none", d.Format())
		}
	}
}

func TestFmtCheckAndWrite(t *testing.T) {
	dir := t.TempDir()
	src := []byte("pipeline \"p\" {\nstage \"s\" {}\n}\n")

	path := filepath.Join(dir, "p.eus")
	if err := os.WriteFile(path, src, 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}

	// --check fails on unformatted input.
	_, _, code := runCmd(t, "fmt", "--check", path)
	if code == 0 {
		t.Fatal("fmt --check on unformatted file: code = 0, want nonzero")
	}

	// Default fmt prints the formatted source to stdout.
	stdout, stderr, code := runCmd(t, "fmt", path)
	if code != 0 {
		t.Fatalf("fmt code = %d, want 0 (stderr: %s)", code, stderr)
	}
	formatted := stdout
	if !strings.Contains(formatted, "  stage") {
		t.Errorf("fmt output %q does not indent the stage block", formatted)
	}

	// fmt -w rewrites the file in place.
	path2 := filepath.Join(dir, "q.eus")
	if err := os.WriteFile(path2, src, 0o644); err != nil {
		t.Fatalf("write source2: %v", err)
	}
	_, stderr, code = runCmd(t, "fmt", "-w", path2)
	if code != 0 {
		t.Fatalf("fmt -w code = %d, want 0 (stderr: %s)", code, stderr)
	}
	got, err := os.ReadFile(path2)
	if err != nil {
		t.Fatalf("read formatted file: %v", err)
	}
	if string(got) != formatted {
		t.Errorf("fmt -w file = %q, want formatted output %q", got, formatted)
	}

	// --check now passes on the rewritten file.
	_, _, code = runCmd(t, "fmt", "--check", path2)
	if code != 0 {
		t.Fatalf("fmt --check on formatted file: code = %d, want 0", code)
	}
}

func TestExplain(t *testing.T) {
	// release.eus (rather than ci.eus, whose matrix graph the
	// explainer reports as cyclic).
	path := examplePath("release.eus")

	stdout, stderr, code := runCmd(t, "explain", path)
	if code != 0 {
		t.Fatalf("explain code = %d, want 0 (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stdout, "Pipeline:") {
		t.Errorf("explain text %q does not contain %q", stdout, "Pipeline:")
	}

	stdout, stderr, code = runCmd(t, "explain", "--format", "json", path)
	if code != 0 {
		t.Fatalf("explain --format json code = %d, want 0 (stderr: %s)", code, stderr)
	}
	var report struct {
		Pipeline     string `json:"pipeline"`
		SemanticHash string `json:"semantic_hash"`
	}
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("explain --format json invalid JSON: %v\n%s", err, stdout)
	}
	if report.Pipeline == "" {
		t.Errorf("explain json pipeline is empty: %s", stdout)
	}
	if report.SemanticHash == "" {
		t.Errorf("explain json semantic_hash is empty: %s", stdout)
	}

	// Sunset input needs --allow-sunset.
	sunset := examplePath("sunset_example.eus")
	if _, _, code := runCmd(t, "explain", sunset); code == 0 {
		t.Error("explain sunset without --allow-sunset: code = 0, want nonzero")
	}
	if _, _, code := runCmd(t, "explain", "--allow-sunset", sunset); code != 0 {
		t.Error("explain sunset with --allow-sunset: code != 0, want 0")
	}
}

func TestEmit(t *testing.T) {
	path := examplePath("ci.eus")

	ir, diags, err := compile.File(path, compile.Options{})
	if err != nil {
		t.Fatalf("compile.File: %v", err)
	}
	if eusocia.HasErrors(diags) {
		t.Fatalf("compile.File diagnostics: %v", diags)
	}
	wantHash, err := ir.SemanticHash()
	if err != nil {
		t.Fatalf("SemanticHash: %v", err)
	}

	// Emit to stdout with the explicit target.
	stdout, stderr, code := runCmd(t, "emit", "--target", "eusocia-ir-json", path)
	if code != 0 {
		t.Fatalf("emit code = %d, want 0 (stderr: %s)", code, stderr)
	}
	decoded, err := irjson.Decode(strings.NewReader(stdout))
	if err != nil {
		t.Fatalf("emit stdout is not valid IR JSON: %v\n%s", err, stdout)
	}
	gotHash, err := decoded.SemanticHash()
	if err != nil {
		t.Fatalf("decoded SemanticHash: %v", err)
	}
	if gotHash != wantHash {
		t.Errorf("emit round-trip hash = %q, want %q", gotHash, wantHash)
	}

	// Emit to a file with -o (default target).
	outPath := filepath.Join(t.TempDir(), "out.json")
	stdout, stderr, code = runCmd(t, "emit", "-o", outPath, path)
	if code != 0 {
		t.Fatalf("emit -o code = %d, want 0 (stderr: %s)", code, stderr)
	}
	if stdout != "" {
		t.Errorf("emit -o stdout = %q, want empty", stdout)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read emit -o file: %v", err)
	}
	decoded, err = irjson.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("emit -o file is not valid IR JSON: %v", err)
	}
	gotHash, err = decoded.SemanticHash()
	if err != nil {
		t.Fatalf("decoded (-o) SemanticHash: %v", err)
	}
	if gotHash != wantHash {
		t.Errorf("emit -o round-trip hash = %q, want %q", gotHash, wantHash)
	}

	// Unknown target fails.
	if _, _, code := runCmd(t, "emit", "--target", "bogus", path); code == 0 {
		t.Error("emit --target bogus: code = 0, want nonzero")
	}
}

func TestAdaptersVerify(t *testing.T) {
	dir := t.TempDir()
	adapterPath := filepath.Join(dir, "fake-adapter")
	content := []byte("fake adapter binary\n")
	if err := os.WriteFile(adapterPath, content, 0o755); err != nil {
		t.Fatalf("write adapter: %v", err)
	}
	sum := sha256.Sum256(content)
	goodSHA := hex.EncodeToString(sum[:])

	writeLock := func(sha string) string {
		lf := eusocia.AdapterLockfile{
			Version: eusocia.AdapterVersion,
			Adapters: []eusocia.AdapterLockEntry{
				{Name: "fake", Dialect: "fake", Command: adapterPath, SHA256: sha},
			},
		}
		data, err := json.MarshalIndent(lf, "", "  ")
		if err != nil {
			t.Fatalf("marshal lockfile: %v", err)
		}
		lockPath := filepath.Join(dir, "eusocia.adapters.lock")
		if err := os.WriteFile(lockPath, data, 0o644); err != nil {
			t.Fatalf("write lockfile: %v", err)
		}
		return lockPath
	}

	lockPath := writeLock(goodSHA)
	stdout, stderr, code := runCmd(t, "adapters", "verify", lockPath)
	if code != 0 {
		t.Fatalf("adapters verify (good sha) code = %d, want 0 (stdout: %s stderr: %s)", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "fake") {
		t.Errorf("adapters verify output %q does not mention adapter %q", stdout, "fake")
	}

	// Corrupt the adapter on disk: the pinned digest no longer matches.
	if err := os.WriteFile(adapterPath, []byte("tampered\n"), 0o755); err != nil {
		t.Fatalf("tamper adapter: %v", err)
	}
	stdout, stderr, code = runCmd(t, "adapters", "verify", lockPath)
	if code == 0 {
		t.Fatal("adapters verify (sha mismatch) code = 0, want nonzero")
	}
	if !strings.Contains(strings.ToLower(combined(stdout, stderr)), "mismatch") {
		t.Errorf("adapters verify mismatch output %q does not mention mismatch", combined(stdout, stderr))
	}

	// Missing lockfile fails too.
	if _, _, code := runCmd(t, "adapters", "verify", filepath.Join(dir, "missing.lock")); code == 0 {
		t.Error("adapters verify missing lockfile: code = 0, want nonzero")
	}
}

// makeHistoryRun builds a minimal recorded run for pipeline with one
// build step.
func makeHistoryRun(id, pipeline string, start time.Time, totalMS int64, status string) eusocia.RunDiagnostic {
	return eusocia.RunDiagnostic{
		RunID:            id,
		PipelineID:       pipeline,
		SourceDigest:     "sha256:source",
		SemanticPlanHash: "plan1234567890abcdef",
		ConfigVersion:    "1",
		Environment: eusocia.EnvironmentSnapshot{
			Target:         "eusocia-native",
			HostClass:      "local",
			OS:             "linux",
			Arch:           "amd64",
			CPUCount:       4,
			EusociaVersion: "0.1.0",
			Fingerprint:    "env-a",
		},
		StartedAt:       start.UTC().Format(time.RFC3339),
		FinishedAt:      start.UTC().Add(time.Duration(totalMS) * time.Millisecond).Format(time.RFC3339),
		TotalDurationMS: totalMS,
		Status:          status,
		Steps: []eusocia.StepDiagnostic{
			{NodeID: "build", Kind: "build", Attempt: 1, Status: "ok", DurationMS: totalMS / 10, CostMicrosUSD: 100},
		},
	}
}

func TestHistoryCompactAndSunsetEndToEnd(t *testing.T) {
	historyDir := t.TempDir()
	srcDir := t.TempDir()

	store, err := history.NewStore(historyDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	base := time.Now().Add(-72 * time.Hour).Truncate(time.Second)
	runs := []eusocia.RunDiagnostic{
		makeHistoryRun("run-1", "release", base, 100, "ok"),
		makeHistoryRun("run-2", "release", base.Add(time.Hour), 200, "ok"),
		makeHistoryRun("run-3", "release", base.Add(2*time.Hour), 300, "domain_failed"),
	}
	for _, r := range runs {
		if _, err := store.RecordRun(r); err != nil {
			t.Fatalf("RecordRun(%s): %v", r.RunID, err)
		}
	}

	// history (text): counts, breakdown, env, durations, steps.
	stdout, stderr, code := runCmd(t, "history", "--dir", historyDir, "--pipeline", "release")
	if code != 0 {
		t.Fatalf("history code = %d, want 0 (stderr: %s)", code, stderr)
	}
	for _, want := range []string{
		"Runs: 3",
		"Success: 2",
		"Domain failures: 1",
		"env-a",
		"p50=200ms",
		"p95=300ms",
		"build:",
		"Sunsets:",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("history output missing %q:\n%s", want, stdout)
		}
	}

	// history (json).
	stdout, stderr, code = runCmd(t, "history", "--dir", historyDir, "--pipeline", "release", "--format", "json")
	if code != 0 {
		t.Fatalf("history --format json code = %d, want 0 (stderr: %s)", code, stderr)
	}
	var histJSON struct {
		TotalRuns       int `json:"total_runs"`
		SuccessCount    int `json:"success_count"`
		DomainFailCount int `json:"domain_fail_count"`
	}
	if err := json.Unmarshal([]byte(stdout), &histJSON); err != nil {
		t.Fatalf("history --format json invalid JSON: %v\n%s", err, stdout)
	}
	if histJSON.TotalRuns != 3 || histJSON.SuccessCount != 2 || histJSON.DomainFailCount != 1 {
		t.Errorf("history json = %+v, want total 3 / success 2 / domain 1", histJSON)
	}

	// history compact: keep only the newest detailed run.
	stdout, stderr, code = runCmd(t, "history", "compact", "--dir", historyDir, "--pipeline", "release", "--keep-runs", "1")
	if code != 0 {
		t.Fatalf("history compact code = %d, want 0 (stderr: %s)", code, stderr)
	}
	for _, want := range []string{"RunsCompacted: 2", "RollupsUpdated: 1", "BytesReclaimed:"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("history compact output missing %q:\n%s", want, stdout)
		}
	}

	// Compaction preserves the total run count.
	stdout, _, code = runCmd(t, "history", "--dir", historyDir, "--pipeline", "release")
	if code != 0 {
		t.Fatalf("history after compact code = %d, want 0", code)
	}
	if !strings.Contains(stdout, "Runs: 3") {
		t.Errorf("history after compact missing %q:\n%s", "Runs: 3", stdout)
	}

	// sunset --prune-source retires the pipeline, folds the remaining
	// detailed run, and removes the source file.
	srcBytes, err := os.ReadFile(examplePath("ci.eus"))
	if err != nil {
		t.Fatalf("read ci.eus: %v", err)
	}
	srcPath := filepath.Join(srcDir, "old.eus")
	if err := os.WriteFile(srcPath, srcBytes, 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}
	sum := sha256.Sum256(srcBytes)
	wantDigest := "sha256:" + hex.EncodeToString(sum[:])

	stdout, stderr, code = runCmd(t,
		"sunset",
		"--dir", historyDir,
		"--pipeline", "release",
		"--reason", "Migrated to v2",
		"--replaced-by", "v2/release.eus",
		"--prune-source",
		srcPath,
	)
	if code != 0 {
		t.Fatalf("sunset code = %d, want 0 (stderr: %s stdout: %s)", code, stderr, stdout)
	}
	for _, want := range []string{wantDigest, "RunsFolded: 1", "BytesReclaimed:", "SourcePruned: true"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("sunset output missing %q:\n%s", want, stdout)
		}
	}
	if _, err := os.Stat(srcPath); !os.IsNotExist(err) {
		t.Errorf("sunset --prune-source left source file in place (stat err = %v)", err)
	}

	// History still reports all runs and now shows the sunset record.
	stdout, stderr, code = runCmd(t, "history", "--dir", historyDir, "--pipeline", "release")
	if code != 0 {
		t.Fatalf("history after sunset code = %d, want 0 (stderr: %s)", code, stderr)
	}
	for _, want := range []string{"Runs: 3", wantDigest, "Migrated to v2"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("history after sunset missing %q:\n%s", want, stdout)
		}
	}
}

func TestSunsetDerivesPipelineAndFallsBackToBasename(t *testing.T) {
	historyDir := t.TempDir()
	srcDir := t.TempDir()
	srcBytes, err := os.ReadFile(examplePath("sunset_example.eus"))
	if err != nil {
		t.Fatalf("read sunset_example.eus: %v", err)
	}
	// The sunset example has no named pipeline, so the pipeline ID
	// falls back to the file basename without extension.
	srcPath := filepath.Join(srcDir, "legacy.eus")
	if err := os.WriteFile(srcPath, srcBytes, 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}

	stdout, stderr, code := runCmd(t,
		"sunset",
		"--dir", historyDir,
		"--reason", "Superseded by v2 CI",
		"--archive-source", "compressed",
		srcPath,
	)
	if code != 0 {
		t.Fatalf("sunset (derived pipeline) code = %d, want 0 (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stdout, "Pipeline: legacy") {
		t.Errorf("sunset derived pipeline output %q does not contain %q", stdout, "Pipeline: legacy")
	}
	if !strings.Contains(stdout, "SourcePruned: false") {
		t.Errorf("sunset output %q does not contain %q", stdout, "SourcePruned: false")
	}
	if _, err := os.Stat(srcPath); err != nil {
		t.Errorf("sunset without --prune-source removed source: %v", err)
	}

	// Querying the derived pipeline shows the sunset record.
	stdout, stderr, code = runCmd(t, "history", "--dir", historyDir, "--pipeline", "legacy")
	if code != 0 {
		t.Fatalf("history legacy code = %d, want 0 (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stdout, "Superseded by v2 CI") {
		t.Errorf("history legacy output missing sunset reason:\n%s", stdout)
	}
}

func TestUsageAndUnknownCommands(t *testing.T) {
	if _, _, code := runCmd(t); code == 0 {
		t.Error("no args: code = 0, want nonzero")
	}
	if _, _, code := runCmd(t, "bogus"); code == 0 {
		t.Error("unknown command: code = 0, want nonzero")
	}
	stdout, _, code := runCmd(t, "--help")
	if code != 0 {
		t.Errorf("--help code = %d, want 0", code)
	}
	if !strings.Contains(stdout, "Usage:") {
		t.Errorf("--help output %q does not contain usage", stdout)
	}
	if _, _, code := runCmd(t, "check"); code == 0 {
		t.Error("check without file: code = 0, want nonzero")
	}
	if _, _, code := runCmd(t, "history", "compact", "--dir", t.TempDir()); code == 0 {
		t.Error("history compact without --pipeline: code = 0, want nonzero")
	}
	if _, _, code := runCmd(t, "sunset", examplePath("ci.eus")); code == 0 {
		t.Error("sunset without --reason: code = 0, want nonzero")
	}
}

func TestParseKeepFor(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"7d", 7 * 24 * time.Hour},
		{"1d", 24 * time.Hour},
		{"1.5d", 36 * time.Hour},
		{"168h", 168 * time.Hour},
		{"30m", 30 * time.Minute},
		{"0s", 0},
	}
	for _, tc := range cases {
		got, err := parseKeepFor(tc.in)
		if err != nil {
			t.Errorf("parseKeepFor(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("parseKeepFor(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
	for _, bad := range []string{"", "soon", "-1d", "-5h"} {
		if _, err := parseKeepFor(bad); err == nil {
			t.Errorf("parseKeepFor(%q): expected error, got none", bad)
		}
	}
}

func TestEmitGitHubActions(t *testing.T) {
	stdout, stderr, code := runCmd(t, "emit", "--target", "github-actions", examplePath("ci.eus"))
	if code != 0 {
		t.Fatalf("emit --target github-actions code = %d, want 0 (stderr: %s)", code, stderr)
	}
	for _, want := range []string{"name:", "jobs:", "steps:"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("GitHub Actions output missing %q:\n%s", want, stdout)
		}
	}
}

func TestRunExecutesAndRecordsHistoryAndHonorsSunset(t *testing.T) {
	workDir := t.TempDir()
	historyDir := filepath.Join(workDir, ".eusocia", "history")
	eusPath := filepath.Join(workDir, "hello.eus")
	src := `
pipeline "hello" {
  shell "greet" {
    command = "printf ok > out.txt"
  }
}
`
	if err := os.WriteFile(eusPath, []byte(src), 0o644); err != nil {
		t.Fatalf("write hello.eus: %v", err)
	}

	stdout, stderr, code := runCmd(t, "run", "--dir", workDir, "--history-dir", historyDir, "--format", "json", eusPath)
	if code != 0 {
		t.Fatalf("run code = %d, want 0 (stderr: %s stdout: %s)", code, stderr, stdout)
	}
	var receipt eusocia.Receipt
	if err := json.Unmarshal([]byte(stdout), &receipt); err != nil {
		t.Fatalf("unmarshal run receipt: %v\nstdout: %s", err, stdout)
	}
	if !receipt.Succeeded || receipt.RunID == "" {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}
	gotFile, err := os.ReadFile(filepath.Join(workDir, "out.txt"))
	if err != nil || string(gotFile) != "ok" {
		t.Fatalf("step output file = %q, %v; want %q", string(gotFile), err, "ok")
	}

	histOut, histErr, hcode := runCmd(t, "history", "--dir", historyDir, "--pipeline", "hello", "--format", "json")
	if hcode != 0 {
		t.Fatalf("history code = %d, want 0 (stderr: %s)", hcode, histErr)
	}
	var h historyJSONOutput
	if err := json.Unmarshal([]byte(histOut), &h); err != nil {
		t.Fatalf("unmarshal history: %v", err)
	}
	if h.TotalRuns != 1 || h.SuccessCount != 1 {
		t.Fatalf("history = %+v, want TotalRuns=1 SuccessCount=1", h)
	}

	// Sunset source blocks execution without --allow-sunset, succeeds with it.
	sunsetPath := filepath.Join(workDir, "retired.eus")
	sunsetSrc := `
lifecycle {
  status = "sunset"
  reason = "replaced"
}
pipeline "retired" {
  shell "noop" {
    command = "true"
  }
}
`
	if err := os.WriteFile(sunsetPath, []byte(sunsetSrc), 0o644); err != nil {
		t.Fatalf("write retired.eus: %v", err)
	}
	_, stderr, code = runCmd(t, "run", "--dir", workDir, "--history-dir", historyDir, sunsetPath)
	if code == 0 {
		t.Fatalf("expected run on sunset file without --allow-sunset to fail")
	}
	if !strings.Contains(stderr, "EUS1702") {
		t.Errorf("sunset failure stderr = %q, want EUS1702", stderr)
	}
	stdout, stderr, code = runCmd(t, "run", "--allow-sunset", "--dir", workDir, "--history-dir", historyDir, sunsetPath)
	if code != 0 {
		t.Fatalf("run --allow-sunset code = %d, want 0 (stderr: %s stdout: %s)", code, stderr, stdout)
	}
}

func TestCLIParamsAndHistoryVerbsAndCacheGC(t *testing.T) {
	workDir := t.TempDir()
	historyDir := filepath.Join(workDir, ".eusocia", "history")
	cacheDir := filepath.Join(workDir, ".eusocia", "cache")
	eusPath := filepath.Join(workDir, "verify.eus")
	src := `
param pkg: string = "./..."
param retries: int = 1
param verbose: bool = false
pipeline "verify" {
  shell "echo" {
    command = "printf ok > marker.txt"
  }
}
`
	if err := os.WriteFile(eusPath, []byte(src), 0o644); err != nil {
		t.Fatalf("write verify.eus: %v", err)
	}

	// Valid --param binding on check + run.
	_, stderr, code := runCmd(t, "check", "--param", "pkg=./pkg", "--param", "retries=3", "--param", "verbose=true", eusPath)
	if code != 0 {
		t.Fatalf("check --param code = %d (stderr: %s)", code, stderr)
	}
	// Duplicate --param is rejected.
	if _, _, code := runCmd(t, "check", "--param", "pkg=a", "--param", "pkg=b", eusPath); code == 0 {
		t.Fatal("duplicate --param: expected nonzero exit code")
	}

	// Run 1 with param set A.
	stdout, stderr, code := runCmd(t, "run", "--dir", workDir, "--history-dir", historyDir, "--cache-dir", cacheDir, "--param", "pkg=./a", "--format", "json", eusPath)
	if code != 0 {
		t.Fatalf("run 1 code = %d (stderr: %s stdout: %s)", code, stderr, stdout)
	}

	time.Sleep(15 * time.Millisecond)
	cutoff := time.Now().UTC().Format(time.RFC3339Nano)
	time.Sleep(15 * time.Millisecond)

	// Run 2 with --no-cache and different param set B.
	stdout, stderr, code = runCmd(t, "run", "--dir", workDir, "--history-dir", historyDir, "--cache-dir", cacheDir, "--no-cache", "--param", "pkg=./b", "--format", "json", eusPath)
	if code != 0 {
		t.Fatalf("run 2 code = %d (stderr: %s stdout: %s)", code, stderr, stdout)
	}

	// history at before Run 2 sees TotalRuns == 1.
	atOut, atErr, code := runCmd(t, "history", "at", "--dir", historyDir, "--pipeline", "verify", "--at", cutoff, "--format", "json")
	if code != 0 {
		t.Fatalf("history at code = %d (stderr: %s)", code, atErr)
	}
	var atRes historyJSONOutput
	if err := json.Unmarshal([]byte(atOut), &atRes); err != nil {
		t.Fatalf("unmarshal history at: %v\n%s", err, atOut)
	}
	if atRes.TotalRuns != 1 {
		t.Fatalf("history at TotalRuns = %d, want 1", atRes.TotalRuns)
	}

	// history search + flush + recall.
	store, err := history.NewStore(historyDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	_, err = store.RecordResolution(history.ResolutionRecord{
		PipelineID:  "verify",
		Diagnostic:  "WAL writer revision mismatch",
		FixCommit:   "cafebabe",
		Explanation: "Publish revision after WAL commit",
	})
	if err != nil {
		t.Fatalf("RecordResolution: %v", err)
	}
	if _, stderr, code := runCmd(t, "history", "flush", "--dir", historyDir); code != 0 {
		t.Fatalf("history flush code = %d (stderr: %s)", code, stderr)
	}
	searchOut, searchErr, code := runCmd(t, "history", "search", "--dir", historyDir, "--pipeline", "verify", "--format", "json", "verify")
	if code != 0 {
		t.Fatalf("history search code = %d (stderr: %s)", code, searchErr)
	}
	var hits []history.SearchHit
	if err := json.Unmarshal([]byte(searchOut), &hits); err != nil || len(hits) == 0 {
		t.Fatalf("history search = (%v, %+v), want non-empty hits", err, hits)
	}
	recallOut, recallErr, code := runCmd(t, "history", "recall", "--dir", historyDir, "--pipeline", "verify", "--format", "json", "WAL writer revision")
	if code != 0 {
		t.Fatalf("history recall code = %d (stderr: %s)", code, recallErr)
	}
	var recs []history.ResolutionRecord
	if err := json.Unmarshal([]byte(recallOut), &recs); err != nil || len(recs) == 0 || recs[0].FixCommit != "cafebabe" {
		t.Fatalf("history recall = (%v, %+v), want FixCommit cafebabe", err, recs)
	}

	// Seed JSON backend history compare check.
	jsonHistDir := filepath.Join(workDir, ".eusocia", "json-hist")
	jStore, err := history.NewStoreWithBackend(jsonHistDir, history.BackendJSON)
	if err != nil {
		t.Fatalf("NewStoreWithBackend json: %v", err)
	}
	if _, err := jStore.RecordRun(eusocia.RunDiagnostic{PipelineID: "verify", ConfigVersion: "v1", Status: "ok", TotalDurationMS: 50}); err != nil {
		t.Fatal(err)
	}
	if _, err := jStore.RecordRun(eusocia.RunDiagnostic{PipelineID: "verify", ConfigVersion: "v2", Status: "ok", TotalDurationMS: 100}); err != nil {
		t.Fatal(err)
	}
	cmpOut, cmpErr, code := runCmd(t, "history", "compare", "--dir", jsonHistDir, "--backend", "json", "--pipeline", "verify", "--from-plan", "v1", "--to-plan", "v2", "--format", "json")
	if code != 0 {
		t.Fatalf("history compare code = %d (stderr: %s)", code, cmpErr)
	}
	var cmpRep history.CompareReport
	if err := json.Unmarshal([]byte(cmpOut), &cmpRep); err != nil {
		t.Fatalf("unmarshal compare: %v\n%s", err, cmpOut)
	}
	if cmpRep.From.Runs != 1 || cmpRep.To.Runs != 1 || cmpRep.P50DeltaPct != 100 {
		t.Fatalf("unexpected CompareReport: %+v", cmpRep)
	}

	// cache gc
	gcOut, gcErr, code := runCmd(t, "cache", "gc", "--dir", cacheDir, "--max-age", "0s")
	if code != 0 || !strings.Contains(gcOut, "ActionsRemoved:") {
		t.Fatalf("cache gc code=%d out=%q err=%q", code, gcOut, gcErr)
	}
}

func TestCLIDurableRunRunsApproveSignalResume(t *testing.T) {
	workDir := t.TempDir()
	runsDir := filepath.Join(workDir, ".eusocia", "runs")
	historyDir := filepath.Join(workDir, ".eusocia", "history")
	counterFile := filepath.Join(workDir, "prep.count")
	eusPath := filepath.Join(workDir, "ship.eus")
	src := `
pipeline "ship" {
  shell "prep" {
    command = "printf x >> prep.count && echo ready"
  }
  approve "gate" {
    after prep
    message = "Ship release?"
  }
  pause "wait_sig" {
    after gate
    signal = "go"
  }
  shell "deploy" {
    after wait_sig
    env = { WHO = gate.decided_by, PAY = wait_sig.payload }
    command = "printf 'shipped:%s:%s' \"$WHO\" \"$PAY\" > shipped.txt"
  }
}
`
	if err := os.WriteFile(eusPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	out1, err1, code1 := runCmd(t, "run", "--dir", workDir, "--runs-dir", runsDir, "--history-dir", historyDir, "--format", "json", eusPath)
	if code1 != 0 {
		t.Fatalf("run 1 code=%d stderr=%s stdout=%s", code1, err1, out1)
	}
	var r1 eusocia.Receipt
	if err := json.Unmarshal([]byte(out1), &r1); err != nil || r1.Status != "waiting" || r1.RunID == "" {
		t.Fatalf("run 1 receipt = (%+v, %v)", r1, err)
	}

	runsOut, runsErr, codeRuns := runCmd(t, "runs", "--runs-dir", runsDir, "--status", "waiting", "--format", "json")
	if codeRuns != 0 || !strings.Contains(runsOut, r1.RunID) {
		t.Fatalf("runs code=%d out=%s err=%s", codeRuns, runsOut, runsErr)
	}

	if _, errApp, codeApp := runCmd(t, "approve", "--runs-dir", runsDir, "--by", "alice", "--reason", "green", r1.RunID); codeApp != 0 {
		t.Fatalf("approve code=%d err=%s", codeApp, errApp)
	}

	out2, err2, code2 := runCmd(t, "resume", "--dir", workDir, "--runs-dir", runsDir, "--history-dir", historyDir, "--format", "json", r1.RunID, eusPath)
	if code2 != 0 {
		t.Fatalf("resume 1 code=%d stderr=%s stdout=%s", code2, err2, out2)
	}
	var r2 eusocia.Receipt
	if err := json.Unmarshal([]byte(out2), &r2); err != nil || r2.Status != "waiting" || r2.WaitSignal != "go" {
		t.Fatalf("resume 1 receipt = (%+v, %v)", r2, err)
	}

	if _, errSig, codeSig := runCmd(t, "signal", "--runs-dir", runsDir, "--payload", "v0.4", r1.RunID, "go"); codeSig != 0 {
		t.Fatalf("signal code=%d err=%s", codeSig, errSig)
	}

	out3, err3, code3 := runCmd(t, "resume", "--dir", workDir, "--runs-dir", runsDir, "--history-dir", historyDir, "--format", "json", r1.RunID, eusPath)
	if code3 != 0 {
		t.Fatalf("resume 2 code=%d stderr=%s stdout=%s", code3, err3, out3)
	}
	var r3 eusocia.Receipt
	if err := json.Unmarshal([]byte(out3), &r3); err != nil || !r3.Succeeded || r3.Status != "ok" {
		t.Fatalf("resume 2 receipt = (%+v, %v)", r3, err)
	}

	cnt, _ := os.ReadFile(counterFile)
	if string(cnt) != "x" {
		t.Fatalf("prep step re-executed! count=%q want \"x\"", string(cnt))
	}
	shipped, _ := os.ReadFile(filepath.Join(workDir, "shipped.txt"))
	if string(shipped) != "shipped:alice:v0.4" {
		t.Fatalf("shipped.txt = %q, want shipped:alice:v0.4", string(shipped))
	}
}

func startWaitingApproveRunForCLI(t *testing.T) (string, string, string, string, string) {
	t.Helper()
	workDir := t.TempDir()
	runsDir := filepath.Join(workDir, ".eusocia", "runs")
	historyDir := filepath.Join(workDir, ".eusocia", "history")
	eusPath := filepath.Join(workDir, "ship.eus")
	src := `
pipeline "ship" {
  shell "prep" {
    command = "printf x >> prep.count && echo ready"
  }
  approve "gate" {
    after prep
    message = "Ship release?"
  }
}
`
	if err := os.WriteFile(eusPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := runCmd(t, "run", "--dir", workDir, "--runs-dir", runsDir, "--history-dir", historyDir, "--format", "json", eusPath)
	if code != 0 {
		t.Fatalf("run code=%d stderr=%s stdout=%s", code, errOut, out)
	}
	var r eusocia.Receipt
	if err := json.Unmarshal([]byte(out), &r); err != nil || r.Status != "waiting" || r.RunID == "" {
		t.Fatalf("run receipt = (%+v, %v)", r, err)
	}
	return r.RunID, runsDir, historyDir, workDir, eusPath
}

func TestCLIPauseStopCancelAndStatus(t *testing.T) {
	runID, runsDir, _, _, _ := startWaitingApproveRunForCLI(t)
	out, errOut, code := runCmd(t, "status", "--runs-dir", runsDir, runID)
	if code != 0 || !strings.Contains(out, runID) || !strings.Contains(out, "Pipeline: ship") || !strings.Contains(out, "Status:") {
		t.Fatalf("status code=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = runCmd(t, "status", "--runs-dir", runsDir, "--events", "--format", "json", runID)
	if code != 0 || !strings.Contains(out, "\"events\"") || !strings.Contains(out, runID) {
		t.Fatalf("status --events code=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = runCmd(t, "pause", "--runs-dir", runsDir, "--reason", "hold", "--format", "json", runID)
	if code != 0 || !strings.Contains(out, "\"pause_requested\": true") || !strings.Contains(out, "hold") {
		t.Fatalf("pause code=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = runCmd(t, "status", "--runs-dir", runsDir, "--format", "json", runID)
	if code != 0 || !strings.Contains(out, "\"pause_requested\": true") {
		t.Fatalf("status after pause code=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = runCmd(t, "stop", "--runs-dir", runsDir, "--reason", "abort", "--format", "json", runID)
	if code != 0 || !strings.Contains(out, "\"cancel_requested\": true") || !strings.Contains(out, "abort") {
		t.Fatalf("stop code=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = runCmd(t, "status", "--runs-dir", runsDir, runID)
	if code != 0 || !strings.Contains(out, "CancelRequested: true") {
		t.Fatalf("status after stop code=%d out=%s err=%s", code, out, errOut)
	}
	runID2, runsDir2, _, _, _ := startWaitingApproveRunForCLI(t)
	out, errOut, code = runCmd(t, "cancel", "--runs-dir", runsDir2, "--reason", "halt", "--format", "json", runID2)
	if code != 0 || !strings.Contains(out, "\"cancel_requested\": true") || !strings.Contains(out, "halt") {
		t.Fatalf("cancel alias code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestCLIResumeWithoutFileOrParam(t *testing.T) {
	runID, runsDir, historyDir, workDir, _ := startWaitingApproveRunForCLI(t)
	if _, errOut, code := runCmd(t, "approve", "--runs-dir", runsDir, "--by", "alice", "--reason", "green", runID); code != 0 {
		t.Fatalf("approve code=%d err=%s", code, errOut)
	}
	out, errOut, code := runCmd(t, "resume", "--dir", workDir, "--runs-dir", runsDir, "--history-dir", historyDir, "--format", "json", runID)
	if code != 0 {
		t.Fatalf("resume without file code=%d stderr=%s stdout=%s", code, errOut, out)
	}
	var r eusocia.Receipt
	if err := json.Unmarshal([]byte(out), &r); err != nil || !r.Succeeded || r.Status != "ok" {
		t.Fatalf("resume without file receipt = (%+v, %v)", r, err)
	}
	cnt, _ := os.ReadFile(filepath.Join(workDir, "prep.count"))
	if string(cnt) != "x" {
		t.Fatalf("prep step re-executed! count=%q want \"x\"", string(cnt))
	}
}

func TestStarterAndRelease(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, arg := range []string{"--version", "version", "-v"} {
		if out, errOut, code := runCmd(t, arg); code != 0 || out != "eusocia v"+eusocia.Version+"\n" || errOut != "" {
			t.Fatalf("%s: %d %s %s", arg, code, out, errOut)
		}
	}
	if v := history.CaptureEnvironment(dir, "local-shell", nil).EusociaVersion; v != eusocia.Version {
		t.Errorf("history reports %q, want %q", v, eusocia.Version)
	}
	for _, args := range [][]string{
		{"init"}, {"fmt", "--check", "pipeline.eus"}, {"check", "pipeline.eus"},
		{"explain", "pipeline.eus"}, {"run", "--backend", "json", "--param", "limit=2m1.5s", "pipeline.eus"},
	} {
		if out, errOut, code := runCmd(t, args...); code != 0 {
			t.Fatalf("%v: %d %s %s", args, code, out, errOut)
		}
	}
	if out, errOut, code := runCmd(t, "check", "--param", "limit=forever", "pipeline.eus"); code == 0 || !strings.Contains(out, "EUS1201") {
		t.Fatalf("invalid duration: %d %s %s", code, out, errOut)
	}
	if err := os.WriteFile("mine.eus", []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, code := runCmd(t, "init", "mine.eus"); code == 0 {
		t.Error("init accepted existing file")
	}
	if b, err := os.ReadFile("mine.eus"); err != nil || string(b) != "keep" {
		t.Fatalf("init changed existing workflow: %q %v", b, err)
	}
}
