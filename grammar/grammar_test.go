package grammar

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/odvcencio/eusocia/internal/parser"
	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammargen"
)

func mustCompile(t *testing.T) (*gotreesitter.Language, []byte) {
	t.Helper()
	lang, blob, err := Compile()
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if lang == nil {
		t.Fatal("Compile returned nil language")
	}
	if len(blob) == 0 {
		t.Fatal("Compile returned empty blob")
	}
	return lang, blob
}

func parseTree(t *testing.T, lang *gotreesitter.Language, src string) *gotreesitter.Tree {
	t.Helper()
	parser := gotreesitter.NewParser(lang)
	tree, err := parser.Parse([]byte(src))
	if err != nil {
		t.Fatalf("parse: %v\nsource:\n%s", err, src)
	}
	if tree == nil {
		t.Fatalf("parse returned nil tree\nsource:\n%s", src)
	}
	t.Cleanup(tree.Release)
	return tree
}

func assertCleanParse(t *testing.T, lang *gotreesitter.Language, label, src string) {
	t.Helper()
	tree := parseTree(t, lang, src)
	root := tree.RootNode()
	if root.HasErrorOrMissing() {
		t.Fatalf("%s: expected clean parse, got HasErrorOrMissing=true\nsource:\n%s", label, src)
	}
}

func summarizeConflicts(report *grammargen.GenerateReport) string {
	if report == nil || report.Language == nil {
		return "<no report>"
	}
	names := report.Language.SymbolNames
	groups := map[string]int{}
	for _, c := range report.Conflicts {
		ln := "?"
		if c.LookaheadSym >= 0 && c.LookaheadSym < len(names) {
			ln = names[c.LookaheadSym]
		}
		groups[fmt.Sprintf("kind=%d lookahead=%s resolution=%s", c.Kind, ln, c.Resolution)]++
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s x%d", k, groups[k]))
	}
	return strings.Join(parts, "; ")
}

func TestGrammarZeroConflicts(t *testing.T) {
	report, err := GenerateReport()
	if err != nil {
		t.Fatalf("GenerateReport: %v", err)
	}
	if len(report.Conflicts) != 0 {
		t.Fatalf("expected GLR=0 (no conflicts), got %d: %s", len(report.Conflicts), summarizeConflicts(report))
	}

	lang, _ := mustCompile(t)
	if lang.ExternalTokenCount != 0 {
		t.Fatalf("expected zero external tokens, got %d", lang.ExternalTokenCount)
	}
}

func TestCompileDeterministic(t *testing.T) {
	lang1, blob1 := mustCompile(t)
	lang2, blob2 := mustCompile(t)

	if !bytes.Equal(blob1, blob2) {
		t.Fatalf("blobs differ across compilations: %d vs %d bytes", len(blob1), len(blob2))
	}

	// Both loaded languages must parse cleanly.
	assertCleanParse(t, lang1, "first compilation", `stage "x" { retry 2 }`)
	assertCleanParse(t, lang2, "second compilation", `stage "x" { retry 2 }`)
}

var exampleFixtures = []string{
	"perf.eus",
	"release.eus",
	"ci.eus",
	"repair.eus",
	"repositories.eus",
	"polyglot.eus",
	"sunset_example.eus",
}

func TestExampleFixturesParse(t *testing.T) {
	lang, _ := mustCompile(t)
	for _, name := range exampleFixtures {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join("..", "testdata", "examples", name)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read fixture: %v", err)
			}
			assertCleanParse(t, lang, name, string(data))
		})
	}
}

