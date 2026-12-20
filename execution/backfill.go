package execution

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

const defaultMaxPartitions = 10000

// PartitionSpec defines a discrete parameter sweep over a date, timestamp,
// integer range, or explicit value list for idempotent backfills.
type PartitionSpec struct {
	Param         string   `json:"param"`
	Range         string   `json:"range,omitempty"`
	Step          string   `json:"step,omitempty"`
	Values        []string `json:"values,omitempty"`
	MaxPartitions int      `json:"max_partitions,omitempty"`
}

// BackfillPartitionResult captures the outcome of one partition execution or dry-run plan.
type BackfillPartitionResult struct {
	Value            string `json:"value"`
	RunID            string `json:"run_id,omitempty"`
	Status           string `json:"status"` // "planned", "ok", "skipped", "domain_failed", "infra_error", "waiting", "canceled"
	SemanticPlanHash string `json:"semantic_plan_hash,omitempty"`
	BindingHash      string `json:"binding_hash,omitempty"`
	CachedRunID      string `json:"cached_run_id,omitempty"`
	DurationMS       int64  `json:"duration_ms,omitempty"`
	CostMicrosUSD    int64  `json:"cost_micros_usd,omitempty"`
	Error            string `json:"error,omitempty"`
}

// BackfillReport summarizes a complete partition backfill sweep.
type BackfillReport struct {
	PipelineID      string                    `json:"pipeline_id"`
	Param           string                    `json:"param"`
	Total           int                       `json:"total"`
	Succeeded       int                       `json:"succeeded"`
	Skipped         int                       `json:"skipped"`
	Planned         int                       `json:"planned,omitempty"`
	Failed          int                       `json:"failed"`
	DryRun          bool                      `json:"dry_run,omitempty"`
	TotalDurationMS int64                     `json:"total_duration_ms"`
	TotalCostMicros int64                     `json:"total_cost_micros"`
	Partitions      []BackfillPartitionResult `json:"partitions"`
}

// ExpandPartitions deterministically expands spec.Values or spec.Range+Step
// into ordered partition values, failing closed on empty/invalid/oversized specs.
func ExpandPartitions(spec PartitionSpec) ([]string, error) {
	if strings.TrimSpace(spec.Param) == "" {
		return nil, fmt.Errorf("execution: backfill param is required")
	}
	maxParts := spec.MaxPartitions
	if maxParts <= 0 {
		maxParts = defaultMaxPartitions
	}
	if len(spec.Values) > 0 && strings.TrimSpace(spec.Range) != "" {
		return nil, fmt.Errorf("execution: backfill --values and --range are mutually exclusive")
	}
	if len(spec.Values) > 0 {
		var out []string
		seen := make(map[string]bool, len(spec.Values))
		for _, v := range spec.Values {
			trimmed := strings.TrimSpace(v)
			if trimmed == "" || seen[trimmed] {
				continue
			}
			seen[trimmed] = true
			out = append(out, trimmed)
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("execution: backfill values list is empty")
		}
		if len(out) > maxParts {
			return nil, fmt.Errorf("execution: backfill partition count %d exceeds limit %d", len(out), maxParts)
		}
		return out, nil
	}

	rawRange := strings.TrimSpace(spec.Range)
	if rawRange == "" {
		return nil, fmt.Errorf("execution: backfill requires --range or --values")
	}
	startStr, endStr, ok := strings.Cut(rawRange, "..")
	if !ok {
		return nil, fmt.Errorf("execution: invalid --range %q (want START..END)", spec.Range)
	}
	startStr = strings.TrimSpace(startStr)
	endStr = strings.TrimSpace(endStr)
	if startStr == "" || endStr == "" {
		return nil, fmt.Errorf("execution: invalid --range %q (want START..END)", spec.Range)
	}

	// 1. ISO date range: YYYY-MM-DD..YYYY-MM-DD
	if sDate, err1 := time.Parse("2006-01-02", startStr); err1 == nil {
		eDate, err2 := time.Parse("2006-01-02", endStr)
		if err2 != nil {
			return nil, fmt.Errorf("execution: mismatched --range end %q (expected YYYY-MM-DD)", endStr)
		}
		return expandTimeRange(sDate, eDate, spec.Step, 24*time.Hour, "2006-01-02", maxParts)
	}

	// 2. RFC3339 timestamp range.
	if sTS, err1 := time.Parse(time.RFC3339, startStr); err1 == nil {
		eTS, err2 := time.Parse(time.RFC3339, endStr)
		if err2 != nil {
			return nil, fmt.Errorf("execution: mismatched --range end %q (expected RFC3339 timestamp)", endStr)
		}
		return expandTimeRange(sTS, eTS, spec.Step, time.Hour, time.RFC3339, maxParts)
	}

	// 3. Integer range (with optional zero padding when start is non-negative).
	sInt, err1 := strconv.ParseInt(startStr, 10, 64)
	eInt, err2 := strconv.ParseInt(endStr, 10, 64)
	if err1 != nil || err2 != nil {
		return nil, fmt.Errorf("execution: unsupported --range %q (expected YYYY-MM-DD, RFC3339, or int range)", spec.Range)
	}
	if sInt > eInt {
		return nil, fmt.Errorf("execution: reversed integer --range %d..%d", sInt, eInt)
	}
	step := int64(1)
	if rawStep := strings.TrimSpace(spec.Step); rawStep != "" {
		v, err := strconv.ParseInt(rawStep, 10, 64)
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("execution: invalid integer --step %q (must be > 0)", spec.Step)
		}
		step = v
	}
	padWidth := 0
	if len(startStr) > 1 && startStr[0] == '0' && sInt >= 0 {
		padWidth = len(startStr)
	}
	var out []string
	cur := sInt
	for {
		if len(out) >= maxParts {
			return nil, fmt.Errorf("execution: backfill partition count exceeds limit %d", maxParts)
		}
		if padWidth > 0 {
			out = append(out, fmt.Sprintf("%0*d", padWidth, cur))
		} else {
			out = append(out, strconv.FormatInt(cur, 10))
		}
		if cur > eInt-step {
			break
		}
		cur += step
	}
	return out, nil
}

func expandTimeRange(start, end time.Time, rawStep string, defaultStep time.Duration, layout string, maxParts int) ([]string, error) {
	if end.Before(start) {
		return nil, fmt.Errorf("execution: reversed time range %s..%s", start.Format(layout), end.Format(layout))
	}
	step := defaultStep
	if strings.TrimSpace(rawStep) != "" {
		parsed, err := parsePartitionStep(rawStep)
		if err != nil || parsed <= 0 {
			return nil, fmt.Errorf("execution: invalid time --step %q", rawStep)
		}
		step = parsed
	}
	var out []string
	for cur := start; !cur.After(end); cur = cur.Add(step) {
		if len(out) >= maxParts {
			return nil, fmt.Errorf("execution: backfill partition count exceeds limit %d", maxParts)
		}
		out = append(out, cur.Format(layout))
	}
	return out, nil
}

func parsePartitionStep(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if strings.HasSuffix(s, "d") {
		num := strings.TrimSpace(strings.TrimSuffix(s, "d"))
		days, err := strconv.Atoi(num)
		if err != nil || days <= 0 {
			return 0, fmt.Errorf("invalid day step %q", raw)
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	return time.ParseDuration(s)
}
