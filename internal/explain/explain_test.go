package explain_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/internal/explain"
)

func explainPtr[T any](v T) *T { return &v }

func explainMoney(micros int64) eusocia.Money {
	return eusocia.Money{Micros: micros, Currency: "USD"}
}

// testNode builds a core.run node. A zero timeout or a negative budget
// leaves that control unset.
func explainTestNode(id string, timeout time.Duration, budgetMicros int64) eusocia.Node {
	n := eusocia.Node{
		ID:   id,
		Kind: eusocia.KindRef{Dialect: "core", Name: "run", Version: "v1"},
	}
	if timeout > 0 {
		n.Controls.Timeout = explainPtr(timeout)
	}
	if budgetMicros >= 0 {
		n.Controls.Budget = explainPtr(explainMoney(budgetMicros))
	}
	return n
}

func explainEdge(from, to string) eusocia.Edge {
	return eusocia.Edge{
		From: eusocia.Endpoint{Node: from, Port: "out"},
		To:   eusocia.Endpoint{Node: to, Port: "in"},
		Kind: eusocia.EdgePipe,
	}
}

func explainStage(id string, nodes []eusocia.Node, edges ...eusocia.Edge) eusocia.Region {
	return eusocia.Region{
		ID:    id,
		Kind:  eusocia.RegionStage,
		Label: id,
		Nodes: nodes,
		Edges: edges,
	}
}

func explainBaseIR(root eusocia.Region) *eusocia.IR {
	return &eusocia.IR{
		Version: eusocia.IRVersion,
		Dialects: []eusocia.DialectRef{
			{Name: "py", Version: "v1"},
			{Name: "core", Version: "v1"},
		},
		Root:     root,
		Metadata: eusocia.Metadata{Name: "release"},
	}
}

// fanOutIR is two sequential stages: build fans out to two tests in
// the first stage, then a barrier, then join in the second stage.
// join deliberately has no edges from the tests: only the stage
// barrier orders it after them.
func explainFanOutIR() *eusocia.IR {
	build := explainTestNode("build", 10*time.Second, -1)
	build.Claims = []eusocia.Claim{
		{Path: "/work/src", Symbol: "src", Mode: "read"},
		{Path: "/work/out", Symbol: "out", Mode: "write"},
	}
	build.Effects = []eusocia.Effect{"execute", "write"}

	testA := explainTestNode("test-a", 5*time.Second, -1)
	testA.Claims = []eusocia.Claim{{Path: "/work/out", Symbol: "out", Mode: "write"}}
	testA.Effects = []eusocia.Effect{"execute"}

	join := explainTestNode("join", time.Second, -1)

	return explainBaseIR(eusocia.Region{
		ID:   "root",
		Kind: eusocia.RegionGraph,
		Children: []eusocia.Region{
			explainStage("build-stage",
				[]eusocia.Node{build, testA, explainTestNode("test-b", 2*time.Second, -1)},
				explainEdge("build", "test-a"), explainEdge("build", "test-b")),
			explainStage("join-stage", []eusocia.Node{join}),
		},
	})
}

func explainWaveNodes(r explain.Report) [][]string {
	out := make([][]string, 0, len(r.Waves))
	for _, w := range r.Waves {
		out = append(out, append([]string(nil), w.Nodes...))
	}
	return out
}

func explainMust(t *testing.T, ir *eusocia.IR) explain.Report {
	t.Helper()
	r, err := explain.Explain(ir)
	if err != nil {
		t.Fatalf("Explain: %v", err)
	}
	return r
}

func explainMustJSON(t *testing.T, r explain.Report) []byte {
	t.Helper()
	data, err := explain.RenderJSON(r)
	if err != nil {
		t.Fatalf("RenderJSON: %v", err)
	}
	return data
}

func TestExplainNilIR(t *testing.T) {
	if _, err := explain.Explain(nil); err == nil {
		t.Fatal("Explain(nil) succeeded, want error")
	} else if !strings.Contains(err.Error(), "nil") {
		t.Fatalf("Explain(nil) error = %q, want it to mention nil", err)
	}
}

