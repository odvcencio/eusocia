// Package grammar provides the deterministic Eusocia (GLR=0) grammar,
// generated language and highlight query.
package grammar

import (
	_ "embed"
	"fmt"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammargen"
)

//go:embed eusocia.grammar
var source string

//go:embed highlights.scm
var highlights string

// Source returns the embedded .grammar source.
func Source() string { return source }

// Highlights returns the embedded tree-sitter highlight query.
func Highlights() string { return highlights }

// Load parses the embedded grammar.
func Load() (*grammargen.Grammar, error) {
	g, err := grammargen.ParseGrammarFile(source)
	if err != nil {
		return nil, fmt.Errorf("grammar: parse embedded grammar: %w", err)
	}
	return g, nil
}

// GenerateReport compiles the grammar and returns the full generation report.
func GenerateReport() (*grammargen.GenerateReport, error) {
	g, err := Load()
	if err != nil {
		return nil, err
	}
	report, err := grammargen.GenerateWithReport(g)
	if err != nil {
		return nil, fmt.Errorf("grammar: generate: %w", err)
	}
	return report, nil
}

// Compile returns the generated language and deterministic blob.
//
// It runs GenerateWithReport and asserts GLR=0, then loads the language
// from report.Blob (the ready-to-parse form) rather than relying on
// report.Language, which is not the loaded language used by parsers.
func Compile() (*gotreesitter.Language, []byte, error) {
	report, err := GenerateReport()
	if err != nil {
		return nil, nil, err
	}
	if len(report.Conflicts) != 0 {
		return nil, nil, fmt.Errorf("grammar: expected GLR=0, got %d conflicts: %v", len(report.Conflicts), report.Conflicts)
	}
	lang, err := gotreesitter.LoadLanguage(report.Blob)
	if err != nil {
		return nil, nil, fmt.Errorf("grammar: load language from blob: %w", err)
	}
	return lang, report.Blob, nil
}

// GenerateHighlightQuery returns the generated highlight query for the grammar.
func GenerateHighlightQuery() (string, error) {
	g, err := Load()
	if err != nil {
		return "", err
	}
	return grammargen.GenerateHighlightQuery(g), nil
}
