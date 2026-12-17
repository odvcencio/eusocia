// Command eusocia-gen compiles grammar/eusocia.grammar into the deterministic
// compressed gotreesitter blob at internal/parser/eusocia.bin.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/odvcencio/eusocia/grammar"
)

func main() {
	defaultOut := filepath.Join("internal", "parser", "eusocia.bin")
	defaultEBNF := filepath.Join("grammar", "eusocia.ebnf")
	out := flag.String("out", defaultOut, "destination for the generated parser")
	ebnf := flag.String("ebnf", "", "destination for the generated EBNF (defaults to grammar/eusocia.ebnf with the default -out)")
	flag.Parse()

	outPath := *out
	ebnfPath := *ebnf
	if ebnfPath == "" && outPath == defaultOut {
		ebnfPath = defaultEBNF
	}

	_, blob, err := grammar.Compile()
	if err != nil {
		fmt.Fprintf(os.Stderr, "eusocia-gen: compile: %v\n", err)
		os.Exit(1)
	}

	var ebnfData []byte
	if ebnfPath != "" {
		ebnfData, err = grammar.EBNF()
		if err != nil {
			fmt.Fprintf(os.Stderr, "eusocia-gen: generate EBNF: %v\n", err)
			os.Exit(1)
		}
	}

	if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
		fmt.Fprintf(os.Stderr, "eusocia-gen: mkdir %s: %v\n", filepath.Dir(outPath), err)
		os.Exit(1)
	}
	if err := os.WriteFile(outPath, blob, 0644); err != nil {
		fmt.Fprintf(os.Stderr, "eusocia-gen: write %s: %v\n", outPath, err)
		os.Exit(1)
	}
	fmt.Printf("wrote %s (%d bytes, GLR=0)\n", outPath, len(blob))

	if ebnfPath != "" {
		if err := os.MkdirAll(filepath.Dir(ebnfPath), 0755); err != nil {
			fmt.Fprintf(os.Stderr, "eusocia-gen: mkdir EBNF directory %s: %v\n", filepath.Dir(ebnfPath), err)
			os.Exit(1)
		}
		if err := os.WriteFile(ebnfPath, ebnfData, 0644); err != nil {
			fmt.Fprintf(os.Stderr, "eusocia-gen: write EBNF %s: %v\n", ebnfPath, err)
			os.Exit(1)
		}
		fmt.Printf("wrote %s (%d bytes)\n", ebnfPath, len(ebnfData))
	}
}
