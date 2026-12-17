package main

import (
	"encoding/json"
	"errors"
	"sort"
)

func checkStage(output []byte, expected map[string]string) ([]worker, error) {
	if len(output) > plannerReceiptBytes {
		return nil, errors.New("receipt exceeds size limit")
	}
	if len(expected) == 0 {
		return nil, errors.New("expected workers must not be empty")
	}
	for id, model := range expected {
		if id == "" || model == "" {
			return nil, errors.New("expected worker IDs and models must not be empty")
		}
	}

	var receipt struct {
		Success bool `json:"success"`
		Data    struct {
			Workers []worker `json:"workers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(output, &receipt); err != nil {
		return nil, errors.New("invalid receipt")
	}
	if !receipt.Success {
		return nil, errors.New("receipt was not successful")
	}
	if receipt.Data.Workers == nil || len(receipt.Data.Workers) == 0 {
		return nil, errors.New("receipt workers must not be empty")
	}
	if len(receipt.Data.Workers) != len(expected) {
		return nil, errors.New("receipt worker set does not match expected workers")
	}

	seen := make(map[string]bool, len(receipt.Data.Workers))
	for _, w := range receipt.Data.Workers {
		model, ok := expected[w.ID]
		if !ok || seen[w.ID] {
			return nil, errors.New("receipt worker set does not match expected workers")
		}
		seen[w.ID] = true
		if w.Model != model {
			return nil, errors.New("receipt worker model does not match expected model")
		}
		if w.State != "completed" || w.Error != "" || w.Skipped || w.Attempts != 1 || w.Usage.Calls != 0 || w.Usage.Requests != 1 {
			return nil, errors.New("receipt worker did not meet completion requirements")
		}
	}

	sort.Slice(receipt.Data.Workers, func(i, j int) bool {
		return receipt.Data.Workers[i].ID < receipt.Data.Workers[j].ID
	})
	return receipt.Data.Workers, nil
}
