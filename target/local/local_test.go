package local

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/history"
)

// --- small IR builders -----------------------------------------------------

func litStr(s string) eusocia.Expr {
	v := eusocia.Value{Kind: eusocia.ValueString, String: s}
	return eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &v}
}

func litCmd(s string) eusocia.Expr {
	v := eusocia.Value{Kind: eusocia.ValueCommand, Command: s}
	return eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &v}
}

func litBool(b bool) eusocia.Expr {
	v := eusocia.Value{Kind: eusocia.ValueBool, Bool: b}
	return eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &v}
}

func litStrList(items []string) eusocia.Expr {
	vals := make([]eusocia.Value, len(items))
	for i, s := range items {
		vals[i] = eusocia.Value{Kind: eusocia.ValueString, String: s}
	}
	v := eusocia.Value{Kind: eusocia.ValueList, List: vals}
	return eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &v}
}

func secretRef(name string) eusocia.Expr {
	v := eusocia.Value{Kind: eusocia.ValueSecretRef, SecretRef: name}
	return eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &v}
}

func envRef(name string) eusocia.Expr {
	v := eusocia.Value{Kind: eusocia.ValueEnvRef, EnvRef: name}
	return eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &v}
}

func recordExpr(fields map[string]eusocia.Expr) eusocia.Expr {
	return eusocia.Expr{Kind: eusocia.ExprRecord, Record: fields}
}

func mkAttr(name string, expr eusocia.Expr) eusocia.Attribute {
	return eusocia.Attribute{Name: name, Value: expr}
}

func mkNode(id, kind string, cfg []eusocia.Attribute, controls eusocia.Controls) eusocia.Node {
	return eusocia.Node{
		ID:       id,
		Kind:     eusocia.KindRef{Dialect: "core", Name: kind},
		Config:   cfg,
		Controls: controls,
	}
}

func shellNode(id, command string) eusocia.Node {
	return mkNode(id, "shell", []eusocia.Attribute{mkAttr("command", litCmd(command))}, eusocia.Controls{})
}

func requiresEdge(from, to string) eusocia.Edge {
	return eusocia.Edge{
		From: eusocia.Endpoint{Node: from},
		To:   eusocia.Endpoint{Node: to},
		Kind: eusocia.EdgeRequiresSuccess,
	}
}

func testRuntime(workDir, historyDir string, secrets map[string]string) eusocia.Runtime {
	return eusocia.Runtime{
		WorkDir:    workDir,
		HistoryDir: historyDir,
		Env:        os.Getenv,
		Secrets: func(_ context.Context, name string) (string, error) {
			if v, ok := secrets[name]; ok {
				return v, nil
			}
			return "", fmt.Errorf("unknown secret %q", name)
		},
	}
}

func lowerOrFail(t *testing.T, ir *eusocia.IR) eusocia.Plan {
	t.Helper()
	plan, diags := NewTarget().Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(diags) {
		t.Fatalf("Lower diags: %v", diags)
	}
	if plan == nil {
		t.Fatal("Lower returned nil plan")
	}
	return plan
}

func stepsByNode(diag *eusocia.RunDiagnostic) map[string][]eusocia.StepDiagnostic {
	out := make(map[string][]eusocia.StepDiagnostic)
	if diag == nil {
		return out
	}
	for _, s := range diag.Steps {
		out[s.NodeID] = append(out[s.NodeID], s)
	}
	return out
}

func baseIR(root eusocia.Region) *eusocia.IR {
	return &eusocia.IR{
		Version:  eusocia.IRVersion,
		Root:     root,
		Metadata: eusocia.Metadata{Name: "test-pipeline"},
	}
}

// --- tests -------------------------------------------------------------------

