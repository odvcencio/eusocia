package compiler_test

import (
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/adapter/stdio"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/dialect/core"
)

func testFWDialect() eusocia.Dialect {
	return stdio.ManifestDialect(eusocia.AdapterManifest{
		Version:        eusocia.AdapterVersion,
		Name:           "fw",
		Dialect:        "fw",
		DialectVersion: "1",
		Kinds: []eusocia.AdapterKindManifest{
			{
				Name:          "eval",
				RequiresLabel: true,
				Attributes: map[string]eusocia.AdapterAttrManifest{
					"code": {Type: "string", Required: true},
				},
				Outputs: []eusocia.AdapterPortManifest{
					{Name: "result", Type: "string", Required: true},
					{Name: "json", Type: "map", Required: false},
				},
			},
			{
				Name:          "bare",
				RequiresLabel: true,
			},
		},
	})
}

func TestOutputPortValidation(t *testing.T) {
	dialects := []eusocia.Dialect{core.Dialect(), testFWDialect()}

	// Valid 2-segment, implicit aliases (ok, stdout, error), and 3-segment nested ref.
	validSrc := `use fw
pipeline "ok" {
  fw.eval "calc" { code = "1" }
  exec "use_it" {
    after calc
    argv = ["printf", "%s %s %s %s", calc.result, calc.stdout, calc.ok, calc.json.answer]
  }
}`
	if _, diags, err := compile.Source("valid.eus", []byte(validSrc), compile.Options{Dialects: dialects}); err != nil {
		t.Fatalf("compile valid: %v", err)
	} else if eusocia.HasErrors(diags) {
		t.Fatalf("unexpected error diagnostics for valid ports: %+v", diags)
	}

	// Typo emits EUS1205 with suggestion.
	badSrc := `use fw
pipeline "bad" {
  fw.eval "calc" { code = "1" }
  exec "use_it" {
    after calc
    argv = ["printf", "%s", calc.reslut]
  }
}`
	_, diags, err := compile.Source("bad.eus", []byte(badSrc), compile.Options{Dialects: dialects})
	if err != nil {
		t.Fatalf("compile bad: %v", err)
	}
	found := false
	for _, d := range diags {
		if d.Code == "EUS1205" {
			found = true
			if !strings.Contains(d.Hint, "result") {
				t.Errorf("EUS1205 hint = %q, want suggestion for 'result'", d.Hint)
			}
		}
	}
	if !found {
		t.Fatalf("expected EUS1205 diagnostic for unknown port calc.reslut, got: %+v", diags)
	}

	// Kind with zero declared outputs is skipped.
	bareSrc := `use fw
pipeline "bare_ok" {
  fw.bare "b" {}
  exec "use_b" {
    after b
    argv = ["printf", "%s", b.anything]
  }
}`
	if _, diags, err := compile.Source("bare.eus", []byte(bareSrc), compile.Options{Dialects: dialects}); err != nil {
		t.Fatalf("compile bare: %v", err)
	} else if eusocia.HasErrors(diags) {
		t.Fatalf("unexpected error diagnostics for kind with no declared outputs: %+v", diags)
	}
}
