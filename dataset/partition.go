package dataset

import (
	"encoding/json"
	"fmt"
	eusocia "github.com/odvcencio/eusocia"
)

// Batches partitions a list without padding the last batch or copying its rows.
func Batches(rows []eusocia.Value, size int64) ([]eusocia.Value, error) {
	if size <= 0 {
		return nil, fmt.Errorf("dataset: batch size must be a positive integer")
	}
	var out []eusocia.Value
	for len(rows) > 0 {
		n := min(size, int64(len(rows)))
		out = append(out, partition(len(out), rows[:n:n]))
		rows = rows[n:]
	}
	return out, nil
}

// GroupBy retains first-seen key order, row order, and scalar key types.
func GroupBy(rows []eusocia.Value, column string) ([]eusocia.Value, error) {
	if column == "" {
		return nil, fmt.Errorf("dataset: group column is required")
	}
	var out []eusocia.Value
	index := make(map[string]int)
	for i, row := range rows {
		key, ok := row.Map[column]
		if row.Kind != eusocia.ValueMap || !ok {
			return nil, fmt.Errorf("dataset: row %d missing column %q", i+1, column)
		}
		switch key.Kind {
		case eusocia.ValueBool, eusocia.ValueInt, eusocia.ValueDecimal, eusocia.ValueString, eusocia.ValueArtifactRef:
		default:
			return nil, fmt.Errorf("dataset: row %d needs a scalar group key in %q", i+1, column)
		}
		raw, err := json.Marshal(key)
		if err != nil {
			return nil, err
		}
		j, ok := index[string(raw)]
		if !ok {
			j = len(out)
			index[string(raw)] = j
			group := partition(j, nil)
			group.Map["key"] = key
			out = append(out, group)
		}
		fields := out[j].Map
		list := fields["rows"]
		list.List = append(list.List, row)
		fields["rows"] = list
		fields["count"] = eusocia.Value{Kind: eusocia.ValueInt, Int: int64(len(list.List))}
	}
	return out, nil
}

func partition(index int, rows []eusocia.Value) eusocia.Value {
	return eusocia.Value{Kind: eusocia.ValueMap, Map: map[string]eusocia.Value{
		"index": {Kind: eusocia.ValueInt, Int: int64(index)},
		"count": {Kind: eusocia.ValueInt, Int: int64(len(rows))},
		"rows":  {Kind: eusocia.ValueList, List: rows},
	}}
}
