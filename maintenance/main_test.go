package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const signature = "func assign(n, m int, edges [][2]int) []int "

func TestCandidate(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		ok         bool
	}{
		{"function", signature + "{return make([]int,n)}", true},
		{"local field", signature + "{type frame struct {id int}; a:=frame{id:n}; return make([]int,a.id)}", true},
		{"additional declaration", signature + "{return nil}\nfunc init(){}", false},
		{"external call", signature + "{os.Exit(0);return nil}", false},
		{"wrong signature", "func assign(n int) int {return n}", false},
		{"indirect dependency", signature + "{_ = Groups;return nil}", false},
		{"directive", "//go:nosplit\n" + signature + "{return nil}", false},
		{"recursive", signature + "{return assign(n,m,edges)}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := candidate(tc.code)
			if (err == nil) != tc.ok {
				t.Fatalf("ok=%v, error=%v", tc.ok, err)
			}
		})
	}
}

func TestStalePromotion(t *testing.T) {
	p := filepath.Join(t.TempDir(), "assign.go")
	old := []byte("local edits")
	if err := os.WriteFile(p, old, 0600); err != nil {
		t.Fatal(err)
	}
	if err := publish(p, []byte(digest(nil)), []byte("proposal")); err == nil {
		t.Fatal("accepted stale baseline")
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != string(old) {
		t.Fatalf("changed local file %q %v", b, err)
	}
	if err := publish(p, []byte(digest(old)), []byte("verified")); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "verified" {
		t.Fatalf("publish failed %q %v", b, err)
	}
}

func TestFailedRound(t *testing.T) {
	d := t.TempDir()
	source := filepath.Join(d, "fixture.go")
	if err := os.WriteFile(source, []byte("package fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	g := goal{Signal: signal{Kind: "go-test"}, File: source, Start: 0, End: 8, SourceHash: digest([]byte("package fixture"))}
	if err := save(filepath.Join(d, "selection.json"), g); err != nil {
		t.Fatal(err)
	}
	w := worker{ID: "birch", Model: model, State: "completed", Attempts: 1, Answer: "not Go"}
	w.Usage.Requests = 1
	second := w
	second.ID = "cedar"
	receipt := func(x worker) string {
		b, err := json.Marshal(map[string]any{"success": true, "data": map[string]any{"workers": []worker{w, x}}})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	bad := second
	bad.Model = "other"
	if err := evaluate(d, receipt(bad)); err == nil {
		t.Fatal("accepted different model")
	}
	if err := evaluate(d, receipt(w)); err == nil {
		t.Fatal("accepted duplicate worker")
	}
	if err := evaluate(d, receipt(second)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(d, "feedback"))
	if err != nil || !strings.Contains(string(b), "birch") || !strings.Contains(string(b), "cedar") {
		t.Fatalf("no feedback %q %v", b, err)
	}
	if err := os.WriteFile(filepath.Join(d, "decision.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := finish(d); err == nil {
		t.Fatal("exhaustion reported success")
	}
}

func TestBriefRejectsRoute(t *testing.T) {
	pick := `{"kind":"TestAssignments","target":"internal/barrier/assign.go","dedup_key":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`
	if err := brief(t.TempDir(), pick, `{"tier":"reason","profile":"execution","count":2}`); err == nil || !strings.Contains(err.Error(), "Tiller route") {
		t.Fatalf("route error %v", err)
	}
}
