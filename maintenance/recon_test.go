package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func buckleyWorker(id, model, state, errorMessage string) map[string]any {
	return map[string]any{
		"id":       id,
		"model":    model,
		"attempts": 1,
		"usage": map[string]any{
			"model_requests": 1,
			"tool_calls":     0,
		},
		"state":   state,
		"skipped": false,
		"error":   errorMessage,
	}
}

func buckleyReceipt(success bool, workers ...map[string]any) []byte {
	output, err := json.Marshal(map[string]any{
		"success": success,
		"data": map[string]any{
			"workers": workers,
		},
	})
	if err != nil {
		panic(err)
	}
	return output
}

func TestCheckStageAcceptsExpectedWorkers(t *testing.T) {
	expected := map[string]string{
		"oak":   "openai/gpt-6.3-astra",
		"maple": "openai/gpt-6-luna",
		"pine":  "openai/gpt-6-luna",
	}
	output := buckleyReceipt(true,
		buckleyWorker("oak", "openai/gpt-6.3-astra", "completed", ""),
		buckleyWorker("maple", "openai/gpt-6-luna", "completed", ""),
		buckleyWorker("pine", "openai/gpt-6-luna", "completed", ""),
	)

	workers, err := checkStage(output, expected)
	if err != nil {
		t.Fatalf("checkStage returned an error: %v", err)
	}
	if len(workers) != len(expected) {
		t.Fatalf("got %d workers, want %d", len(workers), len(expected))
	}

	for _, w := range workers {
		if expected[w.ID] != w.Model || w.Attempts != 1 || w.Usage.Requests != 1 || w.Usage.Calls != 0 {
			t.Fatalf("unexpected worker %+v", w)
		}
		delete(expected, w.ID)
	}
	if len(expected) != 0 {
		t.Fatalf("missing workers: %v", expected)
	}
}

func TestCheckStageRejectsInvalidReceipts(t *testing.T) {
	tests := []struct {
		name     string
		expected map[string]string
		output   []byte
	}{
		{
			name: "swapped oak model",
			expected: map[string]string{
				"oak": "openai/gpt-6.3-astra",
			},
			output: buckleyReceipt(true,
				buckleyWorker("oak", "openai/gpt-6-luna", "completed", ""),
			),
		},
		{
			name: "duplicate scouts",
			expected: map[string]string{
				"maple": "openai/gpt-6-luna",
				"pine":  "openai/gpt-6-luna",
			},
			output: buckleyReceipt(true,
				buckleyWorker("maple", "openai/gpt-6-luna", "completed", ""),
				buckleyWorker("maple", "openai/gpt-6-luna", "completed", ""),
			),
		},
		{
			name: "partial receipt",
			expected: map[string]string{
				"oak":   "openai/gpt-6.3-astra",
				"maple": "openai/gpt-6-luna",
			},
			output: buckleyReceipt(true,
				buckleyWorker("oak", "openai/gpt-6.3-astra", "completed", ""),
			),
		},
		{
			name: "failed receipt",
			expected: map[string]string{
				"oak": "openai/gpt-6.3-astra",
			},
			output: buckleyReceipt(false,
				buckleyWorker("oak", "openai/gpt-6.3-astra", "failed", "worker failed"),
			),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := checkStage(test.output, test.expected); err == nil {
				t.Fatal("checkStage succeeded, want an error")
			}
		})
	}
}

func findingAnswer(t *testing.T, quote, observation string) string {
	t.Helper()
	encoded, err := json.Marshal(map[string]string{
		"quote":       quote,
		"observation": observation,
	})
	if err != nil {
		t.Fatalf("marshal finding answer: %v", err)
	}
	return string(encoded)
}

func TestParseFindingAcceptsValidJSON(t *testing.T) {
	body := "The reported service returned an unexpected status during the request."
	quote := "returned an unexpected status"
	observation := "The response status differs from the documented behavior."
	got, ok := parseFinding("worker-1", body, findingAnswer(t, quote, observation))
	if !ok {
		t.Fatal("parseFinding rejected a valid finding")
	}
	if got.Quote != quote {
		t.Errorf("quote = %q, want %q", got.Quote, quote)
	}
	if got.Observation != observation {
		t.Errorf("observation = %q, want %q", got.Observation, observation)
	}
}

func TestParseFindingAcceptsLengthBoundaries(t *testing.T) {
	body := strings.Repeat("q", 180)
	answer := findingAnswer(t, body, strings.Repeat("o", 360))
	if _, ok := parseFinding("worker-1", body, answer); !ok {
		t.Fatal("parseFinding rejected maximum-length quote and observation")
	}

	body = strings.Repeat("q", 8)
	answer = findingAnswer(t, body, strings.Repeat("o", 16))
	if _, ok := parseFinding("worker-1", body, answer); !ok {
		t.Fatal("parseFinding rejected minimum-length quote and observation")
	}
}

func TestParseFindingRejectsInvalidAnswers(t *testing.T) {
	body := "This body contains the supported quote."
	validAnswer := findingAnswer(t, "contains the supported quote", "This is a sufficiently long observation.")
	tests := []struct {
		name   string
		answer string
	}{
		{
			name:   "unsupported quote",
			answer: findingAnswer(t, "a quote absent from this body", "This is a sufficiently long observation."),
		},
		{
			name:   "trailing data",
			answer: validAnswer + " trailing data",
		},
		{
			name: "unknown field",
			answer: `{"quote":"contains the supported quote",` +
				`"observation":"This is a sufficiently long observation.","extra":"no"}`,
		},
		{
			name:   "quote too short",
			answer: findingAnswer(t, "short", "This is a sufficiently long observation."),
		},
		{
			name:   "quote too long",
			answer: findingAnswer(t, strings.Repeat("x", 181), "This is a sufficiently long observation."),
		},
		{
			name:   "observation too short",
			answer: findingAnswer(t, "contains the supported quote", strings.Repeat("o", 15)),
		},
		{
			name:   "observation too long",
			answer: findingAnswer(t, "contains the supported quote", strings.Repeat("o", 361)),
		},
		{
			name:   "malformed JSON",
			answer: fmt.Sprintf(`{"quote":%q`, "contains the supported quote"),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, ok := parseFinding("worker-1", body, test.answer); ok {
				t.Fatal("parseFinding accepted invalid input")
			}
		})
	}
}