func TestFeatureSnippetsParse(t *testing.T) {
	lang, _ := mustCompile(t)
	snippets := map[string]string{
		"defaults without kind":      `defaults { retries = 2 }`,
		"defaults string kind":       `defaults "worker" { retries = 2 }`,
		"defaults identifier kind":   `defaults worker { retries = 2 }`,
		"after multiple top level":   `after a, b`,
		"after bracketed single":     `after [build]`,
		"after bracketed multiline":  "stage \"x\" {\n  after [\n    build,\n    test\n  ]\n}",
		"after multiple in block":    "stage \"x\" {\n  after a, b\n}",
		"retry bare":                 "stage \"x\" {\n  retry 2\n}",
		"retry with backoff":         "stage \"x\" {\n  retry 2 backoff 5s\n}",
		"retry with fallback":        "stage \"x\" {\n  retry 2 backoff 5s fallback model(\"backup\")\n}",
		"comparisons":                `value = a < 1 || b <= 2 && c >= 3 && d != 4`,
		"equality and unary not":     `value = !(a == b)`,
		"kebab identifier":           "stage \"x\" {\n  task = exec-mode\n}",
		"for loop":                   "for repo in repos {\n  working_dir = repo\n}",
		"loop until":                 "loop \"x\" {\n  retry 1\n} until state.ok",
		"pipe fan out":               `argv = rust.cargo |> py.uv |> [bun.run, verify] |> join`,
		"duration money and decimal": "stage \"x\" {\n  timeout = 30m\n  budget = $0.50\n  score = 0.95\n}",
		"multiline and raw command":  "stage \"x\" {\n  command = `go test ./...`\n  notes = \"\"\"hello\nworld\"\"\"\n}",
		"lifecycle retention":        "lifecycle {\n  version = \"2026.12\"\n  retention {\n    keep_detailed_runs = 20\n  }\n}",
		"scatter named arguments":    "scatter \"fanout\"(max = 8, from = scope.slices) {\n  stage \"s\" {}\n}",
		"param fn and template":      "param owner: string = \"m31labs\"\nfn ready(repo: string) -> bool = repo != \"\"\ntemplate each(repo: string) {\n  stage \"audit\" {}\n}",
		"use declarations":           "use rust\nuse py\nuse bun",
		"comment forms":              "# hash comment\n// slash comment\nstage \"x\" {}",
	}
	for label, src := range snippets {
		t.Run(label, func(t *testing.T) {
			assertCleanParse(t, lang, label, src)
		})
	}
}

func TestNegativeSyntax(t *testing.T) {
	lang, _ := mustCompile(t)
	cases := map[string]string{
		"unclosed brace":               "swarm \"x\" {\n  stage \"y\" {\n",
		"unclosed top brace":           `swarm "x" {`,
		"missing attribute RHS":        "stage \"x\" {\n  model =\n}",
		"missing attribute RHS at EOF": `model =`,
	}
	for label, src := range cases {
		t.Run(label, func(t *testing.T) {
			tree := parseTree(t, lang, src)
			root := tree.RootNode()
			if !root.HasErrorOrMissing() {
				t.Fatalf("%s: expected HasErrorOrMissing=true\nsource:\n%s", label, src)
			}
		})
	}
}

func TestHighlightsMatchGrammar(t *testing.T) {
	lang, _ := mustCompile(t)
	query := Highlights()
	if strings.TrimSpace(query) == "" {
		t.Fatal("Highlights() is empty")
	}
	for _, capture := range []string{"@comment", "@string", "@number", "@keyword", "@type", "@function"} {
		if !strings.Contains(query, capture) {
			t.Fatalf("highlights missing capture %s", capture)
		}
	}
	symbols := map[string]bool{}
	for _, name := range lang.SymbolNames {
		symbols[name] = true
	}
	nodeRe := regexp.MustCompile(`\(([a-z][a-z0-9_]*)`)
	for _, m := range nodeRe.FindAllStringSubmatch(query, -1) {
		if !symbols[m[1]] {
			t.Errorf("highlights refer to unknown node type %q", m[1])
		}
	}
}

func TestEmbeddedGrammarMatchesSource(t *testing.T) {
	lang, generated := mustCompile(t)
	embedded := parser.Blob()
	if !bytes.Equal(embedded, generated) {
		t.Fatal("stale embedded grammar: run go run ./cmd/eusocia-gen from the repository root")
	}
	if _, err := gotreesitter.NewHighlighter(lang, Highlights()); err != nil {
		t.Fatalf("compile highlights.scm against the release grammar: %v", err)
	}
	for _, src := range []string{
		"exec \"x\" { timeout = 1d2h3m4.5s retry 2 backoff 0.5s }",
		"let a = 2µs let b = 3μs let c = 50us",
		"template probe(name: string, wait: duration,) {}",
		"fn ready(x: list<string,>,) -> bool = true",
	} {
		assertCleanParse(t, lang, "release grammar", src)
	}
}
