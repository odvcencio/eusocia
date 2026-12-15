package history

import (
	"fmt"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
)

// SizingBucket summarizes pass/fail counts for one claimed-LOC range.
type SizingBucket struct {
	Label    string  `json:"label"`
	MinLOC   int     `json:"min_loc"`
	MaxLOC   int     `json:"max_loc"` // 0 means unbounded upper limit.
	Samples  int     `json:"samples"`
	Passed   int     `json:"passed"`
	Failed   int     `json:"failed"`
	PassRate float64 `json:"pass_rate"`
	AvgLOC   int     `json:"avg_loc"`
	totalLOC int64
}

// SizingSummary aggregates historical worker outcomes by claimed LOC for
// explain-time slice sizing advisories.
type SizingSummary struct {
	Model          string         `json:"model,omitempty"`
	TotalSamples   int            `json:"total_samples"`
	Passed         int            `json:"passed"`
	Failed         int            `json:"failed"`
	PassRate       float64        `json:"pass_rate"`
	Buckets        []SizingBucket `json:"buckets"`
	RecommendedMax int            `json:"recommended_max_loc,omitempty"`
}

// SummarizeSizing computes pass rates across claimed LOC buckets (`<=900`,
// `901-1800`, `>1800`) across runs. When model is non-empty, only steps
// recorded for that model (or steps without a model field if any match by
// model prefix) are filtered; pass model == "" to summarize across all models.
func SummarizeSizing(runs []eusocia.RunDiagnostic, model string) SizingSummary {
	wantModel := strings.TrimSpace(model)
	buckets := []SizingBucket{
		{Label: "<=900 LOC", MinLOC: 0, MaxLOC: 900},
		{Label: "901-1800 LOC", MinLOC: 901, MaxLOC: 1800},
		{Label: ">1800 LOC", MinLOC: 1801, MaxLOC: 0},
	}

	out := SizingSummary{
		Model: wantModel,
	}

	for _, run := range runs {
		for _, step := range run.Steps {
			if step.ClaimedLOC <= 0 {
				continue
			}
			stepModel := strings.TrimSpace(step.Model)
			if wantModel != "" && stepModel != wantModel {
				continue
			}
			passed, counted := classifyStepOutcome(step.Status)
			if !counted {
				continue
			}

			out.TotalSamples++
			if passed {
				out.Passed++
			} else {
				out.Failed++
			}

			bIdx := bucketIndexForLOC(step.ClaimedLOC)
			b := &buckets[bIdx]
			b.Samples++
			b.totalLOC += int64(step.ClaimedLOC)
			if passed {
				b.Passed++
			} else {
				b.Failed++
			}
		}
	}

	if out.TotalSamples > 0 {
		out.PassRate = float64(out.Passed) / float64(out.TotalSamples)
	}
	for i := range buckets {
		b := &buckets[i]
		if b.Samples > 0 {
			b.PassRate = float64(b.Passed) / float64(b.Samples)
			b.AvgLOC = int(b.totalLOC / int64(b.Samples))
		}
	}
	out.Buckets = buckets

	if buckets[2].Samples >= 2 && buckets[2].PassRate < 0.70 {
		if buckets[0].Samples >= 2 && buckets[0].PassRate >= 0.75 {
			out.RecommendedMax = 900
		} else {
			out.RecommendedMax = 1800
		}
	}
	return out
}

func bucketIndexForLOC(loc int) int {
	switch {
	case loc <= 900:
		return 0
	case loc <= 1800:
		return 1
	default:
		return 2
	}
}

func classifyStepOutcome(status string) (passed bool, counted bool) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "ok":
		return true, true
	case "domain_failed", "infra_error", "failed", "error":
		return false, true
	default:
		return false, false
	}
}

// BucketForLOC returns the SizingBucket containing claimedLOC, if present.
func (s SizingSummary) BucketForLOC(claimedLOC int) (SizingBucket, bool) {
	if claimedLOC <= 0 || len(s.Buckets) == 0 {
		return SizingBucket{}, false
	}
	idx := bucketIndexForLOC(claimedLOC)
	if idx < 0 || idx >= len(s.Buckets) {
		return SizingBucket{}, false
	}
	return s.Buckets[idx], true
}

// FormatAdvisory returns a concise human-readable warning when claimedLOC exceeds
// historical safe sizing or empirical high-LOC failure rate is observed.
func (s SizingSummary) FormatAdvisory(workerLabel, model string, claimedLOC, claimedFiles int) string {
	b, ok := s.BucketForLOC(claimedLOC)
	if !ok {
		return ""
	}
	name := strings.TrimSpace(workerLabel)
	if name == "" {
		name = "worker"
	}
	mLabel := strings.TrimSpace(model)
	if mLabel == "" {
		mLabel = strings.TrimSpace(s.Model)
	}
	if mLabel == "" {
		mLabel = "model"
	}
	small, hasSmall := s.Buckets[0], len(s.Buckets) > 0 && s.Buckets[0].Samples > 0
	if b.Samples >= 2 && b.PassRate < 0.75 {
		if hasSmall && small.PassRate > b.PassRate {
			return fmt.Sprintf("%s claims %d LOC across %d files; %s has a %.0f%% pass rate (%d/%d) for %s vs %.0f%% (%d/%d) for %s — consider splitting",
				name, claimedLOC, claimedFiles, mLabel, b.PassRate*100, b.Passed, b.Samples, b.Label, small.PassRate*100, small.Passed, small.Samples, small.Label)
		}
		return fmt.Sprintf("%s claims %d LOC across %d files; %s has a %.0f%% pass rate (%d/%d) for %s — consider splitting",
			name, claimedLOC, claimedFiles, mLabel, b.PassRate*100, b.Passed, b.Samples, b.Label)
	}
	if claimedLOC > 1800 {
		return fmt.Sprintf("%s claims %d LOC across %d files (>1800 LOC); split large multi-file slices for higher %s pass rate",
			name, claimedLOC, claimedFiles, mLabel)
	}
	return ""
}
