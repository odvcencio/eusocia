package compile

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/target/githubactions"
	"github.com/odvcencio/eusocia/target/irjson"
	"github.com/odvcencio/eusocia/target/local"
)

func examplePath(name string) string {
	return filepath.Join("..", "testdata", "examples", name)
}

func assertNoErrors(t *testing.T, diags []eusocia.Diagnostic) {
	t.Helper()
	if eusocia.HasErrors(diags) {
		parts := make([]string, 0, len(diags))
		for _, d := range diags {
			parts = append(parts, d.Format())
		}
		t.Fatalf("unexpected error diagnostics:\n%s", strings.Join(parts, "\n"))
	}
}

func hasCode(diags []eusocia.Diagnostic, code string) (eusocia.Diagnostic, bool) {
	for _, d := range diags {
		if d.Code == code {
			return d, true
		}
	}
	return eusocia.Diagnostic{}, false
}

func TestFileExamples(t *testing.T) {
	for _, name := range []string{"ci.eus", "release.eus", "repair.eus", "repositories.eus"} {
		t.Run(name, func(t *testing.T) {
			path := examplePath(name)

			ir, diags, err := File(path, Options{})
			if err != nil {
				t.Fatalf("File(%s): %v", path, err)
			}
			if ir == nil {
				t.Fatalf("File(%s) returned nil IR, diags: %v", path, diags)
			}
			assertNoErrors(t, diags)

			if ir.Metadata.SourceDigest == "" {
				t.Errorf("Metadata.SourceDigest is empty, want populated SHA-256 hex digest")
			}
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			sum := sha256.Sum256(src)
			if want := hex.EncodeToString(sum[:]); ir.Metadata.SourceDigest != want {
				t.Errorf("Metadata.SourceDigest = %q, want %q", ir.Metadata.SourceDigest, want)
			}
		})
	}
}

func TestSourceWithIRJSONTargetName(t *testing.T) {
	path := examplePath("ci.eus")
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	ir, diags, err := Source(path, src, Options{TargetName: "eusocia-ir-json"})
	if err != nil {
		t.Fatalf("Source: %v", err)
	}
	if ir == nil {
		t.Fatalf("Source returned nil IR, diags: %v", diags)
	}
	assertNoErrors(t, diags)
	if ir.Metadata.SourceDigest == "" {
		t.Error("Metadata.SourceDigest is empty")
	}
}

func TestSourceSyntaxErrorReturnsDiagnostics(t *testing.T) {
	ir, diags, err := Source("bad.eus", []byte("pipeline \"p\" {\n  stage \"s\" {\n"), Options{})
	if err != nil {
		t.Fatalf("Source: %v", err)
	}
	if ir != nil {
		t.Errorf("Source returned IR %v, want nil on syntax errors", ir)
	}
	if !eusocia.HasErrors(diags) {
		t.Fatalf("expected syntax error diagnostics, got: %v", diags)
	}
	if _, ok := hasCode(diags, "EUS1001"); !ok {
		if _, ok := hasCode(diags, "EUS1002"); !ok {
			t.Errorf("expected EUS1001 or EUS1002, got: %v", diags)
		}
	}
}

func TestSunsetExample(t *testing.T) {
	path := examplePath("sunset_example.eus")

	_, diags, err := File(path, Options{})
	if err != nil {
		t.Fatalf("File without AllowSunset: %v", err)
	}
	d, ok := hasCode(diags, "EUS1702")
	if !ok {
		t.Fatalf("expected EUS1702 without AllowSunset, got: %v", diags)
	}
	if d.Severity != eusocia.SeverityError {
		t.Errorf("EUS1702 severity = %q, want %q", d.Severity, eusocia.SeverityError)
	}
	if !eusocia.HasErrors(diags) {
		t.Errorf("expected error diagnostics without AllowSunset, got: %v", diags)
	}

	ir, diags, err := File(path, Options{AllowSunset: true})
	if err != nil {
		t.Fatalf("File with AllowSunset: %v", err)
	}
	if ir == nil {
		t.Fatalf("File with AllowSunset returned nil IR, diags: %v", diags)
	}
	assertNoErrors(t, diags)
	if ir.Lifecycle == nil {
		t.Fatal("expected lifecycle config in IR")
	}
	if ir.Lifecycle.Status != eusocia.LifecycleSunset {
		t.Errorf("Lifecycle.Status = %q, want %q", ir.Lifecycle.Status, eusocia.LifecycleSunset)
	}
}

