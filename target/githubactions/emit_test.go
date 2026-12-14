package githubactions_test

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/target/githubactions"
)

var (
	_ eusocia.Target  = githubactions.NewTarget()
	_ eusocia.Emitter = githubactions.NewEmitter()
)

func examplePath(name string) string {
	return filepath.Join("..", "..", "testdata", "examples", name)
}

func formatDiags(diags []eusocia.Diagnostic) string {
	parts := make([]string, 0, len(diags))
	for _, d := range diags {
		parts = append(parts, d.Format())
	}
	return strings.Join(parts, "\n")
}

func hasEUS4201(diags []eusocia.Diagnostic) bool {
	for _, d := range diags {
		if d.Code == "EUS4201" {
			return true
		}
	}
	return false
}

func TestTargetIdentityAndCapabilities(t *testing.T) {
	target := githubactions.NewTarget()
	if got := target.ID(); got != githubactions.TargetID {
		t.Fatalf("ID() = %q, want %q", got, githubactions.TargetID)
	}
	if githubactions.TargetID != "github-actions" {
		t.Fatalf("TargetID = %q, want %q", githubactions.TargetID, "github-actions")
	}
	want := eusocia.Capabilities{
		StaticMatrix:      true,
		BoundedScatter:    false,
		TypedArtifacts:    true,
		SecretHandles:     true,
		Retry:             true,
		Backoff:           false,
		Race:              false,
		BoundedLoop:       false,
		Approval:          false,
		EntityClaims:      false,
		IsolatedWorkspace: false,
		CostAccounting:    false,
		StructuredArgv:    true,
		RunTelemetry:      false,
	}
	if got := target.Capabilities(); got != want {
		t.Fatalf("Capabilities() = %+v, want %+v", got, want)
	}
}

// lowerAndEmit lowers ir with the GitHub Actions target and renders
// the resulting plan, failing the test on any error diagnostic.
func lowerAndEmit(t *testing.T, ir *eusocia.IR) []byte {
	t.Helper()
	target := githubactions.NewTarget()
	if diags := target.Validate(ir, eusocia.CheckOptions{}); eusocia.HasErrors(diags) {
		t.Fatalf("Validate reported errors:\n%s", formatDiags(diags))
	}
	plan, diags := target.Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(diags) {
		t.Fatalf("Lower reported errors:\n%s", formatDiags(diags))
	}
	if plan == nil {
		t.Fatal("Lower returned nil plan")
	}
	if got := plan.TargetID(); got != githubactions.TargetID {
		t.Fatalf("plan.TargetID() = %q, want %q", got, githubactions.TargetID)
	}
	if plan.SemanticHash() == "" {
		t.Fatal("plan.SemanticHash() is empty")
	}
	var buf bytes.Buffer
	if err := githubactions.NewEmitter().Emit(plan, &buf); err != nil {
		t.Fatalf("Emit: %v", err)
	}
	if buf.Len() == 0 {
		t.Fatal("Emit produced no output")
	}
	return append([]byte(nil), buf.Bytes()...)
}

func TestCIEmitSucceedsDeterministically(t *testing.T) {
	path := examplePath("ci.eus")
	ir, diags, err := compile.File(path, compile.Options{})
	if err != nil {
		t.Fatalf("compile.File(%s): %v", path, err)
	}
	if ir == nil {
		t.Fatalf("compile.File(%s) returned nil IR, diags:\n%s", path, formatDiags(diags))
	}
	if eusocia.HasErrors(diags) {
		t.Fatalf("compile.File(%s) reported errors:\n%s", path, formatDiags(diags))
	}

	out := lowerAndEmit(t, ir)
	text := string(out)

	for _, want := range []string{
		"name: ci",
		"on: [push, pull_request, workflow_dispatch]",
		"jobs:",
		"runs-on:",
		"matrix:",
		"linux",
		"macos",
		"needs:",
		"${{ secrets.RELEASE_TOKEN }}",
		"actions/checkout@v4",
		"container:",
		"golang:1.26",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("emitted workflow missing %q\n--- emitted ---\n%s", want, text)
		}
	}

	// Emitting the same plan again, and re-compiling/re-lowering the
	// example from scratch, must produce identical bytes.
	plan, lowerDiags := githubactions.NewTarget().Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(lowerDiags) {
		t.Fatalf("second Lower reported errors:\n%s", formatDiags(lowerDiags))
	}
	for i := 0; i < 3; i++ {
		var buf bytes.Buffer
		if err := githubactions.NewEmitter().Emit(plan, &buf); err != nil {
			t.Fatalf("Emit call %d: %v", i, err)
		}
		if !bytes.Equal(buf.Bytes(), out) {
			t.Fatalf("Emit call %d differs from first emission\nfirst:\n%s\ngot:\n%s", i, text, buf.String())
		}
	}

	ir2, diags2, err := compile.File(path, compile.Options{})
	if err != nil {
		t.Fatalf("second compile.File(%s): %v", path, err)
	}
	if eusocia.HasErrors(diags2) {
		t.Fatalf("second compile reported errors:\n%s", formatDiags(diags2))
	}
	if out2 := lowerAndEmit(t, ir2); !bytes.Equal(out2, out) {
		t.Fatalf("recompiled workflow differs\ngot:\n%s\nwant:\n%s", out2, text)
	}
}

func TestUnsupportedExamplesRejectedWithEUS4201(t *testing.T) {
	tests := []struct {
		name string
		file string
		want []string
	}{
		{name: "repair", file: "repair.eus", want: []string{"race", "loop"}},
		{name: "release", file: "release.eus", want: []string{"scatter", "approve"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			target := githubactions.NewTarget()
			path := examplePath(tc.file)
			ir, compileDiags, err := compile.File(path, compile.Options{Target: target})
			if err != nil {
				t.Fatalf("compile.File(%s): %v", path, err)
			}
			all := append([]eusocia.Diagnostic(nil), compileDiags...)

			if ir != nil {
				validateDiags := target.Validate(ir, eusocia.CheckOptions{})
				if !hasEUS4201(validateDiags) {
					t.Errorf("Validate(%s) = %v, want an EUS4201 diagnostic", tc.file, validateDiags)
				}
				all = append(all, validateDiags...)

				plan, lowerDiags := target.Lower(ir, eusocia.LowerOptions{})
				if plan != nil {
					t.Errorf("Lower(%s) returned a plan, want nil for an unsupported workflow", tc.file)
				}
				if !eusocia.HasErrors(lowerDiags) {
					t.Errorf("Lower(%s) diagnostics = %v, want errors", tc.file, lowerDiags)
				}
				all = append(all, lowerDiags...)
			}

			if !hasEUS4201(all) {
				t.Fatalf("expected EUS4201 rejection for %s, got:\n%s", tc.file, formatDiags(all))
			}
			joined := strings.ToLower(formatDiags(all))
			for _, want := range tc.want {
				if !strings.Contains(joined, want) {
					t.Errorf("EUS4201 diagnostics for %s do not mention %q:\n%s", tc.file, want, formatDiags(all))
				}
			}
		})
	}
}
