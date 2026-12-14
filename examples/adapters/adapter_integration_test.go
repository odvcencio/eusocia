package adapters_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/adapter/stdio"
	"github.com/odvcencio/eusocia/compile"
)

// collector gathers streamed events and adapter stderr race-safely.
type collector struct {
	mu     sync.Mutex
	events []eusocia.AdapterEvent
	stderr bytes.Buffer
}

func (c *collector) onEvent(ev eusocia.AdapterEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
}

func (c *collector) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stderr.Write(p)
}

func (c *collector) snapshot() ([]eusocia.AdapterEvent, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	events := append([]eusocia.AdapterEvent(nil), c.events...)
	return events, c.stderr.String()
}

func requirePython3(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skipf("python3 not available: %v", err)
	}
}

// pythonEvalEntry copies adapter.py into a temp dir (executable, with its
// shebang) and pins the copy's real SHA-256 digest in a lock entry,
// exactly as a checked-in eusocia.adapters.lock would.
func pythonEvalEntry(t *testing.T) eusocia.AdapterLockEntry {
	t.Helper()

	src, err := os.ReadFile(filepath.Join("python-eval", "adapter.py"))
	if err != nil {
		t.Fatalf("read adapter.py: %v", err)
	}
	if !strings.HasPrefix(string(src), "#!/usr/bin/env python3\n") {
		t.Fatal("adapter.py does not start with #!/usr/bin/env python3")
	}

	dest := filepath.Join(t.TempDir(), "adapter.py")
	if err := os.WriteFile(dest, src, 0o755); err != nil {
		t.Fatalf("copy adapter.py to temp dir: %v", err)
	}
	digest, err := stdio.SHA256File(dest)
	if err != nil {
		t.Fatalf("SHA256File(adapter.py): %v", err)
	}
	entry := eusocia.AdapterLockEntry{
		Name:    "python-eval",
		Dialect: "py",
		Command: dest,
		SHA256:  digest,
	}
	if err := stdio.VerifyEntrySHA256(entry); err != nil {
		t.Fatalf("VerifyEntrySHA256(adapter.py): %v", err)
	}
	return entry
}

func findEvalNode(region eusocia.Region) *eusocia.Node {
	for i := range region.Nodes {
		if region.Nodes[i].Kind.Name == "eval" {
			return &region.Nodes[i]
		}
	}
	for i := range region.Children {
		if node := findEvalNode(region.Children[i]); node != nil {
			return node
		}
	}
	return nil
}

func formatDiags(diags []eusocia.Diagnostic) string {
	parts := make([]string, 0, len(diags))
	for _, d := range diags {
		parts = append(parts, d.Format())
	}
	return strings.Join(parts, "\n")
}

// compilePythonEval compiles src against python-eval/adapter.schema.json
// and converts the resulting py.eval node's literal config into an
// AdapterInvokeRequest for the stdio Runner.
func compilePythonEval(t *testing.T, src string) eusocia.AdapterInvokeRequest {
	t.Helper()

	ir, diags, err := compile.Source("math.eus", []byte(src), compile.Options{
		AdapterSchemas: []string{"python-eval/adapter.schema.json"},
	})
	if err != nil {
		t.Fatalf("compile.Source: %v", err)
	}
	if ir == nil {
		t.Fatalf("compile.Source returned nil IR, diags:\n%s", formatDiags(diags))
	}
	if eusocia.HasErrors(diags) {
		t.Fatalf("compile.Source diagnostics:\n%s", formatDiags(diags))
	}

	node := findEvalNode(ir.Root)
	if node == nil {
		t.Fatalf("compiled IR has no py.eval node: %+v", ir.Root)
	}
	if node.Kind.Dialect != "py" || node.Kind.Name != "eval" {
		t.Fatalf("node kind = %+v, want py.eval", node.Kind)
	}
	if node.Label != "calc" {
		t.Fatalf("node label = %q, want %q", node.Label, "calc")
	}

	config := make(map[string]eusocia.Value, len(node.Config))
	for _, attr := range node.Config {
		if attr.Value.Literal == nil {
			t.Fatalf("config %q is not a literal: %+v", attr.Name, attr.Value)
		}
		config[attr.Name] = *attr.Value.Literal
	}
	return eusocia.AdapterInvokeRequest{
		NodeID: node.ID,
		Kind:   node.Kind.Name,
		Config: config,
	}
}

