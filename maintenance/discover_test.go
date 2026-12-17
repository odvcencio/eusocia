package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDiscoverSafeBoundaries(t *testing.T) {
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`return strings.TrimSpace(x)`, true},
		{`if x=="" {return "default"}; return x`, true},
		{`return os.Getenv(x)`, false},
		{`go os.Chdir(x);return x`, false},
		{`return other(x)`, false},
		{`return systemSecret`, false},
		{`return global`, false},
		{`global = x; return x`, false},
		{`global := x; return global`, true},
	} {
		src := `package p
 import("os";"strings")
 func test(x string)string{` + tc.body + `}
 var global string`
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", src, 0)
		if err != nil {
			t.Fatal(err)
		}
		var g goal
		if g.eligible(f, f.Decls[1].(*ast.FuncDecl)) != tc.ok {
			t.Fatalf("wrong eligibility: %s", tc.body)
		}
	}
}

func TestReplayCoverageVectors(t *testing.T) {
	g := goal{Package: "p", Name: "decode", Args: []string{"string", "int64"}, Result: "bool", HasError: true}
	src, err := g.table(`[{"name":"odd input","args":["\";panic(1)//",-1],"want":false},{"name":"invalid","args":["",2],"error":true}]`)
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), "x_test.go", src, 0)
	if err != nil || len(f.Decls) != 2 || len(f.Imports) != 1 {
		t.Fatalf("invalid test: %s", src)
	}
	for _, raw := range []string{`[]`, `[{"name":"bad","args":[12,1],"want":true}]`, `[{"name":"bad","args":["a",1.1],"want":true}]`, `[{"name":"missing","args":["ok",1]}]`} {
		if _, err = g.table(raw); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestOneFunctionOnly(t *testing.T) {
	h := "package p\nfunc keep(){}\n"
	fn := "func lookup(s string) bool {return s==\"\"}"
	b := []byte(h + fn + "\n")
	g := goal{File: "lookup.go", Name: "lookup", Start: len(h), End: len(h) + len(fn), Signal: signal{Kind: "go-test"}}
	newCode, err := g.render(`func lookup(s string) bool {return s!=""}`, b)
	if err != nil || !bytes.HasPrefix(newCode, []byte(h)) {
		t.Fatalf("%s: %v", newCode, err)
	}
	for _, bad := range []string{fn + "\nfunc extra(){}", `func lookup(s string) bool {return os.Chdir(s)==nil}`, `func lookup(s string) int {return 1}`} {
		if _, err = g.render(bad, b); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
func TestFreshTestDoesNotReplaceEdits(t *testing.T) {
	file := filepath.Join(t.TempDir(), "new_test.go")
	if err := publish(file, nil, []byte("mine")); err != nil {
		t.Fatal(err)
	}
	if err := publish(file, nil, []byte("second")); err == nil {
		t.Fatal("overwrote a test")
	}
	got, _ := os.ReadFile(file)
	if string(got) != "mine" {
		t.Fatal("changed file")
	}
}

func TestAllowance(t *testing.T) {
	root := t.TempDir()
	g := goal{Signal: signal{Target: "a.go#A"}, SourceHash: "x"}
	for range allowance / 2 {
		d, err := os.MkdirTemp(root, "pass-")
		if err != nil {
			t.Fatal(err)
		}
		g.SourceHash = digest([]byte(d))
		if err := reserve(d, g); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.MkdirTemp(root, "pass-last")
	if err != nil {
		t.Fatal(err)
	}
	if reserve(dir, g) == nil {
		t.Fatal("over budget")
	}
	t.Setenv("PATH", t.TempDir())
	if err := probe(dir); err != nil {
		t.Fatal(err)
	}
	var obs observation
	if err := readJSON(filepath.Join(dir, "scan.json"), &obs); err != nil || obs.Reason != "daily request limit" || len(obs.Candidates) != 0 {
		t.Fatalf("expected idle pass, got %+v, %v", obs, err)
	}
	if err := finish(dir); err != nil {
		t.Fatal(err)
	}
	l, err := loadLedger(dir, time.Now().Add(24*time.Hour))
	if err != nil || l.Requests != 0 || l.Tried[g.key()].IsZero() {
		t.Fatalf("incorrect day rollover: %+v %v", l, err)
	}
}

func TestCoverageMeasurement(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "profile")
	if err := os.WriteFile(f, []byte("mode: set\n"+module+"/a.go:3.1,3.8 2 0\n"+module+"/a.go:4.1,5.1 3 1\n"+module+"/a.go:8.1,9.3 4 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	parsed, err := coverage(f)
	if err != nil {
		t.Fatal(err)
	}
	g := goal{First: 2, Last: 6}
	n, m, lines := g.measure(parsed["a.go"])
	if n != 5 || m != 2 || len(lines) != 1 || lines[0] != 2 {
		t.Fatalf("%d %d %v", n, m, lines)
	}
	if matchedFailure([]string{"TestEmbedded", "TestEncodeCases"}, "Encode") != "TestEncodeCases" {
		t.Fatal("missed failing test")
	}
}

func TestBehaviorSignals(t *testing.T) {
	events := []byte(`{"Action":"output","Package":"github.com/odvcencio/eusocia/internal/parser","Test":"TestReeveLanguage_hint","Output":"    probe.go:42: reeve: missing bracket"}
{"Action":"fail","Package":"github.com/odvcencio/eusocia/internal/parser","Test":"TestReeveLanguage_hint"}
{"Action":"fail","Package":"github.com/odvcencio/eusocia/internal/parser"}`)
	got, err := parseProbes(events, os.ErrInvalid)
	if err != nil || got["internal/parser#hint"] != (opportunity{"language", "TestReeveLanguage_hint", "missing bracket"}) {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := parseProbes(bytes.ReplaceAll(events, []byte("reeve: "), []byte("private: ")), os.ErrInvalid); err == nil {
		t.Fatal("forwarded an unmarked failure")
	}
	if _, err := parseProbes([]byte(`{"Action":"fail","Package":"broken"}`), os.ErrInvalid); err == nil {
		t.Fatal("ignored probe build error")
	}
}

func TestTimedReplacement(t *testing.T) {
	head := "package p\nimport \"time\"\n"
	sig := "func delay(d time.Duration) time.Duration "
	original := []byte(head + sig + "{ return d }")
	g := goal{File: "foo.go", Name: "delay", Probe: "TestReeveRuntime_delay", Start: len(head), End: len(original)}
	for _, tc := range []struct {
		body  string
		valid bool
	}{{"return min(d,30*time.Second)", true}, {"time.Sleep(d);return d", false}, {"return time.Since(time.Now())", false}} {
		if _, err := g.render(sig+"{"+tc.body+"}", original); (err == nil) != tc.valid {
			t.Fatalf("%s: %v", tc.body, err)
		}
	}
}

func TestAllocationAcceptance(t *testing.T) {
	before := measurement{"original", 12}
	for _, tc := range []struct {
		after measurement
		want  int
	}{
		{measurement{"different", 2}, 0}, {before, 0}, {measurement{"original", 13}, 0}, {measurement{"original", 9}, 3},
	} {
		gain, reason := before.gain(tc.after)
		if gain != tc.want || (gain == 0) != (reason != "") {
			t.Errorf("%+v: got %d %q", tc, gain, reason)
		}
	}
}
