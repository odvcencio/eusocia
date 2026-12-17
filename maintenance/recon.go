package main

import (
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
)

type finding struct {
	Scout       string
	Quote       string
	Observation string
}

func parseFinding(id, body, answer string) (finding, bool) {
	var result finding
	decoder := json.NewDecoder(strings.NewReader(answer))

	token, err := decoder.Token()
	if err != nil {
		return result, false
	}
	opening, ok := token.(json.Delim)
	if !ok || opening != '{' {
		return result, false
	}

	seen := make(map[string]bool, 2)
	for decoder.More() {
		token, err = decoder.Token()
		if err != nil {
			return result, false
		}
		key, ok := token.(string)
		if !ok || (key != "quote" && key != "observation") || seen[key] {
			return result, false
		}
		seen[key] = true

		var value *string
		if err := decoder.Decode(&value); err != nil || value == nil {
			return result, false
		}
		switch key {
		case "quote":
			result.Quote = *value
		case "observation":
			result.Observation = *value
		}
	}

	token, err = decoder.Token()
	if err != nil {
		return result, false
	}
	closing, ok := token.(json.Delim)
	if !ok || closing != '}' || !seen["quote"] || !seen["observation"] {
		return result, false
	}

	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		return result, false
	}

	if len(result.Quote) < 8 || len(result.Quote) > 180 ||
		len(result.Observation) < 16 || len(result.Observation) > 360 ||
		!strings.Contains(body, result.Quote) {
		return finding{}, false
	}

	result.Scout = id
	return result, true
}

func runRecon(dir string, g goal, body string) ([]finding, error) {
	workers, err := dispatchStage(dir, g, "recon", "maintenance/recon.eus", body, map[string]string{"maple": model, "pine": model}, reserveRecon)
	if err != nil {
		return nil, err
	}

	findings := make([]finding, 0)
	for _, w := range workers {
		if result, ok := parseFinding(w.ID, body, w.Answer); ok {
			findings = append(findings, result)
		}
	}

	if err := save(filepath.Join(dir, "recon.json"), findings); err != nil {
		return nil, err
	}
	return findings, nil
}
