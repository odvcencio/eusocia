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
	"github.com/odvcencio/eusocia/target/local"
)

func writeFakeEchoAdapter(t *testing.T, dir string) (eusocia.AdapterLockfile, string) {
	t.Helper()
	script := filepath.Join(dir, "echo-adapter.sh")
	body := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"type":"prepare"'*)
      printf '{"type":"prepare","payload":{"ready":true,"runtime_version":"echo-1"}}\n'
      ;;
    *'"type":"invoke"'*)
      case "$line" in
        *'"fail"'*'"bool":true'*)
          printf '{"type":"result","result":{"status":"domain_failed","error":"boom reason"}}\n'
          ;;
        *'"stdin"'*)
          val=$(printf '%s' "$line" | sed -n 's/.*"stdin":{"kind":"string","string":"\([^"]*\)"}.*/\1/p')
          if [ -z "$val" ]; then
            val=$(printf '%s' "$line" | sed -n 's/.*"stdin":"\([^"]*\)".*/\1/p')
          fi
          printf '{"type":"result","result":{"status":"ok","outputs":{"result":{"kind":"string","string":"%s"},"json":{"kind":"map","map":{"answer":{"kind":"int","int":42},"nested":{"kind":"map","map":{"label":{"kind":"string","string":"deep-ok"}}}}}}}}\n' "$val"
          ;;
        *)
          printf '{"type":"result","result":{"status":"ok","outputs":{"result":{"kind":"string","string":"ok-val"},"json":{"kind":"map","map":{"answer":{"kind":"int","int":42},"nested":{"kind":"map","map":{"label":{"kind":"string","string":"deep-ok"}}}}}}}}\n'
          ;;
      esac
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
	schemaPath := filepath.Join(dir, "adapter.schema.json")
	schema := `{
  "version": "eusocia.adapter/v1",
  "name": "echo",
  "dialect": "ec",
  "dialect_version": "1",
  "kinds": [{
    "name": "run",
    "requires_label": true,
    "attributes": {
      "fail": {"type": "bool", "required": false},
      "stdin": {"type": "string", "required": false}
    },
    "outputs": [
      {"name": "result", "type": "string", "required": true},
      {"name": "json", "type": "map", "required": false}
    ]
  }],
  "capabilities": {}
}`
	if err := os.WriteFile(schemaPath, []byte(schema), 0o644); err != nil {
		t.Fatal(err)
	}
	return eusocia.AdapterLockfile{
		Version:  eusocia.AdapterVersion,
		Adapters: []eusocia.AdapterLockEntry{{Name: "echo", Dialect: "ec", Command: script, SHA256: digest}},
	}, schemaPath
}

func runAdapterPipeline(t *testing.T, ws string, lf eusocia.AdapterLockfile, schemaPath, src string) eusocia.Receipt {
	t.Helper()
	ir, diags, err := compile.Source("test.eus", []byte(src), compile.Options{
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
	exec := local.NewExecutor(local.LocalOptions{Lockfile: &lf, NoCache: true})
	rec, err := exec.Execute(context.Background(), plan, eusocia.Runtime{WorkDir: ws, HistoryDir: filepath.Join(ws, "hist")})
	if err != nil {
		t.Fatalf("execute error: %v", err)
	}
	return rec
}

func TestAdapterPipeStdinDomainErrorAndNestedPorts(t *testing.T) {
	ws := t.TempDir()
	lf, schemaPath := writeFakeEchoAdapter(t, ws)

	// 1. |> pipe delivers stdout as stdin into BYO adapter.
	pipeSrc := `use ec
pipeline "p" {
  exec "gen" {
    argv = ["printf", "piped-payload"]
  } |> ec.run "consume" {}
  exec "show" {
    after consume
    argv = ["printf", "%s|%s|%s", consume.json.answer, consume.json.nested.label, "${consume.result}"]
  }
}`
	rec := runAdapterPipeline(t, ws, lf, schemaPath, pipeSrc)
	if !rec.Succeeded {
		t.Fatalf("pipe pipeline failed: %+v", rec.Diagnostic.Steps)
	}
	if got := rec.Outputs["root.p.consume.result"].String; got != "piped-payload" {
		t.Fatalf("consume.result = %q, want piped-payload", got)
	}
	if got := rec.Outputs["root.p.show.stdout"].String; got != "42|deep-ok|piped-payload" {
		t.Fatalf("show.stdout = %q, want 42|deep-ok|piped-payload", got)
	}

	// 2. domain_failed surfaces result.Error in StepDiagnostic.Error and Outputs["error"].
	failSrc := `use ec
pipeline "f" {
  ec.run "bad" {
    fail = true
  }
}`
	rec = runAdapterPipeline(t, ws, lf, schemaPath, failSrc)
	if rec.Succeeded || rec.Status != "domain_failed" {
		t.Fatalf("expected domain_failed receipt, got %+v", rec)
	}
	if got := rec.Diagnostic.Steps[0].Error; got != "boom reason" {
		t.Fatalf("StepDiagnostic.Error = %q, want %q", got, "boom reason")
	}
	if got := rec.Outputs["root.f.bad.error"].String; got != "boom reason" {
		t.Fatalf("outputs[error] = %q, want %q", got, "boom reason")
	}
}
