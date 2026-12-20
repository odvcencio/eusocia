package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmitTargetAX(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pipeline.eus")
	src := `pipeline "demo" {
  cell "run" {
    image = "golang:1.26"
    network = "gateway"
    network_allowlist = ["api.example.com"]
    argv = ["go", "version"]
  }
}
`
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"emit", "--target", "ax", path}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("emit --target ax failed (%d): %s", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{"apiVersion: ax.io/v1alpha1", "kind: Gateway", "kind: SandboxTemplate", "kind: Workflow", `"api.example.com"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in ax output:\n%s", want, out)
		}
	}
}
