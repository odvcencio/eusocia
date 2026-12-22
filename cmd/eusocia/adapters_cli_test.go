package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdaptersPinListDoctorAndDiscover(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "ok-adapter.sh")
	body := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"type":"prepare"'*)
      printf '{"type":"prepare","payload":{"ready":true,"runtime_version":"mock-runtime 1.0"}}\n'
      ;;
  esac
done
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	schemaPath := filepath.Join(dir, "adapter.schema.json")
	if err := os.WriteFile(schemaPath, []byte(`{"version":"eusocia.adapter/v1","name":"mock","dialect":"mk","dialect_version":"1","capabilities":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(dir, "eusocia.adapters.lock")

	var out, errBuf bytes.Buffer
	if code := cmdAdapters([]string{"pin", "--dialect", "mk", "--command", script, "--name", "mock", "--schema", "adapter.schema.json", "--out", lockPath}, &out, &errBuf); code != exitOK {
		t.Fatalf("adapters pin failed (%d): %s", code, errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := cmdAdapters([]string{"list", lockPath}, &out, &errBuf); code != exitOK {
		t.Fatalf("adapters list failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "mock") || !strings.Contains(out.String(), "adapter.schema.json") {
		t.Fatalf("adapters list output missing expected entry: %s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := cmdAdapters([]string{"doctor", lockPath}, &out, &errBuf); code != exitOK {
		t.Fatalf("adapters doctor failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "mock-runtime 1.0") {
		t.Fatalf("adapters doctor output missing runtime_version: %s", out.String())
	}

	gotLock, gotSchemas := discoverAdapters(dir, filepath.Join(dir, "pipe.eus"), "", nil)
	if gotLock != lockPath {
		t.Fatalf("discoverAdapters lock = %q, want %q", gotLock, lockPath)
	}
	if len(gotSchemas) != 1 || gotSchemas[0] != schemaPath {
		t.Fatalf("discoverAdapters schemas = %v, want [%s]", gotSchemas, schemaPath)
	}
}