func TestLinearExecShellVerifyGate(t *testing.T) {
	workDir := t.TempDir()
	historyDir := filepath.Join(t.TempDir(), "history")

	build := mkNode("build", "exec", []eusocia.Attribute{
		mkAttr("argv", litStrList([]string{"printf", "hello;world"})),
	}, eusocia.Controls{})
	shell := shellNode("shell", "printf shell-ok > shell.txt && sleep 0.02")
	verify := mkNode("verify", "verify", []eusocia.Attribute{
		mkAttr("command", litCmd("test -s shell.txt")),
	}, eusocia.Controls{})
	gate := mkNode("gate", "gate", []eusocia.Attribute{
		mkAttr("require", litStrList([]string{"verify"})),
		mkAttr("command", litCmd("test -f shell.txt")),
	}, eusocia.Controls{})

	ir := baseIR(eusocia.Region{
		ID:    "root",
		Kind:  eusocia.RegionGraph,
		Nodes: []eusocia.Node{build, shell, verify, gate},
		Edges: []eusocia.Edge{
			requiresEdge("build", "shell"),
			requiresEdge("shell", "verify"),
			requiresEdge("verify", "gate"),
		},
	})
	plan := lowerOrFail(t, ir)
	executor := NewExecutor(LocalOptions{
		PipelineID:     "linear-pipeline",
		SourcePath:     "linear.eus",
		EusociaVersion: "test-version",
		AllowSunset:    false,
	})
	rt := testRuntime(workDir, historyDir, nil)

	var first, second eusocia.Receipt
	for i := 0; i < 2; i++ {
		receipt, err := executor.Execute(context.Background(), plan, rt)
		if err != nil {
			t.Fatalf("run %d: Execute err = %v", i+1, err)
		}
		if !receipt.Succeeded {
			t.Fatalf("run %d: Succeeded = false, diag status %q", i+1, receipt.Diagnostic.Status)
		}
		if receipt.Diagnostic == nil {
			t.Fatalf("run %d: nil diagnostic", i+1)
		}
		if i == 0 {
			first = receipt
		} else {
			second = receipt
		}
	}
	if first.Diagnostic.RunNumber != 1 {
		t.Errorf("first RunNumber = %d, want 1", first.Diagnostic.RunNumber)
	}
	if second.Diagnostic.RunNumber != 2 {
		t.Errorf("second RunNumber = %d, want 2", second.Diagnostic.RunNumber)
	}
	if len(first.Diagnostic.Steps) != 4 {
		t.Fatalf("first run steps = %d, want 4: %+v", len(first.Diagnostic.Steps), first.Diagnostic.Steps)
	}
	for _, step := range first.Diagnostic.Steps {
		if step.Status != "ok" {
			t.Errorf("step %s status = %q, want ok", step.NodeID, step.Status)
		}
		if step.StartedAt == "" || step.FinishedAt == "" {
			t.Errorf("step %s missing timings: %+v", step.NodeID, step)
		}
		if step.DurationMS < 0 {
			t.Errorf("step %s DurationMS = %d, want >= 0", step.NodeID, step.DurationMS)
		}
	}
	if got := stepsByNode(first.Diagnostic)["shell"][0].DurationMS; got <= 0 {
		t.Errorf("shell step DurationMS = %d, want > 0 for a 20ms sleep", got)
	}
	fp1 := first.Diagnostic.Environment.Fingerprint
	fp2 := second.Diagnostic.Environment.Fingerprint
	if fp1 == "" {
		t.Error("first environment fingerprint is empty")
	}
	if fp1 != fp2 {
		t.Errorf("fingerprints differ across runs: %q vs %q", fp1, fp2)
	}
	if got := first.Outputs["build.stdout"]; got.String != "hello;world" {
		t.Errorf("build.stdout = %q, want %q (exec argv must not go through a shell)", got.String, "hello;world")
	}
	if got := first.Outputs["gate.ok"]; got.Kind != eusocia.ValueBool || !got.Bool {
		t.Errorf("gate.ok = %+v, want bool true", got)
	}
	data, err := os.ReadFile(filepath.Join(workDir, "shell.txt"))
	if err != nil {
		t.Fatalf("read shell.txt: %v", err)
	}
	if string(data) != "shell-ok" {
		t.Errorf("shell.txt = %q, want shell-ok", data)
	}

	store, err := history.NewStore(historyDir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := store.Query(history.QueryFilter{PipelineID: "linear-pipeline"})
	if err != nil {
		t.Fatal(err)
	}
	if res.TotalRuns != 2 {
		t.Errorf("stored TotalRuns = %d, want 2", res.TotalRuns)
	}
	if len(res.DetailedRuns) != 2 {
		t.Errorf("stored DetailedRuns = %d, want 2", len(res.DetailedRuns))
	}
}

func TestParallelSiblingsRunConcurrently(t *testing.T) {
	workDir := t.TempDir()
	historyDir := filepath.Join(t.TempDir(), "history")

	// Each node announces itself, then waits for the other node's
	// announcement. Sequential execution would time out the wait and
	// fail; concurrent execution passes quickly.
	a := shellNode("a", "printf a > a.start; i=0; while [ ! -f b.start ] && [ $i -lt 100 ]; do i=$((i+1)); sleep 0.05; done; test -f b.start && printf done > a.done")
	b := shellNode("b", "printf b > b.start; i=0; while [ ! -f a.start ] && [ $i -lt 100 ]; do i=$((i+1)); sleep 0.05; done; test -f a.start && printf done > b.done")

	ir := baseIR(eusocia.Region{
		ID:   "root",
		Kind: eusocia.RegionGraph,
		Children: []eusocia.Region{{
			ID:    "par",
			Kind:  eusocia.RegionParallel,
			Nodes: []eusocia.Node{a, b},
		}},
	})
	plan := lowerOrFail(t, ir)
	executor := NewExecutor(LocalOptions{PipelineID: "parallel-pipeline"})

	start := time.Now()
	receipt, err := executor.Execute(context.Background(), plan, testRuntime(workDir, historyDir, nil))
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Execute err = %v", err)
	}
	if !receipt.Succeeded {
		t.Fatalf("parallel run failed, status %q steps %+v", receipt.Diagnostic.Status, receipt.Diagnostic.Steps)
	}
	if elapsed > 4*time.Second {
		t.Errorf("parallel run took %s; siblings did not appear to run concurrently", elapsed)
	}
	for _, f := range []string{"a.done", "b.done"} {
		if _, err := os.Stat(filepath.Join(workDir, f)); err != nil {
			t.Errorf("expected %s: %v", f, err)
		}
	}
}

