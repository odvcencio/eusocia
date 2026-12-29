package local_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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
      printf '{"type":"result","result":{"status":"ok","outputs":{"result":{"kind":"string","string":"%s"}}}}\n' "$1"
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

	for i, tc := range []struct {
		arg, code string
		hit       bool
	}{
		{"red", "alpha", false},
		{"blue", "alpha", false},
		{"blue", "alpha", true},
		{"blue", "beta", false},
	} {
		lf.Adapters[0].Args = []string{tc.arg}
		rec := runCode(tc.code)
		got := rec.Outputs["root.cache_demo.step.result"].String
		hit := rec.Diagnostic.Steps[0].CacheHit
		t.Logf("run %d arg=%s code=%s result=%s hit=%t", i+1, tc.arg, tc.code, got, hit)
		if got != tc.arg || hit != tc.hit {
			t.Errorf("want result=%s hit=%t", tc.arg, tc.hit)
		}
	}
	// The dialect version and configuration stay fixed as the schema changes.
	schema = strings.Replace(schema, `"required": true`, `"required": false`, 1)
	if err := os.WriteFile(schemaPath, []byte(schema), 0644); err != nil {
		t.Fatal(err)
	}
	for _, want := range []bool{false, true} {
		if got := runCode("beta").Diagnostic.Steps[0].CacheHit; got != want {
			t.Errorf("changed schema hit=%t, want %t", got, want)
		}
	}
	schema = strings.Replace(schema, `"name": "eval",`, `"name": "eval", "effects": ["pure","clock"],`, 1)
	if err := os.WriteFile(schemaPath, []byte(schema), 0644); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if runCode("beta").Diagnostic.Steps[0].CacheHit {
			t.Error("clock effect served from cache")
		}
	}
	raw, _ := os.ReadFile(counterFile)
	if len(raw) != 6 {
		t.Fatalf("adapter invoked %d times, want 6", len(raw))
	}
}

func TestAdapterPipeCacheIdentity(t *testing.T) {
	lf, schema := writeFakeEchoAdapter(t, t.TempDir())
	rt := eusocia.Runtime{WorkDir: t.TempDir(), HistoryDir: t.TempDir()}
	exec := local.NewExecutor(local.LocalOptions{Lockfile: &lf, CacheDir: t.TempDir()})
	run := func(payload string) (eusocia.Receipt, error) {
		t.Helper()
		src := `use ec
pipeline "p" {
    exec "producer" { argv = ["printf", "` + payload + `"] } |> ec.run "consume" {
        cache = { key = ["fixed"] }
    }
}`
		ir, diags, err := compile.Source("pipe.eus", []byte(src), compile.Options{AdapterSchemas: []string{schema}, TargetName: local.TargetID})
		if err != nil || eusocia.HasErrors(diags) {
			t.Fatalf("compile: %v %v", err, diags)
		}
		plan, diags := local.NewTarget().Lower(ir, eusocia.LowerOptions{})
		if eusocia.HasErrors(diags) {
			t.Fatalf("lower: %v", diags)
		}
		return exec.Execute(context.Background(), plan, rt)
	}
	for i, payload := range []string{"green", "orange", "orange"} {
		rec, err := run(payload)
		if err != nil || !rec.Succeeded {
			t.Fatalf("execute: %v %v", err, rec.Diagnostic)
		}
		if got := rec.Outputs["root.p.consume.result"].String; got != payload || rec.Diagnostic.Steps[1].CacheHit != (i == 2) {
			t.Fatalf("input %q, output %q, steps %+v", payload, got, rec.Diagnostic.Steps)
		}
	}
	if err := os.WriteFile(lf.Adapters[0].Command, []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if rec, err := run("orange"); err == nil || rec.Succeeded || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("cached result bypassed pin check: err=%v succeeded=%t", err, rec.Succeeded)
	}
}
