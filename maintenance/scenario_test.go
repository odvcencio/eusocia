package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type scenarioFixture struct {
	Why    string `json:"why"`
	Recipe string `json:"recipe"`
	First  string `json:"first"`
	Second string `json:"second"`
	Hash   string `json:"hash"`
}

func workloadGoal(first, second string) goal {
	return goal{
		Package: "workload/" + first + "+" + second,
		Design:  &design{Marker: first, Operator: second},
	}
}

func scenarioAnswer(t *testing.T, why, recipe string) string {
	t.Helper()
	answer, err := json.Marshal(struct {
		Why    string `json:"why"`
		Recipe string `json:"recipe"`
	}{Why: why, Recipe: recipe})
	if err != nil {
		t.Fatal(err)
	}
	return string(answer)
}

func TestWorkloadScenarios(t *testing.T) {
	t.Chdir("..")

	files, err := filepath.Glob("testdata/workloads/*.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no workload fixtures found")
	}

	for _, file := range files {
		file := file
		t.Run(filepath.Base(file), func(t *testing.T) {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var fixture scenarioFixture
			if err := json.Unmarshal(data, &fixture); err != nil {
				t.Fatal(err)
			}

			got, hash, err := verifyScenario(
				workloadGoal(fixture.First, fixture.Second),
				scenarioAnswer(t, fixture.Why, fixture.Recipe),
			)
			if err != nil {
				t.Fatalf("verifyScenario: %v", err)
			}
			want := scenario{Why: fixture.Why, Recipe: fixture.Recipe}
			if got != want {
				t.Errorf("scenario formatting mismatch:\n got: %#v\nwant: %#v", got, want)
			}
			if hash != fixture.Hash {
				t.Errorf("semantic hash mismatch: got %q, want %q", hash, fixture.Hash)
			}
		})
	}
}

func TestVerifyScenarioPositive(t *testing.T) {
	const recipe = `for_each row in manifest("examples/orders.csv", required = ["region"]) {
  approve "review" {
    message = "Publish?"
  }
  exec "publish" {
    after review
    argv = ["echo", row.region]
  }
}`
	const why = "Review each order before publishing it."

	got, _, err := verifyScenario(
		workloadGoal("builtin_manifest", "node_approve"),
		scenarioAnswer(t, why, recipe),
	)
	if err != nil {
		t.Fatalf("verifyScenario: %v", err)
	}
	if got.Why != why || got.Recipe == "" {
		t.Fatalf("invalid formatted scenario %+v", got)
	}
}

func TestVerifyScenarioRejectsInvalidScenarios(t *testing.T) {
	const goalPair = "builtin_manifest"
	const nodeApprove = "node_approve"

	tests := []struct {
		name   string
		recipe string
	}{
		{
			name:   "shell",
			recipe: `for_each row in manifest("examples/orders.csv") { approve "review" { message="Proceed?" } exec "danger" { after review argv = ["sh", "-c", "echo unsafe"] } }`,
		},
		{
			name: "missing builtin_manifest",
			recipe: `exec "publish" {
  argv = ["echo", "publish"]
}
approve "review" {
  after publish
  message = "Publish?"
}`,
		},
		{
			name: "missing node_approve",
			recipe: `for_each row in manifest("examples/orders.csv", required = ["region"]) {
  exec "publish" {
    argv = ["echo", row.region]
  }
}`,
		},
		{
			name: "approve without explicit after edge to exec",
			recipe: `for_each row in manifest("examples/orders.csv", required = ["region"]) {
  approve "review" {
    message = "Publish?"
  }
  exec "publish" {
    argv = ["echo", row.region]
  }
}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := verifyScenario(
				workloadGoal(goalPair, nodeApprove),
				scenarioAnswer(t, "Exercise rejection of an invalid workload.", tt.recipe),
			)
			if err == nil {
				t.Fatal("verifyScenario accepted an invalid scenario")
			}
		})
	}
}