func TestRetryRecoversWithBackoff(t *testing.T) {
	workDir := t.TempDir()
	historyDir := filepath.Join(t.TempDir(), "history")

	node := mkNode("flaky", "shell", []eusocia.Attribute{
		mkAttr("command", litCmd(`c=$(cat count.txt 2>/dev/null || echo 0); c=$((c+1)); printf %s "$c" > count.txt; test "$c" -ge 2`)),
	}, eusocia.Controls{
		Retry: &eusocia.RetryPolicy{AdditionalAttempts: 1, InitialBackoff: 10 * time.Millisecond},
	})
	ir := baseIR(eusocia.Region{ID: "root", Kind: eusocia.RegionGraph, Nodes: []eusocia.Node{node}})
	plan := lowerOrFail(t, ir)
	executor := NewExecutor(LocalOptions{PipelineID: "retry-pipeline"})

	receipt, err := executor.Execute(context.Background(), plan, testRuntime(workDir, historyDir, nil))
	if err != nil {
		t.Fatalf("Execute err = %v", err)
	}
	if !receipt.Succeeded {
		t.Fatalf("retry run failed, steps %+v", receipt.Diagnostic.Steps)
	}
	data, err := os.ReadFile(filepath.Join(workDir, "count.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "2" {
		t.Errorf("count.txt = %q, want 2 (one failed attempt + one retry)", data)
	}
	steps := stepsByNode(receipt.Diagnostic)["flaky"]
	if len(steps) != 2 {
		t.Fatalf("flaky steps = %d, want 2 attempts: %+v", len(steps), steps)
	}
	if steps[0].Attempt != 1 || steps[0].Status != "domain_failed" {
		t.Errorf("first attempt = %+v, want attempt 1 domain_failed", steps[0])
	}
	if steps[1].Attempt != 2 || steps[1].Status != "ok" {
		t.Errorf("second attempt = %+v, want attempt 2 ok", steps[1])
	}
}

func TestVerifyFailureFailsGate(t *testing.T) {
	workDir := t.TempDir()
	historyDir := filepath.Join(t.TempDir(), "history")

	verify := mkNode("verify", "verify", []eusocia.Attribute{
		mkAttr("command", litCmd("false")),
	}, eusocia.Controls{})
	gate := mkNode("gate", "gate", []eusocia.Attribute{
		mkAttr("require", litStrList([]string{"verify"})),
	}, eusocia.Controls{})
	ir := baseIR(eusocia.Region{
		ID:    "root",
		Kind:  eusocia.RegionGraph,
		Nodes: []eusocia.Node{verify, gate},
		Edges: []eusocia.Edge{requiresEdge("verify", "gate")},
	})
	plan := lowerOrFail(t, ir)
	executor := NewExecutor(LocalOptions{PipelineID: "verify-fail-pipeline"})

	receipt, err := executor.Execute(context.Background(), plan, testRuntime(workDir, historyDir, nil))
	if err != nil {
		t.Fatalf("domain failure should be reported in the receipt, got err = %v", err)
	}
	if receipt.Succeeded {
		t.Fatal("Succeeded = true, want false when verify fails")
	}
	if receipt.Diagnostic == nil || receipt.Diagnostic.Status != "domain_failed" {
		t.Fatalf("run status = %+v, want domain_failed", receipt.Diagnostic)
	}
	steps := stepsByNode(receipt.Diagnostic)
	if len(steps["verify"]) != 1 || steps["verify"][0].Status != "domain_failed" {
		t.Errorf("verify steps = %+v, want one domain_failed step", steps["verify"])
	}
	if len(steps["gate"]) != 1 || steps["gate"][0].Status != "domain_failed" {
		t.Errorf("gate steps = %+v, want one domain_failed step", steps["gate"])
	}
	if got := receipt.Outputs["verify.ok"]; got.Kind != eusocia.ValueBool || got.Bool {
		t.Errorf("verify.ok = %+v, want bool false", got)
	}
	if got := receipt.Outputs["gate.ok"]; got.Kind != eusocia.ValueBool || got.Bool {
		t.Errorf("gate.ok = %+v, want bool false", got)
	}
}

func TestAutoCompactionAcrossRuns(t *testing.T) {
	workDir := t.TempDir()
	historyDir := filepath.Join(t.TempDir(), "history")

	ir := baseIR(eusocia.Region{
		ID:    "root",
		Kind:  eusocia.RegionGraph,
		Nodes: []eusocia.Node{shellNode("only", "true")},
	})
	ir.Lifecycle = &eusocia.LifecycleConfig{
		Version:   "v1",
		Status:    eusocia.LifecycleActive,
		Retention: &eusocia.RetentionPolicy{KeepDetailedRuns: 1},
	}
	plan := lowerOrFail(t, ir)
	executor := NewExecutor(LocalOptions{PipelineID: "compact-pipeline"})
	rt := testRuntime(workDir, historyDir, nil)

	for i := 1; i <= 3; i++ {
		receipt, err := executor.Execute(context.Background(), plan, rt)
		if err != nil {
			t.Fatalf("run %d err = %v", i, err)
		}
		if !receipt.Succeeded {
			t.Fatalf("run %d failed: %+v", i, receipt.Diagnostic.Steps)
		}
		if receipt.Diagnostic.RunNumber != uint64(i) {
			t.Errorf("run %d: RunNumber = %d", i, receipt.Diagnostic.RunNumber)
		}
	}

	store, err := history.NewStore(historyDir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := store.Query(history.QueryFilter{PipelineID: "compact-pipeline"})
	if err != nil {
		t.Fatal(err)
	}
	if res.TotalRuns != 3 {
		t.Errorf("TotalRuns = %d, want 3 (detailed + rollups)", res.TotalRuns)
	}
	if len(res.DetailedRuns) != 1 {
		t.Fatalf("DetailedRuns = %d, want 1 after compaction with KeepDetailedRuns=1", len(res.DetailedRuns))
	}
	if res.DetailedRuns[0].RunNumber != 3 {
		t.Errorf("kept detailed RunNumber = %d, want 3", res.DetailedRuns[0].RunNumber)
	}
	if len(res.Rollups) != 1 {
		t.Fatalf("Rollups = %d, want 1: %+v", len(res.Rollups), res.Rollups)
	}
	if res.Rollups[0].RunCount != 2 {
		t.Errorf("rollup RunCount = %d, want 2 folded runs", res.Rollups[0].RunCount)
	}
}

func TestSunsetGateEUS1702(t *testing.T) {
	target := NewTarget()
	if target.ID() != "local-shell" {
		t.Errorf("ID() = %q, want local-shell", target.ID())
	}

	diags := target.Validate(nil, eusocia.CheckOptions{})
	found1301 := false
	for _, d := range diags {
		if d.Code == "EUS1301" && d.Severity == eusocia.SeverityError {
			found1301 = true
		}
	}
	if !found1301 {
		t.Errorf("nil IR diags = %v, want EUS1301 error", diags)
	}

	ir := baseIR(eusocia.Region{
		ID:    "root",
		Kind:  eusocia.RegionGraph,
		Nodes: []eusocia.Node{shellNode("only", "true")},
	})
	ir.Lifecycle = &eusocia.LifecycleConfig{Version: "v1", Status: eusocia.LifecycleSunset}

	diags = target.Validate(ir, eusocia.CheckOptions{AllowSunset: false})
	found1702 := false
	for _, d := range diags {
		if d.Code == "EUS1702" {
			found1702 = true
			if d.Severity != eusocia.SeverityError {
				t.Errorf("EUS1702 severity = %q, want error", d.Severity)
			}
		}
	}
	if !found1702 {
		t.Errorf("sunset diags = %v, want EUS1702", diags)
	}

	diags = target.Validate(ir, eusocia.CheckOptions{AllowSunset: true})
	for _, d := range diags {
		if d.Code == "EUS1702" {
			t.Errorf("EUS1702 present despite AllowSunset=true: %v", diags)
		}
	}

	// The executor applies the same gate via LocalOptions.AllowSunset.
	plan := lowerOrFail(t, ir)
	workDir := t.TempDir()
	historyDir := filepath.Join(t.TempDir(), "history")
	rt := testRuntime(workDir, historyDir, nil)

	receipt, err := NewExecutor(LocalOptions{PipelineID: "sunset-pipeline"}).Execute(context.Background(), plan, rt)
	if err == nil || !strings.Contains(err.Error(), "EUS1702") {
		t.Fatalf("sunset Execute err = %v, want EUS1702", err)
	}
	if receipt.Succeeded {
		t.Error("sunset Execute succeeded without AllowSunset")
	}

	receipt, err = NewExecutor(LocalOptions{PipelineID: "sunset-pipeline", AllowSunset: true}).Execute(context.Background(), plan, rt)
	if err != nil {
		t.Fatalf("sunset Execute with AllowSunset err = %v", err)
	}
	if !receipt.Succeeded {
		t.Error("sunset Execute with AllowSunset did not succeed")
	}
}

func TestNodeScopedSecretsAndEnv(t *testing.T) {
	workDir := t.TempDir()
	historyDir := filepath.Join(t.TempDir(), "history")
	t.Setenv("TOKEN", "")

	a := mkNode("a", "shell", []eusocia.Attribute{
		mkAttr("command", litCmd(`test "$TOKEN" = "s3cr3t" && test "$HOSTVAL" = "hv-1" && printf %s "$TOKEN" > tok.txt`)),
		mkAttr("env", recordExpr(map[string]eusocia.Expr{
			"TOKEN":   secretRef("tok"),
			"HOSTVAL": envRef("MY_HOST_VAL"),
		})),
	}, eusocia.Controls{})
	b := shellNode("b", `test -z "$TOKEN" && printf b-ok > b.txt`)

	ir := baseIR(eusocia.Region{
		ID:    "root",
		Kind:  eusocia.RegionGraph,
		Nodes: []eusocia.Node{a, b},
		Edges: []eusocia.Edge{requiresEdge("a", "b")},
	})
	plan := lowerOrFail(t, ir)
	rt := testRuntime(workDir, historyDir, map[string]string{"tok": "s3cr3t"})
	baseEnv := rt.Env
	rt.Env = func(name string) string {
		if name == "MY_HOST_VAL" {
			return "hv-1"
		}
		return baseEnv(name)
	}
	executor := NewExecutor(LocalOptions{PipelineID: "secret-pipeline"})

	receipt, err := executor.Execute(context.Background(), plan, rt)
	if err != nil {
		t.Fatalf("Execute err = %v", err)
	}
	if !receipt.Succeeded {
		t.Fatalf("secret-scoped run failed, steps %+v", receipt.Diagnostic.Steps)
	}
	data, err := os.ReadFile(filepath.Join(workDir, "tok.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "s3cr3t" {
		t.Errorf("tok.txt = %q, want the node-scoped secret value", data)
	}
	if got := os.Getenv("TOKEN"); got != "" {
		t.Errorf("global TOKEN mutated to %q; secrets must stay node-scoped", got)
	}
}

func TestWhenFalseSkipsNode(t *testing.T) {
	workDir := t.TempDir()
	historyDir := filepath.Join(t.TempDir(), "history")

	skipped := mkNode("skipme", "shell", []eusocia.Attribute{
		mkAttr("command", litCmd("printf x > skipped.txt")),
		mkAttr("when", litBool(false)),
	}, eusocia.Controls{})
	after := shellNode("after", "printf y > after.txt")

	ir := baseIR(eusocia.Region{
		ID:    "root",
		Kind:  eusocia.RegionGraph,
		Nodes: []eusocia.Node{skipped, after},
		Edges: []eusocia.Edge{requiresEdge("skipme", "after")},
	})
	plan := lowerOrFail(t, ir)
	executor := NewExecutor(LocalOptions{PipelineID: "when-pipeline"})

	receipt, err := executor.Execute(context.Background(), plan, testRuntime(workDir, historyDir, nil))
	if err != nil {
		t.Fatalf("Execute err = %v", err)
	}
	if !receipt.Succeeded {
		t.Fatalf("when run failed, steps %+v", receipt.Diagnostic.Steps)
	}
	if _, err := os.Stat(filepath.Join(workDir, "skipped.txt")); !os.IsNotExist(err) {
		t.Errorf("skipped.txt exists (err=%v); when:false node must not run", err)
	}
	if _, err := os.Stat(filepath.Join(workDir, "after.txt")); err != nil {
		t.Errorf("after.txt missing: %v; downstream node should still run", err)
	}
	steps := stepsByNode(receipt.Diagnostic)
	if len(steps["skipme"]) != 1 || steps["skipme"][0].Status != "skipped" {
		t.Errorf("skipme steps = %+v, want one skipped step", steps["skipme"])
	}
}

func TestBlockedDependencies(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first eusocia.Node
	}{
		{"failure", shellNode("first", "exit 1")},
		{"skipped approval", mkNode("first", "approve", []eusocia.Attribute{mkAttr("when", litBool(false))}, eusocia.Controls{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			plan := lowerOrFail(t, baseIR(eusocia.Region{
				ID: "root", Kind: eusocia.RegionGraph,
				Nodes: []eusocia.Node{
					tc.first,
					shellNode("independent", "echo independent"),
					shellNode("middle", "touch forbidden"),
					mkNode("check", "gate", []eusocia.Attribute{mkAttr("command", litCmd("touch forbidden"))}, eusocia.Controls{}),
				},
				Edges: []eusocia.Edge{requiresEdge("first", "middle"), requiresEdge("middle", "check")},
				Children: []eusocia.Region{
					{ID: "review", Kind: eusocia.RegionStage, Nodes: []eusocia.Node{shellNode("second", "touch forbidden")}},
					{ID: "release", Kind: eusocia.RegionStage, Nodes: []eusocia.Node{shellNode("last", "touch forbidden")}},
				},
			}))
			r, err := NewExecutor().Execute(t.Context(), plan, testRuntime(dir, t.TempDir(), nil))
			if err != nil || r.Status != statusDomain {
				t.Fatalf("run: %v, %v", r.Status, err)
			}
			if _, err := os.Stat(filepath.Join(dir, "forbidden")); !os.IsNotExist(err) {
				t.Fatalf("unexpected side effect: %v", err)
			}
			steps := stepsByNode(r.Diagnostic)
			for id, want := range map[string]string{
				"independent": statusOK, "middle": statusBlocked, "check": statusBlocked,
				"second": statusBlocked, "last": statusBlocked,
			} {
				if len(steps[id]) != 1 || steps[id][0].Status != want {
					t.Errorf("%s = %+v, want %s", id, steps[id], want)
				}
			}
		})
	}
}

func TestNodeTimeout(t *testing.T) {
	workDir := t.TempDir()
	historyDir := filepath.Join(t.TempDir(), "history")

	timeout := 50 * time.Millisecond
	node := mkNode("slow", "shell", []eusocia.Attribute{
		mkAttr("command", litCmd("exec sleep 2")),
	}, eusocia.Controls{Timeout: &timeout})
	ir := baseIR(eusocia.Region{ID: "root", Kind: eusocia.RegionGraph, Nodes: []eusocia.Node{node}})
	plan := lowerOrFail(t, ir)
	executor := NewExecutor(LocalOptions{PipelineID: "timeout-pipeline"})

	start := time.Now()
	receipt, err := executor.Execute(context.Background(), plan, testRuntime(workDir, historyDir, nil))
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("timeout Execute err = nil, want infra error")
	}
	if receipt.Succeeded {
		t.Error("timeout run succeeded, want failure")
	}
	if elapsed > time.Second {
		t.Errorf("timeout run took %s; the 50ms timeout did not interrupt the command", elapsed)
	}
	steps := stepsByNode(receipt.Diagnostic)
	if len(steps["slow"]) != 1 || steps["slow"][0].Status != "infra_error" {
		t.Errorf("slow steps = %+v, want one infra_error step", steps["slow"])
	}
}

type fakeCellRuntime struct {
	caps      eusocia.CellCapabilities
	execCalls int
	destroyed int
}

type fakeCellInstance struct {
	id string
	rt *fakeCellRuntime
}

func (f *fakeCellRuntime) Probe(context.Context) (eusocia.CellCapabilities, error) {
	return f.caps, nil
}

func (f *fakeCellRuntime) Resolve(_ context.Context, spec eusocia.CellSpec) (eusocia.CellResolved, error) {
	img := spec.Toolchain
	if img == "" {
		img = spec.Image
	}
	return eusocia.CellResolved{
		ImageDigest: "sha256:" + img,
		Platform:    "linux/amd64",
		Spec:        spec,
	}, nil
}

func (f *fakeCellRuntime) Instantiate(_ context.Context, resolved eusocia.CellResolved, _ string) (eusocia.CellInstance, error) {
	return &fakeCellInstance{id: "cell-1", rt: f}, nil
}

func (i *fakeCellInstance) ID() string                          { return i.id }
func (i *fakeCellInstance) Effective() eusocia.CellCapabilities { return i.rt.caps }
func (i *fakeCellInstance) Exec(_ context.Context, cmd eusocia.CellCommand, streams eusocia.CellStreams) (eusocia.CellExit, error) {
	i.rt.execCalls++
	if streams.Stdout != nil {
		_, _ = streams.Stdout.Write([]byte("cell:" + strings.Join(cmd.Argv, " ") + cmd.Command))
	}
	return eusocia.CellExit{Code: 0}, nil
}
func (i *fakeCellInstance) Snapshot(context.Context) (string, error) { return "sha256:snap", nil }
func (i *fakeCellInstance) Diff(context.Context, string) (eusocia.CellPatch, error) {
	return eusocia.CellPatch{}, nil
}
func (i *fakeCellInstance) Destroy(context.Context) error {
	i.rt.destroyed++
	return nil
}

func TestPreflightFailsBeforeSideEffects(t *testing.T) {
	workDir := t.TempDir()
	historyDir := filepath.Join(t.TempDir(), "history")
	marker := filepath.Join(workDir, "side_effect.txt")

	shellNode := mkNode("prep", "shell", []eusocia.Attribute{
		mkAttr("command", litCmd("printf ran > "+marker)),
	}, eusocia.Controls{})
	containerNode := mkNode("isolated", "container", []eusocia.Attribute{
		mkAttr("image", litStr("golang:1.26")),
		mkAttr("command", litCmd("go version")),
	}, eusocia.Controls{})

	ir := baseIR(eusocia.Region{
		ID:    "root",
		Kind:  eusocia.RegionGraph,
		Nodes: []eusocia.Node{shellNode, containerNode},
	})
	plan := lowerOrFail(t, ir)
	_, err := NewExecutor(LocalOptions{PipelineID: "preflight"}).Execute(context.Background(), plan, testRuntime(workDir, historyDir, nil))
	if err == nil || !strings.Contains(err.Error(), "preflight") {
		t.Fatalf("expected preflight error when Runtime.Cells is nil, got %v", err)
	}
	if _, serr := os.Stat(marker); !os.IsNotExist(serr) {
		t.Fatalf("shell node ran despite preflight failure")
	}
}

func TestCellRuntimeAndStepActionCache(t *testing.T) {
	workDir := t.TempDir()
	historyDir := filepath.Join(t.TempDir(), "history")
	counterFile := filepath.Join(t.TempDir(), "count.txt")
	if err := os.WriteFile(filepath.Join(workDir, "src.txt"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Cell execution through Runtime.Cells.
	cellRT := &fakeCellRuntime{
		caps: eusocia.CellCapabilities{Backend: "fake-cells", MaxTier: uint8(eusocia.CellTierHardened)},
	}
	cellNode := mkNode("verify", "cell", []eusocia.Attribute{
		mkAttr("toolchain", litStr("cell://m31/go:1.26")),
		mkAttr("isolation", litStr("hardened")),
		mkAttr("argv", eusocia.Expr{Kind: eusocia.ExprList, List: []eusocia.Expr{litStr("go"), litStr("test")}}),
	}, eusocia.Controls{})
	irCell := baseIR(eusocia.Region{ID: "root", Kind: eusocia.RegionGraph, Nodes: []eusocia.Node{cellNode}})
	rt := testRuntime(workDir, historyDir, nil)
	rt.Cells = cellRT
	receipt, err := NewExecutor(LocalOptions{PipelineID: "cell-run"}).Execute(context.Background(), lowerOrFail(t, irCell), rt)
	if err != nil || !receipt.Succeeded {
		t.Fatalf("cell execute = (%+v, %v), want success", receipt, err)
	}
	if cellRT.execCalls != 1 || cellRT.destroyed != 1 {
		t.Errorf("cell lifecycle calls = exec:%d destroy:%d, want 1,1", cellRT.execCalls, cellRT.destroyed)
	}
	if receipt.Diagnostic.Environment.CellImageDigest != "sha256:cell://m31/go:1.26" {
		t.Errorf("CellImageDigest = %q, want sha256:cell://m31/go:1.26", receipt.Diagnostic.Environment.CellImageDigest)
	}

	// 2. Step Action Cache: first run misses and increments counter, second run hits cache.
	cachedNode := mkNode("build", "shell", []eusocia.Attribute{
		mkAttr("command", litCmd("printf x >> "+counterFile)),
	}, eusocia.Controls{
		Cache: &eusocia.CachePolicy{Key: []eusocia.Expr{litStr("v1")}},
	})
	irCache := baseIR(eusocia.Region{ID: "root", Kind: eusocia.RegionGraph, Nodes: []eusocia.Node{cachedNode}})
	exec := NewExecutor(LocalOptions{PipelineID: "cached-pipe"})

	r1, err := exec.Execute(context.Background(), lowerOrFail(t, irCache), testRuntime(workDir, historyDir, nil))
	if err != nil || !r1.Succeeded {
		t.Fatalf("run 1: %v", err)
	}
	r2, err := exec.Execute(context.Background(), lowerOrFail(t, irCache), testRuntime(workDir, historyDir, nil))
	if err != nil || !r2.Succeeded {
		t.Fatalf("run 2: %v", err)
	}
	if !r2.Diagnostic.Steps[0].CacheHit {
		t.Errorf("run 2 CacheHit = false, want true")
	}
	raw, _ := os.ReadFile(counterFile)
	if string(raw) != "x" {
		t.Errorf("counterFile = %q, want single execution \"x\"", string(raw))
	}

	// Mutating workspace input invalidates StepKey and re-executes cleanly.
	if err := os.WriteFile(filepath.Join(workDir, "src.txt"), []byte("v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	r3, err := exec.Execute(context.Background(), lowerOrFail(t, irCache), testRuntime(workDir, historyDir, nil))
	if err != nil || !r3.Succeeded || r3.Diagnostic.Steps[0].CacheHit {
		t.Fatalf("run 3 expected cache miss and success: (%+v, %v)", r3, err)
	}
	raw, _ = os.ReadFile(counterFile)
	if string(raw) != "xx" {
		t.Errorf("counterFile after edit = %q, want \"xx\"", string(raw))
	}
}
