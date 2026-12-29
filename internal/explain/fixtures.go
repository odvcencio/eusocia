package explain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"

	eusocia "github.com/odvcencio/eusocia"
)

// FixturePreview compares metadata with the selected graph. No outputs or
// executable handlers are loaded. Missing steps appear with status "missing".
type FixturePreview struct {
	Steps   []Fixture `json:"steps"`
	Missing int       `json:"missing"`
}

// Fixture describes the outcome a test double would supply for one node.
type Fixture struct {
	NodeID  string           `json:"node_id"`
	Effects []eusocia.Effect `json:"effects"`
	Status  string           `json:"status"`
	Outputs []string         `json:"outputs,omitempty"`
}

// JSON struct decoding accepts duplicate keys and case-insensitive matches.
// A fixture must identify exactly one set of effects and one outcome.
func (f *Fixture) UnmarshalJSON(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return fmt.Errorf("expected a fixture object")
	}
	fields := map[string]any{"node_id": &f.NodeID, "effects": &f.Effects, "status": &f.Status, "outputs": &f.Outputs}
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return err
		}
		name, _ := token.(string)
		dest, ok := fields[name]
		if !ok {
			return fmt.Errorf("unknown or duplicate fixture field %q", name)
		}
		if err := d.Decode(dest); err != nil {
			return fmt.Errorf("invalid fixture field %q: %w", name, err)
		}
		delete(fields, name)
	}
	return nil
}

func previewFixtures(reader io.Reader, nodes map[string]nodeInfo) (*FixturePreview, error) {
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read fixtures: %w", err)
	}
	if len(data) > limit {
		return nil, fmt.Errorf("fixtures exceed 1 MiB")
	}
	var entries []Fixture
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("decode fixtures: %w", err)
	}
	if entries == nil {
		return nil, fmt.Errorf("expected one JSON array of fixtures")
	}

	byID := make(map[string]Fixture, len(entries))
	for _, f := range entries {
		info, exists := nodes[f.NodeID]
		if !exists {
			return nil, fmt.Errorf("fixture for unknown step %q", f.NodeID)
		}
		if _, duplicate := byID[f.NodeID]; duplicate {
			return nil, fmt.Errorf("duplicate fixture for step %q", f.NodeID)
		}
		switch f.Status {
		case eusocia.AdapterStatusOK, eusocia.AdapterStatusDomainFailed, eusocia.AdapterStatusInfraError:
		default:
			return nil, fmt.Errorf("fixture for %q must specify status ok, domain_failed or infra_error", f.NodeID)
		}
		slices.Sort(f.Effects)
		expected := slices.Clone(info.node.Effects)
		slices.Sort(expected)
		if f.Effects == nil || !slices.Equal(f.Effects, expected) {
			return nil, fmt.Errorf("fixture for %q must match declared effects %q", f.NodeID, expected)
		}
		slices.Sort(f.Outputs)
		for i, name := range f.Outputs {
			if i > 0 && name == f.Outputs[i-1] || !slices.ContainsFunc(info.node.Outputs, func(out eusocia.Output) bool { return out.Name == name }) {
				return nil, fmt.Errorf("fixture for %q names an unknown or repeated output %q", f.NodeID, name)
			}
		}
		byID[f.NodeID] = f
	}
	preview := &FixturePreview{Steps: make([]Fixture, 0, len(nodes))}
	for _, id := range slices.Sorted(maps.Keys(nodes)) {
		f, exists := byID[id]
		if !exists {
			declared := append([]eusocia.Effect{}, nodes[id].node.Effects...)
			slices.Sort(declared)
			f = Fixture{NodeID: id, Effects: declared, Status: "missing"}
			preview.Missing++
		}
		preview.Steps = append(preview.Steps, f)
	}
	return preview, nil
}
