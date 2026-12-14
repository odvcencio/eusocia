// Command eusocia-gen compiles grammar/eusocia.grammar into the deterministic
// compressed gotreesitter blob at internal/parser/eusocia.bin.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/odvcencio/eusocia/grammar"
)

func main() {
	_, blob, err := grammar.Compile()
	if err != nil {
		fmt.Fprintf(os.Stderr, "eusocia-gen: %v\n", err)
		os.Exit(1)
	}
	outPath := filepath.Join("internal", "parser", "eusocia.bin")
	if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
		fmt.Fprintf(os.Stderr, "eusocia-gen: mkdir: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile(outPath, blob, 0644); err != nil {
		fmt.Fprintf(os.Stderr, "eusocia-gen: write %s: %v\n", outPath, err)
		os.Exit(1)
	}
	fmt.Printf("wrote %s (%d bytes, GLR=0)\n", outPath, len(blob))
}
