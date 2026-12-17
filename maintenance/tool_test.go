package main

import (
	"strings"
	"testing"
)

type testToolOutput struct {
	Name    string `json:"name"`
	Count   int    `json:"count"`
	Enabled bool   `json:"enabled"`
}

func TestDecodeToolAcceptsFlatObject(t *testing.T) {
	var got testToolOutput
	err := decodeTool([]byte(`{"name":"scout","count":3,"enabled":true}`), &got)
	if err != nil {
		t.Fatalf("decodeTool returned an error: %v", err)
	}
	want := testToolOutput{Name: "scout", Count: 3, Enabled: true}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestDecodeToolRejectsInvalidInputs(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{name: "duplicate key", raw: `{"name":"one","\u006eame":"two"}`},
		{name: "unknown field", raw: `{"name":"scout","extra":1}`},
		{name: "trailing object", raw: `{"name":"scout"} {}`},
		{name: "trailing value", raw: `{"name":"scout"} true`},
		{name: "array root", raw: `[]`},
		{name: "null root", raw: `null`},
		{name: "nested object", raw: `{"name":{"nested":"value"}}`},
		{name: "nested array", raw: `{"name":["value"]}`},
		{name: "malformed JSON", raw: `{"name":`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got testToolOutput
			if err := decodeTool([]byte(tc.raw), &got); err == nil {
				t.Fatalf("decodeTool(%q) succeeded, want an error", tc.raw)
			}
		})
	}
}

func TestDecodeToolEnforcesSizeLimit(t *testing.T) {
	raw := `{"name":"` + strings.Repeat("x", maxToolOutputBytes) + `"}`
	var got testToolOutput
	if err := decodeTool([]byte(raw), &got); err == nil {
		t.Fatal("decodeTool succeeded for oversized input")
	}
}

func TestDecodeToolRequiresStructPointer(t *testing.T) {
	var got *testToolOutput
	if err := decodeTool([]byte(`{}`), got); err == nil {
		t.Fatal("decodeTool accepted a nil pointer")
	}
	if err := decodeTool([]byte(`{}`), testToolOutput{}); err == nil {
		t.Fatal("decodeTool accepted a non-pointer target")
	}
}
