package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestEvaluateScenariosSelectsVerifiedWorker(t *testing.T) {
	t.Chdir("..")

	fixtures, err := filepath.Glob("testdata/workloads/*.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(fixtures) == 0 {
		t.Fatal("no workload fixtures found")
	}

	var fixture scenarioFixture
	if err := readJSON(fixtures[0], &fixture); err != nil {
		t.Fatal(err)
	}

	answer, err := json.Marshal(scenario{Why: fixture.Why, Recipe: fixture.Recipe})
	if err != nil {
		t.Fatal(err)
	}

	pass := t.TempDir()
	g := workloadGoal(fixture.First, fixture.Second)
	workers := []worker{
		{ID: "invalid", Model: "test", Answer: "not json", Attempts: 1},
		{ID: "valid", Model: "test", Answer: string(answer), Attempts: 1},
	}
	if err := evaluateScenarios(pass, workers, g); err != nil {
		t.Fatal(err)
	}

	var selected proposal
	if err := readJSON(filepath.Join(pass, "pending.json"), &selected); err != nil {
		t.Fatal(err)
	}
	if selected.Worker != "valid" {
		t.Fatalf("selected worker = %q, want %q", selected.Worker, "valid")
	}

	var verified struct {
		Hash  string `json:"hash"`
		Model string `json:"model"`
	}
	if err := readJSON(filepath.Join(pass, "valid", "verified.json"), &verified); err != nil {
		t.Fatal(err)
	}
	if verified.Hash != fixture.Hash {
		t.Errorf("verified hash = %q, want %q", verified.Hash, fixture.Hash)
	}
	if verified.Model != "test" {
		t.Errorf("verified model = %q, want %q", verified.Model, "test")
	}

	declinedPass := t.TempDir()
	if err := evaluateScenarios(declinedPass, []worker{
		{ID: "invalid", Model: "test", Answer: "not json", Attempts: 1},
	}, g); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(declinedPass, "declined.json")); err != nil {
		t.Fatalf("expected declined.json: %v", err)
	}
}
