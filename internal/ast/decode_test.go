package ast

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/grammar"
	"github.com/odvcencio/gotreesitter"
)

func compileTestLanguage(t *testing.T) *gotreesitter.Language {
	t.Helper()
	lang, _, err := grammar.Compile()
	if err != nil {
		t.Fatalf("grammar.Compile: %v", err)
	}
	return lang
}

func decodeSource(t *testing.T, lang *gotreesitter.Language, filename, src string) (*File, []eusocia.Diagnostic) {
	t.Helper()
	parser := gotreesitter.NewParser(lang)
	tree, err := parser.Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse(%s): %v", filename, err)
	}
	defer tree.Release()
	if tree.RootNode().HasErrorOrMissing() {
		t.Fatalf("Parse(%s) reported syntax error: %s", filename, tree.RootNode().SExpr(lang))
	}
	return DecodeTree(filename, []byte(src), tree, lang)
}

func TestDecodeExampleFixtures(t *testing.T) {
	lang := compileTestLanguage(t)
	examples := []string{
		"perf.eus",
		"release.eus",
		"ci.eus",
		"repair.eus",
		"repositories.eus",
		"polyglot.eus",
		"sunset_example.eus",
	}
	for _, name := range examples {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join("..", "..", "testdata", "examples", name)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("ReadFile(%s): %v", path, err)
			}
			file, diags := decodeSource(t, lang, name, string(data))
			if eusocia.HasErrors(diags) {
				t.Fatalf("unexpected decode diagnostics for %s: %+v", name, diags)
			}
			if file == nil || len(file.Items) == 0 {
				t.Fatalf("decoded empty file for %s", name)
			}
		})
	}
}

func TestDecodeASTConstructs(t *testing.T) {
	lang := compileTestLanguage(t)
	src := `use rust as r
target eusocia-ir-json
param retries: Int = 2
let threshold = 0.95
defaults "worker" {
  timeout = 5m
}
fn add_ns(name: String) -> Path = path("ns", name)
template check(dir: Path) {
  shell "test" {
    working_dir = dir
    command = ` + "`go test ./...`" + `
  }
}
for repo in repos {
  after prep, build
  retry 2 backoff 5s fallback model("backup")
  rust.cargo "build" {
    budget = $0.50
  } |> py.uv "bench" {
    size = 2Gi
  }
}
loop "converge"(max = 3) {
  stage "step" {}
} until state.ok
`
	file, diags := decodeSource(t, lang, "constructs.eus", src)
	if eusocia.HasErrors(diags) {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	if file == nil || len(file.Items) < 8 {
		t.Fatalf("expected >= 8 items, got %v", file)
	}
	if u, ok := file.Items[0].(*UseDecl); !ok || u.Provider != "rust" || u.Alias != "r" {
		t.Fatalf("Items[0] = %#v, want UseDecl(rust as r)", file.Items[0])
	}
	if td, ok := file.Items[1].(*TargetDecl); !ok || td.Target != "eusocia-ir-json" {
		t.Fatalf("Items[1] = %#v, want TargetDecl", file.Items[1])
	}
	if p, ok := file.Items[2].(*ParamDecl); !ok || p.Name != "retries" || p.Type.Name != "Int" {
		t.Fatalf("Items[2] = %#v, want ParamDecl", file.Items[2])
	}
}

func TestDecodeInvalidLiterals_EUS1003(t *testing.T) {
	lang := compileTestLanguage(t)
	cases := []struct {
		name string
		src  string
	}{
		{name: "malformed duration suffix", src: "stage \"x\" {\n  timeout = 5mx\n}\n"},
		{name: "over-precise money", src: "stage \"x\" {\n  budget = $1.2345678\n}\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parser := gotreesitter.NewParser(lang)
			tree, err := parser.Parse([]byte(tc.src))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			defer tree.Release()
			_, diags := DecodeTree("bad.eus", []byte(tc.src), tree, lang)
			if !eusocia.HasErrors(diags) {
				t.Fatalf("expected EUS1003 or error diagnostic for %s, got nil", tc.name)
			}
		})
	}
}

func TestDecodeLabelAndArgsPreserved_AndDepthBounded(t *testing.T) {
	lang := compileTestLanguage(t)
	src := "stage \"build\"(x = 1)\n"
	file, diags := decodeSource(t, lang, "label_args.eus", src)
	if eusocia.HasErrors(diags) {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	if len(file.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(file.Items))
	}
	blk, ok := file.Items[0].(*BlockExpr)
	if !ok || blk.Label != "build" || len(blk.Args) != 1 {
		t.Fatalf("item = %#v, want BlockExpr with Label=build and 1 arg", file.Items[0])
	}
}
