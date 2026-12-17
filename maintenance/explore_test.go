package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProofBoundary(t *testing.T) {
	for _, answer := range []string{
		"null",
		`{"why":"this sounds beneficial","commands":["sh"]}`,
		`{"why":"two proposal formats together","moves":{"x":"foo"},"rules":{"source":"x"}}`,
		`{"why":"an untested grammar change","rules":{"source":"x"}}`,
	} {
		if _, err := parseExploration(answer); err == nil {
			t.Fatalf("accepted %s", answer)
		}
	}
	for _, rules := range []map[string]string{
		{"target_specific": `"slurm"`}, {"name\nextras": "identifier"}, {"word": "literal\nextras = []"}, {"source": "repeat(item)"},
	} {
		if _, err := changeGrammar([]byte("rule source = repeat(item)\n"), rules); err == nil {
			t.Fatal(rules)
		}
	}
	if _, err := prepareReference([]example{{Before: "exec \"ok\" {argv=[\"true\"]}", After: "exec \"ok\" {argv=[\"true\"]}"}}); err == nil {
		t.Fatal("recognized syntax earned credit")
	}
}

func TestCrossFileProof(t *testing.T) {
	l := layout{files: map[string]unitFile{}, funcs: map[string]function{}}
	a := "p/large.go"
	b := "p/use.go"
	if err := l.add(a, []byte(`package p
import "strings"
// clean retains its documentation.
func clean(s string) string {return strings.TrimSpace(s)}
// A longer unaffected declaration ensures we also preserve unrelated code.
func unrelated(s string) string { return "retained in the old file: " + s }
func another(s string) string {return "other" +s}
`)); err != nil {
		t.Fatal(err)
	}
	if err := l.add(b, []byte(`package p
func x() string {return clean("x")}
func y() string {return clean("y")}
`)); err != nil {
		t.Fatal(err)
	}
	tiny, _ := l.inventory(5)
	if got, gain := l.inventory(100); gain != 2 || got != "\"p:clean\": \"p/use.go\" (from large.go, -2)\n" || tiny != "" {
		t.Fatalf("ranked inventory: %q", got)
	}
	updates, gain, err := l.relocate(map[string]string{"p:clean": b})
	if err != nil || gain != 2 || len(updates) != 2 || !bytes.Contains(updates[b], []byte("clean retains")) || !bytes.Contains(updates[b], []byte("strings.TrimSpace")) || bytes.Contains(updates[a], []byte("strings")) {
		t.Fatalf("%v %d %s", err, gain, updates)
	}
	for _, bad := range []map[string]string{{"p:clean": "../go.mod"}, {"p:missing": b}, {"p:x": a}, {"p:unrelated": b}} {
		if _, _, err := l.relocate(bad); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
}

func TestBundleRollbackOnConcurrentEdit(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.go"), filepath.Join(dir, "b.go")
	for path, text := range map[string]string{a: "old", b: "my edit"} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	err := replaceAll([]string{a, b}, map[string][]byte{a: []byte("old"), b: []byte("old")}, map[string][]byte{a: []byte("new"), b: []byte("new")})
	if err == nil {
		t.Fatal("expected a stale file error")
	}
	for path, want := range map[string]string{a: "old", b: "my edit"} {
		if got, e := os.ReadFile(path); e != nil || string(got) != want {
			t.Fatalf("%s: %s %v", path, got, e)
		}
	}
}

func TestIndependentAreas(t *testing.T) {
	l := layout{files: map[string]unitFile{}, funcs: map[string]function{}}
	for _, p := range []string{"a", "b"} {
		for file, src := range map[string]string{
			"big.go": "package " + p + "\nfunc helper(){}\n// leave room for the helper in the destination file by keeping this comment\n",
			"use.go": "package " + p + "\nfunc x(){helper()}\nfunc y(){helper()}\n",
		} {
			if err := l.add(p+"/"+file, []byte(src)); err != nil {
				t.Fatal(err)
			}
		}
	}
	areas := l.areas([]byte("grammar eusocia"))
	if len(areas) != 3 || areas[0].Package != "a" || areas[1].Package != "b" || areas[2].Package != "grammar" {
		t.Fatalf("areas %v", areas)
	}
	a := areas[0]
	if bytes.Contains([]byte(a.Design.Body), []byte("b:helper")) {
		t.Fatal("unrelated suggestion")
	}
	answer := `{"why":"group with both callers","moves":{"a:helper":"a/use.go"}}`
	if _, err := a.scopedProposal(answer); err != nil {
		t.Fatal(err)
	}
	ldg := ledger{Seen: map[string]bool{a.fingerprint(): true}}
	for _, other := range areas[1:] {
		if _, err := other.scopedProposal(answer); err == nil {
			t.Fatal("cross-area move")
		}
		if !ldg.ready(other, time.Now()) {
			t.Fatal("unrelated area suppressed")
		}
	}
	if ldg.ready(l.areas([]byte("updated grammar"))[0], time.Now()) {
		t.Fatal("grammar edit reopened a package")
	}
}

func TestBriefExamplesCompile(t *testing.T) {
	for _, src := range []string{singleStep, dependentSteps} {
		if _, err := semantic(src); err != nil {
			t.Fatalf("%s: %v", src, err)
		}
	}
}