func TestExplainStagesFanOutJoin(t *testing.T) {
	ir := explainFanOutIR()
	r := explainMust(t, ir)

	if r.Pipeline != "release" {
		t.Fatalf("Pipeline = %q, want %q", r.Pipeline, "release")
	}
	wantHash, err := ir.SemanticHash()
	if err != nil {
		t.Fatalf("SemanticHash: %v", err)
	}
	if r.SemanticHash == "" || r.SemanticHash != wantHash {
		t.Fatalf("SemanticHash = %q, want %q", r.SemanticHash, wantHash)
	}
	// Dialects are sorted in the report without mutating the IR.
	wantDialects := []eusocia.DialectRef{{Name: "core", Version: "v1"}, {Name: "py", Version: "v1"}}
	if !reflect.DeepEqual(r.Dialects, wantDialects) {
		t.Fatalf("Dialects = %+v, want %+v", r.Dialects, wantDialects)
	}
	if ir.Dialects[0].Name != "py" {
		t.Fatalf("Explain mutated IR dialects: %+v", ir.Dialects)
	}
	if r.NodeCount != 4 {
		t.Fatalf("NodeCount = %d, want 4", r.NodeCount)
	}

	wantWaves := [][]string{{"build"}, {"test-a", "test-b"}, {"join"}}
	if got := explainWaveNodes(r); !reflect.DeepEqual(got, wantWaves) {
		t.Fatalf("Waves = %v, want %v", got, wantWaves)
	}
	for i, w := range r.Waves {
		if w.Index != i {
			t.Fatalf("Waves[%d].Index = %d, want %d", i, w.Index, i)
		}
	}

	// Longest path: build (10s) -> test-a (5s), then the stage barrier
	// adds join (1s).
	if r.CriticalPathMS != 16_000 {
		t.Fatalf("CriticalPathMS = %d, want 16000", r.CriticalPathMS)
	}

	wantClaims := []string{"/work/out:out (write)", "/work/src:src (read)"}
	if !reflect.DeepEqual(r.ResourceClaims, wantClaims) {
		t.Fatalf("ResourceClaims = %v, want %v", r.ResourceClaims, wantClaims)
	}
	wantEffects := []string{"execute", "write"}
	if !reflect.DeepEqual(r.Effects, wantEffects) {
		t.Fatalf("Effects = %v, want %v", r.Effects, wantEffects)
	}

	// No budgets anywhere: cost is unknown.
	if r.Cost.Kind != explain.CostKindUnknown || r.Cost.MaxMicrosUSD != 0 ||
		r.Cost.HardCeilingUSD != "" || r.Cost.DerivedUpperUSD != "" {
		t.Fatalf("Cost = %+v, want Unknown cost with zero amounts", r.Cost)
	}

	if len(r.Regions) != 3 {
		t.Fatalf("Regions = %+v, want root + 2 stages", r.Regions)
	}
	if r.Regions[0].ID != "root" || r.Regions[0].Kind != eusocia.RegionGraph || r.Regions[0].NodeCount != 4 {
		t.Fatalf("root region summary = %+v", r.Regions[0])
	}
	if r.Regions[1].ID != "build-stage" || r.Regions[1].NodeCount != 3 ||
		r.Regions[2].ID != "join-stage" || r.Regions[2].NodeCount != 1 {
		t.Fatalf("stage region summaries = %+v", r.Regions[1:])
	}

	text := explain.RenderText(r)
	for _, want := range []string{
		"Pipeline: release",
		"Semantic hash: " + wantHash,
		"Dialects: core@v1, py@v1",
		"Nodes: 4",
		"Cost: Unknown cost",
		"Critical path: 16000 ms",
		"1: build",
		"2: test-a, test-b",
		"3: join",
		"/work/out:out (write)",
		"- execute",
		"build-stage",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("RenderText missing %q:\n%s", want, text)
		}
	}
}

