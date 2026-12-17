//go:build linux

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestCompletedRuns(t *testing.T) {
	tests := []struct {
		name        string
		runID       string
		stateRunID  string
		startRunID  string
		endRunID    string
		pipelineID  string
		stateStatus string
		endStatus   string
		completed   bool
		want        map[string]string
	}{
		{
			name:        "skip nonterminal run",
			runID:       "run-nonterminal",
			stateRunID:  "run-nonterminal",
			startRunID:  "run-nonterminal",
			endRunID:    "run-nonterminal",
			pipelineID:  "external",
			stateStatus: "running",
			endStatus:   "running",
			completed:   true,
			want:        map[string]string{},
		},
		{
			name:        "skip missing completion",
			runID:       "run-missing-completion",
			stateRunID:  "run-missing-completion",
			startRunID:  "run-missing-completion",
			pipelineID:  "external",
			stateStatus: "ok",
			want:        map[string]string{},
		},
		{
			name:        "skip improve pipeline",
			runID:       "run-improve",
			stateRunID:  "run-improve",
			startRunID:  "run-improve",
			endRunID:    "run-improve",
			pipelineID:  "improve",
			stateStatus: "ok",
			endStatus:   "ok",
			completed:   true,
			want:        map[string]string{},
		},
		{
			name:        "skip tick pipeline",
			runID:       "run-tick",
			stateRunID:  "run-tick",
			startRunID:  "run-tick",
			endRunID:    "run-tick",
			pipelineID:  "tick",
			stateStatus: "ok",
			endStatus:   "ok",
			completed:   true,
			want:        map[string]string{},
		},
		{
			name:        "skip mismatched run id",
			runID:       "run-mismatch",
			stateRunID:  "run-mismatch",
			startRunID:  "run-mismatch",
			endRunID:    "other-run",
			pipelineID:  "external",
			stateStatus: "ok",
			endStatus:   "ok",
			completed:   true,
			want:        map[string]string{},
		},
		{
			name:        "include matching external ok run",
			runID:       "run-external",
			stateRunID:  "run-external",
			startRunID:  "run-external",
			endRunID:    "run-external",
			pipelineID:  "external",
			stateStatus: "ok",
			endStatus:   "ok",
			completed:   true,
			want:        map[string]string{"run-external": "ok"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			runDir := filepath.Join(root, tt.runID)
			if err := os.MkdirAll(runDir, 0o700); err != nil {
				t.Fatal(err)
			}

			state, err := json.Marshal(map[string]string{
				"run_id": tt.stateRunID, "pipeline_id": tt.pipelineID,
				"status": tt.stateStatus,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(runDir, "state.json"), state, 0o600); err != nil {
				t.Fatal(err)
			}

			journal := []byte(`{"kind":"run_started","run_id":"` + tt.startRunID + `","pipeline_id":"` + tt.pipelineID + `"}` + "\n")
			if tt.completed {
				journal = append(journal, []byte(`{"kind":"run_completed","run_id":"`+tt.endRunID+`","status":"`+tt.endStatus+`"}`+"\n")...)
			}
			if err := os.WriteFile(filepath.Join(runDir, "journal.jsonl"), journal, 0o600); err != nil {
				t.Fatal(err)
			}

			got, err := completedRuns(root, map[string]string{})
			if err != nil {
				t.Fatalf("completedRuns() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("completedRuns() = %#v, want %#v", got, tt.want)
			}
		})
	}
}
