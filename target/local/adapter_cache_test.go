package local_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/adapter/stdio"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/dialect/core"
	"github.com/odvcencio/eusocia/execution"
	"github.com/odvcencio/eusocia/target/local"
)

func TestStepKeyIncludesAdapterConfigAndSHA256(t *testing.T) {
	base := execution.StepKeyInput{
		NodeSemantics:     eusocia.KindRef{Dialect: "fw", Name: "eval"},
		WorkingDir:        "/tmp",
		InputTreeDigest:   "sha256:tree",
		EnvironmentDigest: "sha256:env",
	}
	if got1, got2 := execution.StepKey(base), execution.StepKey(base); got1 != got2 {
		t.Fatalf("empty adapter identity not deterministic: %q vs %q", got1, got2)
	}

	k1 := base
	k1.AdapterSHA256 = "sha256:aaa"
	k1.AdapterConfig = map[string]eusocia.Value{"code": {Kind: eusocia.ValueString, String: "one"}}

	k2 := k1
	k2.AdapterConfig = map[string]eusocia.Value{"code": {Kind: eusocia.ValueString, String: "two"}}
	if execution.StepKey(k1) == execution.StepKey(k2) {
		t.Fatalf("different AdapterConfig produced identical StepKey")
	}

	k3 := k1
	k3.AdapterSHA256 = "sha256:bbb"
	if execution.StepKey(k1) == execution.StepKey(k3) {
		t.Fatalf("different AdapterSHA256 produced identical StepKey")
	}
}

func TestAdapterCacheHitsAndBustsOnConfigChange(t *testing.T) {
	ws := t.TempDir()
	counterDir := t.TempDir()
	counterFile := filepath.Join(counterDir, "count")
	script := filepath.Join(counterDir, "fake-adapter.sh")
	body := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"type":"prepare"'*)
      printf '{"type":"prepare","payload":{"ready":true,"runtime_version":"fake-1"}}\n'
      ;;
    *'"type":"invoke"'*)
      printf x >> "` + counterFile + `"
      code=$(printf '%s' "$line" | sed -n 's/.*"string":"\([^"]*\)".*/\1/p' | head -n 1)
      printf '{"type":"result","result":{"status":"ok","outputs":{"result":{"kind":"string","string":"%s"}}}}\n' "$code"
      ;;
  esac
done
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	digest, err := stdio.SHA256File(script)
	if err != nil {
		t.Fatal(err)
	}
	schemaPath := filepath.Join(counterDir, "adapter.schema.json")
	schema := `{
  "version": "eusocia.adapter/v1",
  "name": "fake",
  "dialect": "fk",
  "dialect_version": "1",
  "kinds": [{
    "name": "eval",
    "requires_label": true,
    "attributes": {
      "code": {"type": "string", "required": true}
    },
    "outputs": [{"name": "result", "type": "string", "required": true}]
  }],
  "capabilities": {}
}`
	if err := os.WriteFile(schemaPath, []byte(schema), 0o644); err != nil {
		t.Fatal(err)
	}
	lf := eusocia.AdapterLockfile{
		Version:  eusocia.AdapterVersion,
		Adapters: []eusocia.AdapterLockEntry{{Name: "fake", Dialect: "fk", Command: script, SHA256: digest}},
	}
	runCode := func(code string) eusocia.Receipt {
		t.Helper()
		src := `use fk
pipeline "cache_demo" {
  fk.eval "step" {
    code = "` + code + `"
    cache = {
      key = ["static"]
    }
  }
}`
		ir, diags, err := compile.Source("cache.eus", []byte(src), compile.Options{
			Dialects:       []eusocia.Dialect{core.Dialect()},
			AdapterSchemas: []string{schemaPath},
			TargetName:     local.TargetID,
		})
		if err != nil || eusocia.HasErrors(diags) {
			t.Fatalf("compile failed: err=%v diags=%+v", err, diags)
		}
		plan, ldiags := local.NewTarget().Lower(ir, eusocia.LowerOptions{})
		if eusocia.HasErrors(ldiags) {
			t.Fatalf("lower failed: %+v", ldiags)
		}
		exec := local.NewExecutor(local.LocalOptions{Lockfile: &lf, CacheDir: filepath.Join(counterDir, "cache")})
		rec, err := exec.Execute(context.Background(), plan, eusocia.Runtime{WorkDir: ws, HistoryDir: filepath.Join(counterDir, "hist")})
		if err != nil || !rec.Succeeded {
			t.Fatalf("execute failed: rec=%+v err=%v", rec, err)
		}
		return rec
	}

	r1 := runCode("alpha")
	if r1.Diagnostic.Steps[0].CacheHit {
		t.Fatalf("first run unexpectedly hit cache")
	}
	r2 := runCode("alpha")
	if !r2.Diagnostic.Steps[0].CacheHit {
		t.Fatalf("second identical run missed cache")
	}
	r3 := runCode("beta")
	if r3.Diagnostic.Steps[0].CacheHit {
		t.Fatalf("changed adapter config erroneously hit cache")
	}
	raw, _ := os.ReadFile(counterFile)
	if len(raw) != 2 {
		t.Fatalf("adapter invoked %d times, want 2", len(raw))
	}
}