func TestExplainScatterLoopRaceCosts(t *testing.T) {
	tests := []struct {
		name           string
		ir             *eusocia.IR
		wantKind       string
		wantDerived    string
		wantMaxMicros  int64
		wantCriticalMS int64
		wantWaves      [][]string
		checkRegions   func(t *testing.T, r explain.Report)
	}{
		{
			name: "scatter max=4 multiplies cost, not time",
			ir: explainBaseIR(eusocia.Region{
				ID:   "root",
				Kind: eusocia.RegionGraph,
				Children: []eusocia.Region{{
					ID:       "scatter",
					Kind:     eusocia.RegionScatter,
					MaxBound: 4,
					Children: []eusocia.Region{
						explainStage("item", []eusocia.Node{explainTestNode("work", 2*time.Second, 1_000_000)}),
					},
				}},
			}),
			wantKind:       explain.CostKindDerivedUpperBound,
			wantDerived:    "$4.00",
			wantMaxMicros:  4_000_000,
			wantCriticalMS: 2_000,
			wantWaves:      [][]string{{"work"}},
			checkRegions: func(t *testing.T, r explain.Report) {
				for _, reg := range r.Regions {
					if reg.ID == "scatter" {
						if reg.Kind != eusocia.RegionScatter || reg.MaxBound != 4 || reg.NodeCount != 1 {
							t.Fatalf("scatter region = %+v, want scatter max_bound=4 with 1 node", reg)
						}
						return
					}
				}
				t.Fatalf("no scatter region in %+v", r.Regions)
			},
		},
		{
			name: "loop max=3 multiplies cost and time",
			ir: explainBaseIR(eusocia.Region{
				ID:   "root",
				Kind: eusocia.RegionGraph,
				Children: []eusocia.Region{{
					ID:       "loop",
					Kind:     eusocia.RegionLoop,
					MaxBound: 3,
					Children: []eusocia.Region{
						explainStage("iteration", []eusocia.Node{explainTestNode("iterate", 10*time.Second, 500_000)}),
					},
				}},
			}),
			wantKind:       explain.CostKindDerivedUpperBound,
			wantDerived:    "$1.50",
			wantMaxMicros:  1_500_000,
			wantCriticalMS: 30_000,
			wantWaves:      [][]string{{"iterate"}},
			checkRegions: func(t *testing.T, r explain.Report) {
				for _, reg := range r.Regions {
					if reg.ID == "loop" {
						if reg.Kind != eusocia.RegionLoop || reg.MaxBound != 3 {
							t.Fatalf("loop region = %+v, want loop max_bound=3", reg)
						}
						return
					}
				}
				t.Fatalf("no loop region in %+v", r.Regions)
			},
		},
		{
			name: "race sums alternative costs, takes max time",
			ir: explainBaseIR(eusocia.Region{
				ID:   "root",
				Kind: eusocia.RegionGraph,
				Children: []eusocia.Region{{
					ID:   "race",
					Kind: eusocia.RegionRace,
					Children: []eusocia.Region{
						explainStage("alt-a", []eusocia.Node{explainTestNode("a", 3*time.Second, 1_000_000)}),
						explainStage("alt-b", []eusocia.Node{explainTestNode("b", 7*time.Second, 2_000_000)}),
					},
				}},
			}),
			wantKind:       explain.CostKindDerivedUpperBound,
			wantDerived:    "$3.00",
			wantMaxMicros:  3_000_000,
			wantCriticalMS: 7_000,
			wantWaves:      [][]string{{"a", "b"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := explainMust(t, tc.ir)
			if r.Cost.Kind != tc.wantKind {
				t.Fatalf("Cost.Kind = %q, want %q", r.Cost.Kind, tc.wantKind)
			}
			if r.Cost.DerivedUpperUSD != tc.wantDerived {
				t.Fatalf("Cost.DerivedUpperUSD = %q, want %q (cost %+v)", r.Cost.DerivedUpperUSD, tc.wantDerived, r.Cost)
			}
			if r.Cost.HardCeilingUSD != "" {
				t.Fatalf("Cost.HardCeilingUSD = %q, want empty", r.Cost.HardCeilingUSD)
			}
			if r.Cost.MaxMicrosUSD != tc.wantMaxMicros {
				t.Fatalf("Cost.MaxMicrosUSD = %d, want %d", r.Cost.MaxMicrosUSD, tc.wantMaxMicros)
			}
			if r.CriticalPathMS != tc.wantCriticalMS {
				t.Fatalf("CriticalPathMS = %d, want %d", r.CriticalPathMS, tc.wantCriticalMS)
			}
			if got := explainWaveNodes(r); !reflect.DeepEqual(got, tc.wantWaves) {
				t.Fatalf("Waves = %v, want %v", got, tc.wantWaves)
			}
			if tc.checkRegions != nil {
				tc.checkRegions(t, r)
			}

			text := explain.RenderText(r)
			if !strings.Contains(text, "Cost: Derived upper bound") || !strings.Contains(text, tc.wantDerived) {
				t.Fatalf("RenderText missing derived cost:\n%s", text)
			}
			data := explainMustJSON(t, r)
			if !strings.Contains(string(data), `"kind": "Derived upper bound"`) ||
				!strings.Contains(string(data), `"derived_upper_usd": "`+tc.wantDerived+`"`) {
				t.Fatalf("RenderJSON missing derived cost:\n%s", data)
			}
		})
	}
}

func TestExplainHardBudgetCeiling(t *testing.T) {
	root := eusocia.Region{
		ID:       "root",
		Kind:     eusocia.RegionGraph,
		Controls: eusocia.Controls{Budget: explainPtr(explainMoney(10_000_000))},
		Nodes:    []eusocia.Node{explainTestNode("only", time.Second, 2_500_000)},
	}
	r := explainMust(t, explainBaseIR(root))

	if r.Cost.Kind != explain.CostKindHardCeiling {
		t.Fatalf("Cost.Kind = %q, want %q", r.Cost.Kind, explain.CostKindHardCeiling)
	}
	if r.Cost.HardCeilingUSD != "$10.00" {
		t.Fatalf("HardCeilingUSD = %q, want $10.00", r.Cost.HardCeilingUSD)
	}
	if r.Cost.DerivedUpperUSD != "$2.50" {
		t.Fatalf("DerivedUpperUSD = %q, want $2.50", r.Cost.DerivedUpperUSD)
	}
	if r.Cost.MaxMicrosUSD != 10_000_000 {
		t.Fatalf("MaxMicrosUSD = %d, want 10000000 (the hard ceiling)", r.Cost.MaxMicrosUSD)
	}

	text := explain.RenderText(r)
	for _, want := range []string{
		"Cost: Hard budget ceiling",
		"hard_ceiling: $10.00",
		"derived_upper_bound: $2.50",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("RenderText missing %q:\n%s", want, text)
		}
	}
	data := explainMustJSON(t, r)
	for _, want := range []string{
		`"kind": "Hard budget ceiling"`,
		`"hard_ceiling_usd": "$10.00"`,
		`"derived_upper_usd": "$2.50"`,
		`"max_micros_usd": 10000000`,
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("RenderJSON missing %q:\n%s", want, data)
		}
	}
}

