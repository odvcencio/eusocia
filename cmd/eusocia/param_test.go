package main

import "testing"

func TestParseCLIParamValue_RejectsTrailingTokens(t *testing.T) {
	valid := []string{
		`{"env":"prod","count":2}`,
		`["a","b"]`,
		`42`,
		`true`,
		`hello`,
	}
	for _, in := range valid {
		if _, err := parseCLIParamValue(in); err != nil {
			t.Fatalf("parseCLIParamValue(%q) unexpected error: %v", in, err)
		}
	}

	invalid := []string{
		`{"env":"prod"} trailing`,
		`[1,2] [3]`,
		`{"env":"prod"} 123`,
	}
	for _, in := range invalid {
		if v, err := parseCLIParamValue(in); err == nil {
			t.Fatalf("parseCLIParamValue(%q) unexpectedly succeeded with %+v", in, v)
		}
	}
}
