package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParsePlanner(t *testing.T) {
	valid := `{"problem":"Repeated work makes this path unnecessarily expensive.","change":"Cache the parsed workload so each operation can reuse it safely.","proof":"Run the focused tests and verify the workload output remains unchanged."}`
	if got, err := parsePlanner(valid); err != nil || got == "" {
		t.Fatalf("parsePlanner(valid JSON) = %q, %v; want nonempty result and no error", got, err)
	}

	bracketed := strings.Replace(valid, "parsed workload", "after [build, test] workload", 1)
	if got, err := parsePlanner(bracketed); err != nil || got == "" {
		t.Fatalf("parsePlanner(bracketed) = %q, %v; want nonempty result and no error", got, err)
	}

	tests := []struct {
		name, answer string
	}{
		{name: "null", answer: `null`},
		{name: "missing key", answer: `{"problem":"Repeated work makes this path unnecessarily expensive.","change":"Cache the parsed workload so each operation can reuse it safely."}`},
		{name: "extra key", answer: `{"problem":"Repeated work makes this path unnecessarily expensive.","change":"Cache the parsed workload so each operation can reuse it safely.","proof":"Run the focused tests and verify the workload output remains unchanged.","extra":"no"}`},
		{name: "huge response", answer: `{"problem":"` + strings.Repeat("x", 1<<20) + `","change":"Cache the parsed workload so each operation can reuse it safely.","proof":"Run the focused tests and verify the workload output remains unchanged."}`},
		{name: "invalid type", answer: `{"problem":17,"change":"Cache the parsed workload so each operation can reuse it safely.","proof":"Run the focused tests and verify the workload output remains unchanged."}`},
		{name: "trailing junk", answer: valid + ` trailing`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := parsePlanner(tt.answer); err == nil {
				t.Fatalf("parsePlanner() = %q, nil; want an error", got)
			}
		})
	}
}

func TestCoversPair(t *testing.T) {
	t.Chdir("..")
	src, err := os.ReadFile("examples/partitions.eus")
	if err != nil {
		t.Fatal(err)
	}
	if !coversPair(string(src), "builtin_batches", "builtin_group_by") || coversPair(string(src), "builtin_batches", "node_approve") {
		t.Fatal("wrong feature match")
	}
}

func TestWorkloadGoals(t *testing.T) {
	t.Chdir(t.TempDir())

	if err := os.MkdirAll(filepath.Dir(grammarFile), 0755); err != nil {
		t.Fatal(err)
	}
	grammar := []byte("fake grammar\n")
	if err := os.WriteFile(grammarFile, grammar, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll("examples", 0755); err != nil {
		t.Fatal(err)
	}

	fixtures := map[string]string{
		"retry.eus": `exec "retry" {
  argv = ["echo", "retry"]
  retry 2 backoff 1.5s
}
`,
		"timeout.eus": `param limit: duration = 2m30s

exec "timeout" {
  argv = ["echo", "timeout"]
  timeout = limit
}
`,
	}
	for name, contents := range fixtures {
		if err := os.WriteFile(filepath.Join("examples", name), []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}

	goals, err := workloadGoals(grammar)
	if err != nil {
		t.Fatal(err)
	}

	const pairPackage = "workload/control_timeout+retries"
	found := false
	for _, g := range goals {
		if strings.Contains(g.Design.Body, "2m30s") {
			t.Errorf("goal %s brief contains a fixture parameter value: %q", g.Package, g.Design.Body)
		}
		if g.Package == pairPackage {
			found = true
		}
	}
	if !found {
		t.Fatalf("workloadGoals did not yield missing pair %q", pairPackage)
	}

	workloadPath := filepath.Join("testdata", "workloads", digest([]byte(pairPackage))[:16]+".json")
	if err := os.MkdirAll(filepath.Dir(workloadPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(workloadPath, []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}

	goals, err = workloadGoals(grammar)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range goals {
		if g.Package == pairPackage {
			t.Errorf("workloadGoals yielded pair %q after its workload file was created", pairPackage)
		}
	}
}

func TestParsePlannerRejectsNonObjectJSON(t *testing.T) {
	for _, answer := range []string{`[]`, `"text"`, `42`, `true`} {
		t.Run(answer, func(t *testing.T) {
			var value any
			if err := json.Unmarshal([]byte(answer), &value); err != nil {
				t.Fatal(err)
			}
			if got, err := parsePlanner(answer); err == nil {
				t.Fatalf("parsePlanner(%s) = %q, nil; want an error", answer, got)
			}
		})
	}
}