func TestExplainUnknownCostWhenUnbudgeted(t *testing.T) {
	// One budgeted, one unbudgeted step at the root: with no hard
	// ceiling the total cannot be bounded, so it stays unknown rather
	// than reporting a partial sum as an upper bound.
	ir := explainBaseIR(eusocia.Region{
		ID:    "root",
		Kind:  eusocia.RegionGraph,
		Nodes: []eusocia.Node{explainTestNode("priced", time.Second, 1_000_000), explainTestNode("free", time.Second, -1)},
	})
	r := explainMust(t, ir)
	if r.Cost.Kind != explain.CostKindUnknown || r.Cost.MaxMicrosUSD != 0 || r.Cost.DerivedUpperUSD != "" {
		t.Fatalf("Cost = %+v, want Unknown cost", r.Cost)
	}
	if text := explain.RenderText(r); !strings.Contains(text, "Cost: Unknown cost") {
		t.Fatalf("RenderText missing Unknown cost:\n%s", text)
	}
}

func TestExplainLifecycleAndTelemetry(t *testing.T) {
	ir := explainFanOutIR()
	ir.Lifecycle = &eusocia.LifecycleConfig{
		Version:     "2",
		Status:      eusocia.LifecycleDeprecated,
		SunsetAfter: explainPtr(90 * 24 * time.Hour),
		SunsetAt:    "2027-01-01T00:00:00Z",
		ReplacedBy:  "release-v3",
		Reason:      "migrated",
		Retention: &eusocia.RetentionPolicy{
			KeepDetailedRuns: 100,
			KeepDetailedFor:  30 * 24 * time.Hour,
			RollupBy:         "day",
			ArchiveSource:    eusocia.ArchiveHash,
			// RetentionPolicy field order in literals is by name;
			// keep the values above authoritative.
		},
	}
	ir.Telemetry = &eusocia.TelemetryConfig{
		CaptureEnvironment: true,
		CaptureStepTimings: true,
		CaptureCosts:       true,
		SlowStepWarn:       explainPtr(5 * time.Second),
		Tags:               map[string]string{"team": "core", "owner": "platform"},
	}

	r := explainMust(t, ir)

	if r.Lifecycle == nil {
		t.Fatal("Lifecycle is nil, want summary")
	}
	if r.Lifecycle.Version != "2" || r.Lifecycle.Status != eusocia.LifecycleDeprecated || r.Lifecycle.ReplacedBy != "release-v3" {
		t.Fatalf("Lifecycle = %+v", r.Lifecycle)
	}
	if r.Lifecycle.Retention == nil || r.Lifecycle.Retention.KeepDetailedRuns != 100 ||
		r.Lifecycle.Retention.KeepDetailedFor != 720*time.Hour ||
		r.Lifecycle.Retention.RollupBy != "day" || r.Lifecycle.Retention.ArchiveSource != eusocia.ArchiveHash {
		t.Fatalf("Retention = %+v", r.Lifecycle.Retention)
	}
	if r.Telemetry == nil || !r.Telemetry.CaptureEnvironment || !r.Telemetry.CaptureStepTimings || !r.Telemetry.CaptureCosts {
		t.Fatalf("Telemetry = %+v", r.Telemetry)
	}
	if r.Telemetry.SlowStepWarn == nil || *r.Telemetry.SlowStepWarn != 5*time.Second {
		t.Fatalf("SlowStepWarn = %v, want 5s", r.Telemetry.SlowStepWarn)
	}
	if !reflect.DeepEqual(r.Telemetry.Tags, map[string]string{"owner": "platform", "team": "core"}) {
		t.Fatalf("Tags = %v", r.Telemetry.Tags)
	}

	text := explain.RenderText(r)
	for _, want := range []string{
		"Lifecycle:",
		"version: 2",
		"status: deprecated",
		"replaced_by: release-v3",
		"retention:",
		"keep_detailed_runs=100",
		"keep_detailed_for=720h0m0s",
		"rollup_by=day",
		"archive_source=hash",
		"Telemetry:",
		"capture_environment: true",
		"capture_step_timings: true",
		"capture_costs: true",
		"slow_step_warn: 5s",
		"owner=platform",
		"team=core",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("RenderText missing %q:\n%s", want, text)
		}
	}

	data := explainMustJSON(t, r)
	for _, want := range []string{
		`"lifecycle": {`,
		`"version": "2"`,
		`"status": "deprecated"`,
		`"replaced_by": "release-v3"`,
		`"retention": {`,
		`"keep_detailed_runs": 100`,
		`"rollup_by": "day"`,
		`"archive_source": "hash"`,
		`"telemetry": {`,
		`"capture_environment": true`,
		`"capture_step_timings": true`,
		`"capture_costs": true`,
		`"slow_step_warn":`,
		`"owner": "platform"`,
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("RenderJSON missing %q:\n%s", want, data)
		}
	}

	// The JSON is valid and round-trips into an equal Report.
	var decoded explain.Report
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("RenderJSON produced invalid JSON: %v\n%s", err, data)
	}
	if !reflect.DeepEqual(decoded, r) {
		t.Fatalf("JSON round trip mismatch\n got: %+v\nwant: %+v\njson:\n%s", decoded, r, data)
	}
}