func TestPolyglotWithAdapterSchemas(t *testing.T) {
	manifests := []struct {
		name     string
		manifest eusocia.AdapterManifest
	}{
		{
			name: "rust",
			manifest: eusocia.AdapterManifest{
				Version: eusocia.AdapterVersion, Name: "rust-adapter", Dialect: "rust", DialectVersion: "1",
				Kinds: []eusocia.AdapterKindManifest{{
					Name: "cargo", RequiresLabel: true,
					Attributes: map[string]eusocia.AdapterAttrManifest{
						"package": {Type: "string"},
						"profile": {Type: "string"},
						"outputs": {Type: "map<string,artifact>"},
					},
					Outputs: []eusocia.AdapterPortManifest{{Name: "bin", Type: "artifact"}},
				}},
			},
		},
		{
			name: "py",
			manifest: eusocia.AdapterManifest{
				Version: eusocia.AdapterVersion, Name: "py-adapter", Dialect: "py", DialectVersion: "1",
				Kinds: []eusocia.AdapterKindManifest{{
					Name: "uv", RequiresLabel: true,
					Attributes: map[string]eusocia.AdapterAttrManifest{
						"script":  {Type: "string"},
						"python":  {Type: "string"},
						"input":   {Type: "artifact"},
						"outputs": {Type: "map<string,artifact>"},
					},
					Outputs: []eusocia.AdapterPortManifest{{Name: "metrics", Type: "artifact"}},
				}},
			},
		},
		{
			name: "bun",
			manifest: eusocia.AdapterManifest{
				Version: eusocia.AdapterVersion, Name: "bun-adapter", Dialect: "bun", DialectVersion: "1",
				Kinds: []eusocia.AdapterKindManifest{{
					Name: "run", RequiresLabel: true,
					Attributes: map[string]eusocia.AdapterAttrManifest{
						"argv": {Type: "list<string>"},
					},
				}},
			},
		},
	}

	dir := t.TempDir()
	schemas := make([]string, 0, len(manifests))
	for _, tc := range manifests {
		subdir := filepath.Join(dir, tc.name)
		if err := os.MkdirAll(subdir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", subdir, err)
		}
		data, err := json.MarshalIndent(tc.manifest, "", "  ")
		if err != nil {
			t.Fatalf("marshal %s manifest: %v", tc.name, err)
		}
		path := filepath.Join(subdir, "adapter.schema.json")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		schemas = append(schemas, path)
	}

	ir, diags, err := File(examplePath("polyglot.eus"), Options{AdapterSchemas: schemas})
	if err != nil {
		t.Fatalf("File polyglot.eus: %v", err)
	}
	if ir == nil {
		t.Fatalf("File polyglot.eus returned nil IR, diags: %v", diags)
	}
	assertNoErrors(t, diags)
	if ir.Metadata.SourceDigest == "" {
		t.Error("Metadata.SourceDigest is empty")
	}
}

func TestParseSExpr(t *testing.T) {
	path := examplePath("ci.eus")
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	sexpr, diags, err := ParseSExpr(path, src)
	if err != nil {
		t.Fatalf("ParseSExpr: %v", err)
	}
	assertNoErrors(t, diags)
	if sexpr == "" {
		t.Fatal("ParseSExpr returned empty string")
	}
	if !strings.Contains(sexpr, "source") {
		t.Errorf("ParseSExpr %q does not contain root %q", sexpr, "source")
	}
}

func TestFormatAndCheckFormat(t *testing.T) {
	src := []byte("pipeline \"p\" {\nstage \"s\" {}\n}\n")

	formatted, err := Format(src)
	if err != nil {
		t.Fatalf("Format: %v", err)
	}
	if len(formatted) == 0 {
		t.Fatal("Format returned empty output")
	}
	if !strings.Contains(string(formatted), "  stage") {
		t.Errorf("formatted output %q does not indent the stage block", formatted)
	}

	ok, err := CheckFormat(src)
	if err != nil {
		t.Fatalf("CheckFormat(unformatted): %v", err)
	}
	if ok {
		t.Errorf("CheckFormat(%q) = true, want false", src)
	}

	ok, err = CheckFormat(formatted)
	if err != nil {
		t.Fatalf("CheckFormat(formatted): %v", err)
	}
	if !ok {
		t.Errorf("CheckFormat(%q) = false, want true", formatted)
	}

	again, err := Format(formatted)
	if err != nil {
		t.Fatalf("Format(formatted): %v", err)
	}
	if !bytes.Equal(again, formatted) {
		t.Errorf("Format is not idempotent:\nfirst:  %q\nsecond: %q", formatted, again)
	}
}

