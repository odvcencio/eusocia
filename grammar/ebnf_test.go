package grammar

import (
	"bytes"
	_ "embed"
	"testing"
)

//go:embed eusocia.ebnf
var embeddedEBNF []byte

func TestEBNFIsUpToDate(t *testing.T) {
	generated, err := EBNF()
	if err != nil {
		t.Fatalf("EBNF() failed: %v", err)
	}

	if !bytes.Equal(embeddedEBNF, generated) {
		t.Fatal("eusocia.ebnf is stale: it does not match EBNF() output")
	}

	for _, required := range []string{"after_clause", "identifier"} {
		if !bytes.Contains(generated, []byte(required)) {
			t.Errorf("EBNF() output is missing %q", required)
		}
	}
}