func TestExplainLifecycleTelemetryAbsent(t *testing.T) {
	r := explainMust(t, explainFanOutIR())
	if r.Lifecycle != nil || r.Telemetry != nil {
		t.Fatalf("Lifecycle/Telemetry = %+v / %+v, want nil", r.Lifecycle, r.Telemetry)
	}
	text := explain.RenderText(r)
	if strings.Contains(text, "Lifecycle:") || strings.Contains(text, "Telemetry:") {
		t.Fatalf("RenderText mentions absent lifecycle/telemetry:\n%s", text)
	}
	data := explainMustJSON(t, r)
	if strings.Contains(string(data), `"lifecycle"`) || strings.Contains(string(data), `"telemetry"`) {
		t.Fatalf("RenderJSON mentions absent lifecycle/telemetry:\n%s", data)
	}
}

func TestExplainDeterministicJSON(t *testing.T) {
	ir := explainFanOutIR()
	r1 := explainMust(t, ir)
	r2 := explainMust(t, ir)

	first := explainMustJSON(t, r1)
	if again := explainMustJSON(t, r1); !bytes.Equal(first, again) {
		t.Fatalf("RenderJSON not deterministic for same report\nfirst:\n%s\nagain:\n%s", first, again)
	}
	if second := explainMustJSON(t, r2); !bytes.Equal(first, second) {
		t.Fatalf("Explain+RenderJSON not deterministic across calls\nfirst:\n%s\nsecond:\n%s", first, second)
	}
	if !bytes.HasSuffix(first, []byte("\n")) {
		t.Fatal("RenderJSON output should end with a newline")
	}
	var decoded explain.Report
	if err := json.Unmarshal(first, &decoded); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
}