func runPythonEval(t *testing.T, src string) (eusocia.AdapterResult, eusocia.StepDiagnostic, *stdio.Runner, []eusocia.AdapterEvent, string) {
	t.Helper()
	requirePython3(t)

	req := compilePythonEval(t, src)
	if got := req.Config["expr"]; got.Kind != eusocia.ValueString || got.String == "" {
		t.Fatalf("compiled expr config = %+v, want non-empty string", got)
	}

	coll := &collector{}
	runner := stdio.NewRunner(pythonEvalEntry(t),
		stdio.WithOnEvent(coll.onEvent),
		stdio.WithStderr(coll),
		stdio.WithTimeout(15*time.Second),
	)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	result, diag, err := runner.Run(ctx, req)
	events, stderr := coll.snapshot()
	if err != nil {
		t.Fatalf("runner.Run: %v (adapter stderr: %s)", err, stderr)
	}
	return result, diag, runner, events, stderr
}

func TestPythonEvalAdapterEndToEnd(t *testing.T) {
	const src = `use py

pipeline "math" {
  py.eval "calc" {
    expr = "(2 + 3) * 7"
  }
}
`

	result, diag, runner, events, _ := runPythonEval(t, src)

	if result.Status != eusocia.AdapterStatusOK {
		t.Fatalf("status = %q, want %q (result %+v)", result.Status, eusocia.AdapterStatusOK, result)
	}
	out, ok := result.Outputs["result"]
	if !ok {
		t.Fatalf("result outputs = %+v, missing %q", result.Outputs, "result")
	}
	if out.Kind != eusocia.ValueString || out.String != "35" {
		t.Fatalf("output result = %+v, want string %q", out, "35")
	}
	digest, ok := result.EvidenceDigests["eval"]
	if !ok || !strings.HasPrefix(digest, "sha256:") || len(digest) <= len("sha256:") {
		t.Fatalf("evidence_digests = %+v, want non-empty sha256: digest under %q", result.EvidenceDigests, "eval")
	}

	if len(events) == 0 {
		t.Fatal("no streamed AdapterEvent received")
	}
	for _, ev := range events {
		if ev.Message == "" {
			t.Errorf("streamed event has empty message: %+v", ev)
		}
		if ev.Progress < 0 || ev.Progress > 1 {
			t.Errorf("streamed event progress = %v, want in [0,1]: %+v", ev.Progress, ev)
		}
	}

	if !strings.HasPrefix(runner.RuntimeVersion(), "python ") {
		t.Errorf("RuntimeVersion = %q, want %q prefix", runner.RuntimeVersion(), "python ")
	}
	if diag.Status != eusocia.AdapterStatusOK {
		t.Errorf("diagnostic status = %q, want %q", diag.Status, eusocia.AdapterStatusOK)
	}
	if diag.DurationMS < 0 {
		t.Errorf("diagnostic DurationMS = %d, want >= 0", diag.DurationMS)
	}
	if diag.Kind != "eval" {
		t.Errorf("diagnostic Kind = %q, want %q", diag.Kind, "eval")
	}
	if len(diag.EvidenceDigests) != 1 || diag.EvidenceDigests[0] != digest {
		t.Errorf("diagnostic EvidenceDigests = %v, want [%s]", diag.EvidenceDigests, digest)
	}
}

func TestPythonEvalAdapterDomainFailed(t *testing.T) {
	const src = `use py

pipeline "math" {
  py.eval "calc" {
    expr = "(2 + 3) * 7"
    fail_check = true
  }
}
`

	result, diag, runner, events, _ := runPythonEval(t, src)

	// A domain failure is the program's outcome: err == nil (asserted in
	// runPythonEval) with status domain_failed and a clean message.
	if result.Status != eusocia.AdapterStatusDomainFailed {
		t.Fatalf("status = %q, want %q (result %+v)", result.Status, eusocia.AdapterStatusDomainFailed, result)
	}
	if !strings.Contains(result.Error, "fail_check") {
		t.Errorf("result Error = %q, want it to mention fail_check", result.Error)
	}
	if diag.Status != eusocia.AdapterStatusDomainFailed {
		t.Errorf("diagnostic status = %q, want %q", diag.Status, eusocia.AdapterStatusDomainFailed)
	}
	if diag.DurationMS < 0 {
		t.Errorf("diagnostic DurationMS = %d, want >= 0", diag.DurationMS)
	}
	if len(events) == 0 {
		t.Error("no streamed AdapterEvent received before domain failure")
	}
	if !strings.HasPrefix(runner.RuntimeVersion(), "python ") {
		t.Errorf("RuntimeVersion = %q, want %q prefix", runner.RuntimeVersion(), "python ")
	}
}