func TestExplainTextAndJSON(t *testing.T) {
	ir, diags, err := File(examplePath("release.eus"), Options{})
	if err != nil {
		t.Fatalf("File: %v", err)
	}
	if ir == nil {
		t.Fatalf("File returned nil IR, diags: %v", diags)
	}
	assertNoErrors(t, diags)

	text, err := ExplainText(ir)
	if err != nil {
		t.Fatalf("ExplainText: %v", err)
	}
	if text == "" {
		t.Fatal("ExplainText returned empty string")
	}
	if !strings.Contains(text, "Pipeline:") {
		t.Errorf("ExplainText %q does not contain %q", text, "Pipeline:")
	}

	data, err := ExplainJSON(ir)
	if err != nil {
		t.Fatalf("ExplainJSON: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("ExplainJSON returned empty output")
	}
	var report struct {
		Pipeline     string `json:"pipeline"`
		SemanticHash string `json:"semantic_hash"`
	}
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatalf("ExplainJSON produced invalid JSON: %v\n%s", err, data)
	}
	wantHash, err := ir.SemanticHash()
	if err != nil {
		t.Fatalf("SemanticHash: %v", err)
	}
	if report.SemanticHash != wantHash {
		t.Errorf("ExplainJSON semantic_hash = %q, want %q", report.SemanticHash, wantHash)
	}
}

func TestEmitIRJSONRoundTrip(t *testing.T) {
	ir, diags, err := File(examplePath("ci.eus"), Options{})
	if err != nil {
		t.Fatalf("File: %v", err)
	}
	if ir == nil {
		t.Fatalf("File returned nil IR, diags: %v", diags)
	}
	assertNoErrors(t, diags)

	wantHash, err := ir.SemanticHash()
	if err != nil {
		t.Fatalf("SemanticHash: %v", err)
	}

	var buf bytes.Buffer
	emitDiags, err := EmitIRJSON(ir, &buf)
	if err != nil {
		t.Fatalf("EmitIRJSON: %v", err)
	}
	assertNoErrors(t, emitDiags)
	if buf.Len() == 0 {
		t.Fatal("EmitIRJSON wrote no output")
	}

	decoded, err := irjson.Decode(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("irjson.Decode: %v", err)
	}
	if decoded == nil {
		t.Fatal("irjson.Decode returned nil IR")
	}
	gotHash, err := decoded.SemanticHash()
	if err != nil {
		t.Fatalf("decoded SemanticHash: %v", err)
	}
	if gotHash != wantHash {
		t.Errorf("round-trip SemanticHash = %q, want %q", gotHash, wantHash)
	}

	// The generic Emit driver must agree with EmitIRJSON.
	var buf2 bytes.Buffer
	emitDiags, err = Emit(ir, irjson.NewTarget(), irjson.NewEmitter(), &buf2)
	if err != nil {
		t.Fatalf("Emit: %v", err)
	}
	assertNoErrors(t, emitDiags)
	decoded2, err := irjson.Decode(bytes.NewReader(buf2.Bytes()))
	if err != nil {
		t.Fatalf("irjson.Decode (Emit): %v", err)
	}
	gotHash2, err := decoded2.SemanticHash()
	if err != nil {
		t.Fatalf("decoded (Emit) SemanticHash: %v", err)
	}
	if gotHash2 != wantHash {
		t.Errorf("Emit round-trip SemanticHash = %q, want %q", gotHash2, wantHash)
	}
}

func TestResolveTargetAndEmitTarget(t *testing.T) {
	tGHA, err := resolveTarget(Options{TargetName: githubactions.TargetID})
	if err != nil || tGHA == nil || tGHA.ID() != githubactions.TargetID {
		t.Fatalf("resolveTarget(github-actions) = %v, %v", tGHA, err)
	}
	tLocal, err := resolveTarget(Options{TargetName: local.TargetID})
	if err != nil || tLocal == nil || tLocal.ID() != local.TargetID {
		t.Fatalf("resolveTarget(local-shell) = %v, %v", tLocal, err)
	}

	ir, diags, err := File(examplePath("ci.eus"), Options{TargetName: githubactions.TargetID})
	if err != nil {
		t.Fatalf("File: %v", err)
	}
	assertNoErrors(t, diags)

	var yamlOut bytes.Buffer
	emitDiags, err := EmitTarget(ir, githubactions.TargetID, &yamlOut)
	if err != nil {
		t.Fatalf("EmitTarget(github-actions): %v", err)
	}
	assertNoErrors(t, emitDiags)
	if !strings.Contains(yamlOut.String(), "jobs:") {
		t.Errorf("expected GitHub Actions YAML with jobs:, got:\n%s", yamlOut.String())
	}

	if _, err := EmitTarget(ir, local.TargetID, &bytes.Buffer{}); err == nil {
		t.Error("expected EmitTarget(local-shell) to fail for execution target")
	}
}