func TestExplainCycle(t *testing.T) {
	ir := explainBaseIR(eusocia.Region{
		ID:    "root",
		Kind:  eusocia.RegionGraph,
		Nodes: []eusocia.Node{explainTestNode("a", 0, -1), explainTestNode("b", 0, -1)},
		Edges: []eusocia.Edge{explainEdge("a", "b"), explainEdge("b", "a")},
	})
	if _, err := explain.Explain(ir); err == nil {
		t.Fatal("Explain(cyclic IR) succeeded, want cycle error")
	} else if !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("Explain(cyclic IR) error = %q, want cycle mention", err)
	}
}

func TestRenderEmptyReport(t *testing.T) {
	text := explain.RenderText(explain.Report{})
	if !strings.Contains(text, "(unnamed pipeline)") || !strings.Contains(text, "Cost: Unknown cost") {
		t.Fatalf("RenderText(empty) = %q", text)
	}
	data, err := explain.RenderJSON(explain.Report{})
	if err != nil {
		t.Fatalf("RenderJSON(empty): %v", err)
	}
	var decoded explain.Report
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("RenderJSON(empty) invalid JSON: %v\n%s", err, data)
	}
	if decoded.Cost.Kind != explain.CostKindUnknown {
		t.Fatalf("empty report JSON cost kind = %q, want %q", decoded.Cost.Kind, explain.CostKindUnknown)
	}
	// Nil slices render as JSON arrays, not null.
	for _, want := range []string{`"dialects": []`, `"waves": []`, `"regions": []`, `"resource_claims": []`, `"effects": []`} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("RenderJSON(empty) missing %q:\n%s", want, data)
		}
	}
}

func TestExplainRejectsExcessiveNestingDepth(t *testing.T) {
	leaf := eusocia.Region{
		ID:    "leaf",
		Kind:  eusocia.RegionStage,
		Nodes: []eusocia.Node{explainTestNode("n", 0, -1)},
	}
	cur := leaf
	for i := 0; i < 600; i++ {
		cur = eusocia.Region{
			ID:       "r",
			Kind:     eusocia.RegionStage,
			Children: []eusocia.Region{cur},
		}
	}
	ir := explainBaseIR(cur)
	if _, err := explain.Explain(ir); err == nil || !strings.Contains(err.Error(), "depth") {
		t.Fatalf("Explain(depth 600) = %v, want max nesting depth error", err)
	}
}

func TestExplainEffectPolicies(t *testing.T) {
	n := explainTestNode("send", 0, -1)
	n.Effects = []eusocia.Effect{"idempotent", "external.write"}
	report, err := explain.Explain(explainBaseIR(explainStage("s", []eusocia.Node{n})))
	if err != nil {
		t.Fatal(err)
	}
	text := explain.RenderText(report)
	if !strings.Contains(text, "send [external.write idempotent]  cache=false  retry=true  region_retry=false") {
		t.Fatalf("missing effect restrictions: %s", text)
	}
	data, err := explain.RenderJSON(report)
	if err != nil {
		t.Fatal(err)
	}
	var decoded explain.Report
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.EffectPolicies) != 1 || decoded.EffectPolicies[0].Cache || !decoded.EffectPolicies[0].Retry || decoded.EffectPolicies[0].RegionRetry {
		t.Fatalf("wrong policy in JSON: %s", data)
	}
}
