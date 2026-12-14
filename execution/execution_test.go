package execution

import (
	"os"
	"path/filepath"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
)

func TestBindingHashDeterministic(t *testing.T) {
	a := BindingHash(map[string]eusocia.Value{
		"b": {Kind: eusocia.ValueInt, Int: 2},
		"a": {Kind: eusocia.ValueString, String: "hello"},
	})
	b := BindingHash(map[string]eusocia.Value{
		"a": {Kind: eusocia.ValueString, String: "hello"},
		"b": {Kind: eusocia.ValueInt, Int: 2},
	})
	if a != b || a == "" {
		t.Fatalf("BindingHash mismatch: a=%q b=%q", a, b)
	}
	c := BindingHash(map[string]eusocia.Value{
		"a": {Kind: eusocia.ValueString, String: "world"},
		"b": {Kind: eusocia.ValueInt, Int: 2},
	})
	if c == a {
		t.Fatalf("BindingHash collided for different params: %q", c)
	}
}

func TestWorkspaceDigestTracksEditsAndIgnoresTransients(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".eusocia", "history"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".eusocia", "history", "noise.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	d1, err := WorkspaceDigest(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Mutating transient .eusocia file keeps digest identical.
	if err := os.WriteFile(filepath.Join(dir, ".eusocia", "history", "noise.json"), []byte(`{"x":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	d2, err := WorkspaceDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if d1 != d2 {
		t.Fatalf("transient .eusocia edit changed WorkspaceDigest: %q vs %q", d1, d2)
	}

	// Editing actual workspace file changes digest.
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n// changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d3, err := WorkspaceDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if d3 == d1 {
		t.Fatalf("source edit did not change WorkspaceDigest: %q", d3)
	}
}

func TestEnvironmentAndStepKey(t *testing.T) {
	e1 := EnvironmentDigest(EnvIdentityInput{
		TargetOS:         "linux",
		TargetArch:       "amd64",
		ToolchainDigests: []string{"b", "a"},
	})
	e2 := EnvironmentDigest(EnvIdentityInput{
		TargetOS:         "linux",
		TargetArch:       "amd64",
		ToolchainDigests: []string{"a", "b"},
	})
	if e1 != e2 {
		t.Fatalf("EnvironmentDigest not order-independent: %q vs %q", e1, e2)
	}

	k1 := StepKey(StepKeyInput{Command: "go test ./...", EnvironmentDigest: e1})
	k2 := StepKey(StepKeyInput{Command: "go test ./...", EnvironmentDigest: e2})
	k3 := StepKey(StepKeyInput{Command: "go vet ./...", EnvironmentDigest: e2})
	if k1 != k2 || k1 == k3 {
		t.Fatalf("StepKey mismatch: k1=%q k2=%q k3=%q", k1, k2, k3)
	}
}
