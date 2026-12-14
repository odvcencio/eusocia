package eusocia

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func contractsBaseIR() *IR {
	timeout := 30 * time.Second
	concurrency := 4
	budget := Money{Micros: 2_500_000, Currency: "USD"}

	literal := func(v Value) Expr {
		return Expr{Kind: ExprLiteral, Literal: &v}
	}

	return &IR{
		Version: IRVersion,
		Dialects: []DialectRef{
			{Name: "core", Version: "v1"},
			{Name: "py", Version: "v1"},
		},
		Inputs: []Parameter{
			{
				Name:   "environment",
				Type:   Type{Kind: TypeString},
				Origin: Origin{File: "pipeline.eus", StartLine: 1, StartCol: 1, EndLine: 1, EndCol: 14},
			},
			{
				Name:    "retries",
				Type:    Type{Kind: TypeInt},
				Default: &Value{Kind: ValueInt, Int: 2},
				Origin:  Origin{File: "pipeline.eus", StartLine: 2, StartCol: 1, EndLine: 2, EndCol: 8},
			},
		},
		Root: Region{
			ID:   "root",
			Kind: RegionGraph,
			Controls: Controls{
				Concurrency: &concurrency,
			},
			Nodes: []Node{
				{
					ID:       "build",
					Kind:     KindRef{Dialect: "core", Name: "run", Version: "v1"},
					Label:    "build",
					RegionID: "root",
					Config: []Attribute{
						{Name: "argv", Value: literal(Value{Kind: ValueList, List: []Value{{Kind: ValueString, String: "make"}, {Kind: ValueString, String: "all"}}})},
						{Name: "budget", Value: literal(Value{Kind: ValueMoney, Money: Money{Micros: 500_000, Currency: "USD"}})},
					},
					Outputs: []Output{
						{Name: "artifact", Type: Type{Kind: TypeArtifact, Elem: &Type{Kind: TypePath}}},
						{Name: "log", Type: Type{Kind: TypeString}},
					},
					Claims: []Claim{
						{Path: "/work/out", Symbol: "out", Mode: "write"},
						{Path: "/work/src", Symbol: "src", Mode: "read"},
					},
					Effects: []Effect{"execute", "write"},
					Controls: Controls{
						Timeout: &timeout,
						Budget:  &budget,
					},
					Origin: Origin{File: "pipeline.eus", StartLine: 4, StartCol: 2, EndLine: 6, EndCol: 3},
				},
				{
					ID:       "test",
					Kind:     KindRef{Dialect: "core", Name: "run", Version: "v1"},
					Label:    "test",
					RegionID: "root",
					Inputs: []Binding{
						{Port: "stdin", Value: Expr{Kind: ExprPort, Port: "build.log"}},
					},
					Config: []Attribute{
						{Name: "command", Value: literal(Value{Kind: ValueString, String: "go test ./..."})},
					},
					Effects: []Effect{"execute"},
					Origin:  Origin{File: "pipeline.eus", StartLine: 8, StartCol: 2, EndLine: 8, EndCol: 20},
				},
			},
			Edges: []Edge{
				{
					From:   Endpoint{Node: "build", Port: "log"},
					To:     Endpoint{Node: "test", Port: "stdin"},
					Kind:   EdgePipe,
					Origin: Origin{File: "pipeline.eus", StartLine: 6, StartCol: 10, EndLine: 6, EndCol: 12},
				},
				{
					From:   Endpoint{Node: "build", Port: "artifact"},
					To:     Endpoint{Node: "test", Port: "artifact"},
					Kind:   EdgeRequiresSuccess,
					Origin: Origin{File: "pipeline.eus", StartLine: 7, StartCol: 2, EndLine: 7, EndCol: 6},
				},
			},
			Exports: []Output{
				{Name: "result", Type: Type{Kind: TypeString}},
				{Name: "artifact", Type: Type{Kind: TypeArtifact}},
			},
		},
		Lifecycle: &LifecycleConfig{Version: "1", Status: LifecycleActive},
		Telemetry: &TelemetryConfig{CaptureEnvironment: true, CaptureCosts: true, Tags: map[string]string{"owner": "platform"}},
		Metadata: Metadata{
			Name:         "release",
			SourceDigest: "sha256:abc123",
			Labels:       map[string]string{"tier": "gold", "team": "core"},
		},
	}
}

func TestContractsSemanticHash(t *testing.T) {
	tests := []struct {
		name     string
		mutate   func(*IR)
		wantSame bool
	}{
		{
			name:     "identical IRs",
			mutate:   func(*IR) {},
			wantSame: true,
		},
		{
			name: "origins differ",
			mutate: func(ir *IR) {
				ir.Inputs[0].Origin = Origin{File: "other.eus", StartLine: 100, StartCol: 9, EndLine: 101, EndCol: 2}
				ir.Root.Nodes[0].Origin = Origin{File: "renamed.eus", StartLine: 500}
				ir.Root.Edges[0].Origin.StartCol = 999
				ir.Root.Edges[1].Origin.File = "elsewhere.eus"
			},
			wantSame: true,
		},
		{
			name: "source digest differs",
			mutate: func(ir *IR) {
				ir.Metadata.SourceDigest = "sha256:different"
			},
			wantSame: true,
		},
		{
			name: "unordered collections reordered",
			mutate: func(ir *IR) {
				ir.Dialects[0], ir.Dialects[1] = ir.Dialects[1], ir.Dialects[0]
				ir.Inputs[0], ir.Inputs[1] = ir.Inputs[1], ir.Inputs[0]
				ir.Root.Nodes[0], ir.Root.Nodes[1] = ir.Root.Nodes[1], ir.Root.Nodes[0]
				ir.Root.Edges[0], ir.Root.Edges[1] = ir.Root.Edges[1], ir.Root.Edges[0]
				ir.Root.Exports[0], ir.Root.Exports[1] = ir.Root.Exports[1], ir.Root.Exports[0]

				// Find the build node wherever it now sits.
				for i := range ir.Root.Nodes {
					if ir.Root.Nodes[i].ID == "build" {
						n := &ir.Root.Nodes[i]
						n.Config[0], n.Config[1] = n.Config[1], n.Config[0]
						n.Claims[0], n.Claims[1] = n.Claims[1], n.Claims[0]
						n.Effects[0], n.Effects[1] = n.Effects[1], n.Effects[0]
						n.Outputs[0], n.Outputs[1] = n.Outputs[1], n.Outputs[0]
					}
				}
			},
			wantSame: true,
		},
		{
			name: "nil versus empty collections",
			mutate: func(ir *IR) {
				ir.Root.Nodes[1].Outputs = []Output{}
				ir.Root.Nodes[1].Claims = []Claim{}
				ir.Root.Nodes[1].Inputs[0].Value.Record = map[string]Expr{}
			},
			wantSame: true,
		},
		{
			name: "node label differs",
			mutate: func(ir *IR) {
				ir.Root.Nodes[0].Label = "compile"
			},
			wantSame: false,
		},
		{
			name: "config value differs",
			mutate: func(ir *IR) {
				ir.Root.Nodes[0].Config[1].Value.Literal.Money.Micros++
			},
			wantSame: false,
		},
		{
			name: "config list order differs",
			mutate: func(ir *IR) {
				list := ir.Root.Nodes[0].Config[0].Value.Literal.List
				list[0], list[1] = list[1], list[0]
			},
			wantSame: false,
		},
		{
			name: "edge kind differs",
			mutate: func(ir *IR) {
				ir.Root.Edges[0].Kind = EdgeData
			},
			wantSame: false,
		},
		{
			name: "input default differs",
			mutate: func(ir *IR) {
				ir.Inputs[1].Default.Int = 3
			},
			wantSame: false,
		},
		{
			name: "budget differs",
			mutate: func(ir *IR) {
				ir.Root.Nodes[0].Controls.Budget.Micros += 1
			},
			wantSame: false,
		},
		{
			name: "metadata label differs",
			mutate: func(ir *IR) {
				ir.Metadata.Labels["team"] = "other"
			},
			wantSame: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			base := contractsBaseIR()
			mutated := contractsBaseIR()
			tc.mutate(mutated)

			baseHash, err := base.SemanticHash()
			if err != nil {
				t.Fatalf("base SemanticHash: %v", err)
			}
			mutatedHash, err := mutated.SemanticHash()
			if err != nil {
				t.Fatalf("mutated SemanticHash: %v", err)
			}
			if baseHash == "" {
				t.Fatal("SemanticHash returned empty hash")
			}
			same := baseHash == mutatedHash
			if same != tc.wantSame {
				t.Fatalf("SemanticHash same=%v, wantSame=%v (base=%s mutated=%s)", same, tc.wantSame, baseHash, mutatedHash)
			}
		})
	}
}

func TestContractsSemanticHashNilAndNoMutation(t *testing.T) {
	if _, err := (*IR)(nil).SemanticHash(); err == nil {
		t.Fatal("SemanticHash on nil IR: want error, got nil")
	}

	ir := contractsBaseIR()
	firstNode := ir.Root.Nodes[0].ID
	firstEffect := ir.Root.Nodes[0].Effects[0]
	if _, err := ir.SemanticHash(); err != nil {
		t.Fatalf("SemanticHash: %v", err)
	}
	if ir.Root.Nodes[0].ID != firstNode {
		t.Fatalf("SemanticHash mutated node order: got first node %q, want %q", ir.Root.Nodes[0].ID, firstNode)
	}
	if ir.Root.Nodes[0].Effects[0] != firstEffect {
		t.Fatalf("SemanticHash mutated effects order: got %q, want %q", ir.Root.Nodes[0].Effects[0], firstEffect)
	}
}

func TestContractsSemanticHashSequentialOrderSensitive(t *testing.T) {
	makeIR := func(kind RegionKind) *IR {
		return &IR{
			Version: IRVersion,
			Root: Region{
				ID:   "root",
				Kind: kind,
				Nodes: []Node{
					{ID: "a", Kind: KindRef{Dialect: "core", Name: "run"}},
					{ID: "b", Kind: KindRef{Dialect: "core", Name: "run"}},
				},
				Children: []Region{
					{ID: "root.x", Kind: RegionStage},
					{ID: "root.y", Kind: RegionStage},
				},
			},
		}
	}
	hash := func(ir *IR) string {
		t.Helper()
		h, err := ir.SemanticHash()
		if err != nil {
			t.Fatalf("SemanticHash: %v", err)
		}
		return h
	}

	// RegionSeq: node order is semantic, so swapping nodes changes the hash.
	seq := makeIR(RegionSeq)
	seqNodesSwapped := makeIR(RegionSeq)
	seqNodesSwapped.Root.Nodes[0], seqNodesSwapped.Root.Nodes[1] = seqNodesSwapped.Root.Nodes[1], seqNodesSwapped.Root.Nodes[0]
	if hash(seq) == hash(seqNodesSwapped) {
		t.Error("RegionSeq node order: swapping nodes did not change SemanticHash, want different")
	}

	// RegionSeq: child order is semantic, so swapping children changes the hash.
	seqChildrenSwapped := makeIR(RegionSeq)
	seqChildrenSwapped.Root.Children[0], seqChildrenSwapped.Root.Children[1] = seqChildrenSwapped.Root.Children[1], seqChildrenSwapped.Root.Children[0]
	if hash(seq) == hash(seqChildrenSwapped) {
		t.Error("RegionSeq child order: swapping children did not change SemanticHash, want different")
	}

	// Identical RegionSeq IRs hash identically.
	if hash(seq) != hash(makeIR(RegionSeq)) {
		t.Error("identical RegionSeq IRs: SemanticHash differs")
	}

	// Non-RegionSeq regions keep sorting: node and child order there is
	// not semantic, so swapping either leaves the hash unchanged.
	graph := makeIR(RegionGraph)
	graphSwapped := makeIR(RegionGraph)
	graphSwapped.Root.Nodes[0], graphSwapped.Root.Nodes[1] = graphSwapped.Root.Nodes[1], graphSwapped.Root.Nodes[0]
	graphSwapped.Root.Children[0], graphSwapped.Root.Children[1] = graphSwapped.Root.Children[1], graphSwapped.Root.Children[0]
	if hash(graph) != hash(graphSwapped) {
		t.Error("RegionGraph node/child order: swapping did not preserve SemanticHash, want same")
	}

	// A RegionSeq nested inside a graph region is still order-sensitive:
	// the parent sorts its children, but the seq child's nodes keep order.
	nested := func() *IR {
		return &IR{
			Version: IRVersion,
			Root: Region{
				ID:   "root",
				Kind: RegionGraph,
				Children: []Region{{
					ID:   "root.seq",
					Kind: RegionSeq,
					Nodes: []Node{
						{ID: "a", Kind: KindRef{Dialect: "core", Name: "run"}},
						{ID: "b", Kind: KindRef{Dialect: "core", Name: "run"}},
					},
				}},
			},
		}
	}
	nestedSwapped := nested()
	nodes := nestedSwapped.Root.Children[0].Nodes
	nodes[0], nodes[1] = nodes[1], nodes[0]
	if hash(nested()) == hash(nestedSwapped) {
		t.Error("nested RegionSeq node order: swapping nodes did not change SemanticHash, want different")
	}
}

func TestContractsParseMoneyUSD(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		wantMicros int64
		wantString string
	}{
		{name: "fifty cents", input: "$0.50", wantMicros: 500000, wantString: "$0.50"},
		{name: "whole dollars", input: "$1", wantMicros: 1000000, wantString: "$1.00"},
		{name: "bare amount", input: "12.34", wantMicros: 12340000, wantString: "$12.34"},
		{name: "one decimal digit", input: "$3.5", wantMicros: 3500000, wantString: "$3.50"},
		{name: "exact micros", input: "$1.234567", wantMicros: 1234567, wantString: "$1.234567"},
		{name: "single micro", input: "$0.000001", wantMicros: 1, wantString: "$0.000001"},
		{name: "zero", input: "$0", wantMicros: 0, wantString: "$0.00"},
		{name: "negative", input: "-$2.50", wantMicros: -2500000, wantString: "-$2.50"},
		{name: "negative after dollar", input: "$-2.50", wantMicros: -2500000, wantString: "-$2.50"},
		{name: "trailing zeros trimmed beyond cents", input: "$1.234500", wantMicros: 1234500, wantString: "$1.2345"},
		{name: "surrounding spaces", input: "  $4.25  ", wantMicros: 4250000, wantString: "$4.25"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseMoneyUSD(tc.input)
			if err != nil {
				t.Fatalf("ParseMoneyUSD(%q): %v", tc.input, err)
			}
			if got.Micros != tc.wantMicros {
				t.Fatalf("ParseMoneyUSD(%q) micros = %d, want %d", tc.input, got.Micros, tc.wantMicros)
			}
			if got.Currency != "USD" {
				t.Fatalf("ParseMoneyUSD(%q) currency = %q, want USD", tc.input, got.Currency)
			}
			if got.String() != tc.wantString {
				t.Fatalf("ParseMoneyUSD(%q).String() = %q, want %q", tc.input, got.String(), tc.wantString)
			}
			// Round-trip: parsing the rendered form is stable.
			again, err := ParseMoneyUSD(got.String())
			if err != nil {
				t.Fatalf("reparse %q: %v", got.String(), err)
			}
			if again != got {
				t.Fatalf("round trip mismatch: got %+v, want %+v", again, got)
			}
		})
	}
}

func TestContractsParseMoneyUSDInvalid(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{name: "empty", input: ""},
		{name: "spaces only", input: "   "},
		{name: "dollar only", input: "$"},
		{name: "letters", input: "abc"},
		{name: "too many fractional digits", input: "$1.2345678"},
		{name: "multiple decimal points", input: "$1.2.3"},
		{name: "comma separator", input: "$1,000.00"},
		{name: "internal space", input: "$1 000"},
		{name: "double negative", input: "--$1.00"},
		{name: "decimal point only", input: "$."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := ParseMoneyUSD(tc.input); err == nil {
				t.Fatalf("ParseMoneyUSD(%q) = %+v, want error", tc.input, got)
			}
		})
	}
}

func TestContractsMoneyString(t *testing.T) {
	tests := []struct {
		name string
		in   Money
		want string
	}{
		{name: "zero", in: Money{Micros: 0, Currency: "USD"}, want: "$0.00"},
		{name: "cents", in: Money{Micros: 500000, Currency: "USD"}, want: "$0.50"},
		{name: "exact micros", in: Money{Micros: 1234567, Currency: "USD"}, want: "$1.234567"},
		{name: "negative micros", in: Money{Micros: -1, Currency: "USD"}, want: "-$0.000001"},
		{name: "ten thousand dollars", in: Money{Micros: 10_000_000_000, Currency: "USD"}, want: "$10000.00"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.in.String(); got != tc.want {
				t.Fatalf("Money%+v.String() = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestContractsKindBuilder(t *testing.T) {
	defaultValue := &Value{Kind: ValueInt, Int: 3}
	spec := NewKind("run").
		Describe("run a command").
		Label(true).
		Require("argv", Type{Kind: TypeList, Elem: &Type{Kind: TypeString}}, "structured argv").
		Optional("retries", Type{Kind: TypeInt}, defaultValue, "retry count").
		Child(KindRef{Dialect: "core", Name: "stage", Version: "v1"}, 1, 4).
		Input("stdin", Type{Kind: TypeString}).
		Output("result", Type{Kind: TypeString}).
		Effects(Effect("execute"), Effect("read")).
		AllControls().
		Build()

	if spec.Description != "run a command" {
		t.Fatalf("Description = %q, want %q", spec.Description, "run a command")
	}
	if !spec.RequiresLabel {
		t.Fatal("RequiresLabel = false, want true")
	}

	argv, ok := spec.Attributes["argv"]
	if !ok {
		t.Fatal("missing required attribute argv")
	}
	if !argv.Required || argv.Default != nil || argv.Description != "structured argv" {
		t.Fatalf("argv attribute = %+v, want required with description and no default", argv)
	}
	if argv.Type.Kind != TypeList || argv.Type.Elem == nil || argv.Type.Elem.Kind != TypeString {
		t.Fatalf("argv type = %+v, want list of string", argv.Type)
	}

	retries, ok := spec.Attributes["retries"]
	if !ok {
		t.Fatal("missing optional attribute retries")
	}
	if retries.Required || retries.Default == nil || !reflect.DeepEqual(*retries.Default, *defaultValue) {
		t.Fatalf("retries attribute = %+v (default %v), want optional with default %+v", retries, retries.Default, *defaultValue)
	}

	child, ok := spec.Children["stage"]
	if !ok {
		t.Fatalf("missing child spec keyed by stage, got %v", spec.Children)
	}
	if child.Kind != (KindRef{Dialect: "core", Name: "stage", Version: "v1"}) || child.Min != 1 || child.Max != 4 {
		t.Fatalf("child = %+v, want core/stage v1 with min 1 max 4", child)
	}

	if len(spec.Inputs) != 1 || spec.Inputs[0].Name != "stdin" || spec.Inputs[0].Type.Kind != TypeString {
		t.Fatalf("inputs = %+v, want one stdin string input", spec.Inputs)
	}
	if len(spec.Outputs) != 1 || spec.Outputs[0].Name != "result" {
		t.Fatalf("outputs = %+v, want one result output", spec.Outputs)
	}
	if len(spec.Effects) != 2 || spec.Effects[0] != Effect("execute") || spec.Effects[1] != Effect("read") {
		t.Fatalf("effects = %+v, want [execute read]", spec.Effects)
	}
	if spec.Controls != (ControlSet{Timeout: true, Retry: true, Budget: true, Cache: true, Condition: true}) {
		t.Fatalf("controls = %+v, want all controls enabled", spec.Controls)
	}
}

func TestContractsKindBuilderDefaults(t *testing.T) {
	spec := NewKind("noop").Build()
	if spec.RequiresLabel {
		t.Fatal("RequiresLabel = true, want false by default")
	}
	if spec.Attributes == nil || spec.Children == nil {
		t.Fatalf("Build returned nil maps: %+v", spec)
	}
	if len(spec.Attributes) != 0 || len(spec.Children) != 0 || len(spec.Inputs) != 0 || len(spec.Effects) != 0 {
		t.Fatalf("empty kind spec = %+v, want empty collections", spec)
	}
}

func TestContractsDiagnosticFormat(t *testing.T) {
	tests := []struct {
		name string
		in   Diagnostic
		want string
	}{
		{
			name: "error with code location and hint",
			in: Diagnostic{
				Code:     "EUS4201",
				Severity: SeverityError,
				Message:  "target does not support bounded scatter",
				Primary:  Span{File: "pipeline.eus", StartLine: 3, StartCol: 5},
				Hint:     "choose a target with BoundedScatter",
			},
			want: "pipeline.eus:3:5: error[EUS4201]: target does not support bounded scatter (hint: choose a target with BoundedScatter)",
		},
		{
			name: "warning without code or location",
			in:   Diagnostic{Severity: SeverityWarning, Message: "careful"},
			want: "warning: careful",
		},
		{
			name: "empty severity defaults to error",
			in:   Diagnostic{Message: "oops"},
			want: "error: oops",
		},
		{
			name: "info with file and line only",
			in: Diagnostic{
				Severity: SeverityInfo,
				Message:  "note",
				Primary:  Span{File: "pipeline.eus", StartLine: 7},
			},
			want: "pipeline.eus:7: info: note",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.in.Format(); got != tc.want {
				t.Fatalf("Format() = %q, want %q", got, tc.want)
			}
			if got := tc.in.Error(); got != tc.want {
				t.Fatalf("Error() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestContractsHasErrors(t *testing.T) {
	tests := []struct {
		name  string
		diags []Diagnostic
		want  bool
	}{
		{name: "nil", diags: nil, want: false},
		{name: "empty", diags: []Diagnostic{}, want: false},
		{name: "warnings only", diags: []Diagnostic{{Severity: SeverityWarning, Message: "w"}}, want: false},
		{name: "info only", diags: []Diagnostic{{Severity: SeverityInfo, Message: "i"}}, want: false},
		{name: "single error", diags: []Diagnostic{{Severity: SeverityError, Message: "e"}}, want: true},
		{
			name: "mixed",
			diags: []Diagnostic{
				{Severity: SeverityInfo, Message: "i"},
				{Severity: SeverityWarning, Message: "w"},
				{Severity: SeverityError, Message: "e"},
			},
			want: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := HasErrors(tc.diags); got != tc.want {
				t.Fatalf("HasErrors(%+v) = %v, want %v", tc.diags, got, tc.want)
			}
		})
	}
}

func contractsJSONRoundTrip[T any](t *testing.T, in T) {
	t.Helper()
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("unmarshal %s: %v", data, err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("JSON round trip mismatch\n in: %#v\nout: %#v\njson: %s", in, out, data)
	}
}

func contractsSampleRollup() RollupSummary {
	return RollupSummary{
		PipelineID:       "release",
		SemanticPlanHash: "abc123",
		ConfigVersion:    "2",
		EnvFingerprint:   "env1",
		Environment: EnvironmentSnapshot{
			Target:          "eusocia-native",
			HostClass:       "ci",
			OS:              "linux",
			Arch:            "arm64",
			CPUCount:        8,
			GitCommit:       "deadbeef",
			GitBranch:       "main",
			GitDirty:        false,
			EusociaVersion:  "0.1.0",
			AdapterVersions: map[string]string{"py": "1.2.0"},
			Fingerprint:     "env1",
		},
		RunCount:           3,
		SuccessCount:       2,
		DomainFailCount:    1,
		InfraFailCount:     0,
		CanceledCount:      0,
		FirstRunAt:         "2026-01-01T00:00:00Z",
		LastRunAt:          "2026-01-03T00:00:00Z",
		TotalDuration:      DurationStats{MinMS: 100, MeanMS: 150.5, P50MS: 140, P95MS: 200, P99MS: 210, MaxMS: 220, SumMS: 451},
		TotalCostMicrosUSD: 750000,
		Steps: map[string]StepRollup{
			"build": {Kind: "build", Count: 3, PassCount: 2, FailCount: 1, Duration: DurationStats{MinMS: 50, MeanMS: 60.5, P50MS: 55, P95MS: 80, P99MS: 90, MaxMS: 95, SumMS: 181}, CostMicrosUSD: 750000},
		},
		FoldedRunIDsDigest: "folded1",
	}
}

func TestContractsJSONRoundTrip(t *testing.T) {
	tests := []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "AdapterManifest",
			run: func(t *testing.T) {
				contractsJSONRoundTrip(t, AdapterManifest{
					Version:        AdapterVersion,
					Name:           "python-runtime",
					Dialect:        "py",
					DialectVersion: "3.12",
					Description:    "BYO Python runtime",
					Kinds: []AdapterKindManifest{
						{
							Name:          "py.run",
							Description:   "run python code",
							RequiresLabel: true,
							Attributes: map[string]AdapterAttrManifest{
								"code":     {Type: "string", Required: true, Description: "source code"},
								"platform": {Type: "string", Required: false, Description: "platform", Deprecated: "use runtime"},
							},
							Inputs:  []AdapterPortManifest{{Name: "stdin", Type: "string", Required: false}},
							Outputs: []AdapterPortManifest{{Name: "result", Type: "string", Required: true}},
							Effects: []Effect{"execute"},
						},
					},
					Capabilities: Capabilities{Retry: true, StructuredArgv: true, RunTelemetry: false},
				})
			},
		},
		{
			name: "AdapterInvokeRequest",
			run: func(t *testing.T) {
				contractsJSONRoundTrip(t, AdapterInvokeRequest{
					NodeID: "node-1",
					Kind:   "py.run",
					Config: map[string]Value{
						"code":     {Kind: ValueString, String: "print(1)"},
						"count":    {Kind: ValueInt, Int: 3},
						"enabled":  {Kind: ValueBool, Bool: false},
						"budget":   {Kind: ValueMoney, Money: Money{Micros: 125000, Currency: "USD"}},
						"steps":    {Kind: ValueList, List: []Value{{Kind: ValueString, String: "a"}}},
						"secret":   {Kind: ValueSecretRef, SecretRef: "api-key"},
						"artifact": {Kind: ValueArtifactRef, ArtifactRef: "build-output"},
						"env":      {Kind: ValueEnvRef, EnvRef: "HOME"},
						"when":     {Kind: ValueDuration, Duration: 1500 * time.Millisecond},
					},
					Artifacts:        map[string]string{"input": "/work/in.txt"},
					Secrets:          map[string]string{"api-key": "s3cr3t"},
					WorkspaceDir:     "/work/node-1",
					CapabilitySocket: "/run/cap.sock",
					TimeoutMS:        30000,
				})
			},
		},
		{
			name: "AdapterResult",
			run: func(t *testing.T) {
				contractsJSONRoundTrip(t, AdapterResult{
					Status: AdapterStatusOK,
					Outputs: map[string]Value{
						"result": {Kind: ValueString, String: "done"},
						"count":  {Kind: ValueInt, Int: 0},
					},
					EvidenceDigests: map[string]string{"log": "sha256:feed"},
					CostMicrosUSD:   42000,
				})
			},
		},
		{
			name: "AdapterResultDomainFailed",
			run: func(t *testing.T) {
				contractsJSONRoundTrip(t, AdapterResult{
					Status:        AdapterStatusDomainFailed,
					Error:         "assertion failed",
					CostMicrosUSD: 1000,
				})
			},
		},
		{
			name: "RunDiagnostic",
			run: func(t *testing.T) {
				contractsJSONRoundTrip(t, RunDiagnostic{
					RunID:              "run-7",
					RunNumber:          7,
					PipelineID:         "release",
					SourcePath:         "pipelines/release.eus",
					SourceDigest:       "sha256:abc123",
					SemanticPlanHash:   "plan456",
					ConfigVersion:      "2",
					LifecycleStatus:    LifecycleActive,
					Environment:        contractsSampleRollup().Environment,
					StartedAt:          "2026-01-03T00:00:00Z",
					FinishedAt:         "2026-01-03T00:01:00Z",
					TotalDurationMS:    60000,
					QueueDurationMS:    250,
					Status:             "ok",
					TotalCostMicrosUSD: 750000,
					Steps: []StepDiagnostic{
						{
							NodeID:          "build",
							Kind:            "core.run",
							RegionID:        "root",
							Attempt:         1,
							Status:          "ok",
							StartedAt:       "2026-01-03T00:00:01Z",
							FinishedAt:      "2026-01-03T00:00:30Z",
							DurationMS:      29000,
							QueueMS:         100,
							CacheHit:        true,
							CostMicrosUSD:   700000,
							Adapter:         "py@1.2.0",
							SlowWarning:     false,
							EvidenceDigests: []string{"sha256:feed"},
						},
						{
							NodeID:        "test",
							Kind:          "core.run",
							RegionID:      "root",
							Attempt:       2,
							Status:        "ok",
							StartedAt:     "2026-01-03T00:00:31Z",
							FinishedAt:    "2026-01-03T00:00:59Z",
							DurationMS:    28000,
							QueueMS:       50,
							CacheHit:      false,
							CostMicrosUSD: 50000,
						},
					},
					Tags: map[string]string{"trigger": "ci"},
				})
			},
		},
		{
			name: "RollupSummary",
			run: func(t *testing.T) {
				contractsJSONRoundTrip(t, contractsSampleRollup())
			},
		},
		{
			name: "SunsetRecord",
			run: func(t *testing.T) {
				contractsJSONRoundTrip(t, SunsetRecord{
					PipelineID:       "release",
					SourcePath:       "pipelines/release-v1.eus",
					ConfigVersion:    "1",
					SourceDigest:     "sha256:abc123",
					SemanticPlanHash: "plan456",
					SunsetAt:         "2026-02-01T00:00:00Z",
					Reason:           "migrated to v2",
					ReplacedBy:       "pipelines/release.eus",
					ArchiveMode:      ArchiveCompressed,
					SourceGzipBase64: "H4sIAAAAAAAAAwMAAAAAAAAAAA==",
					TotalRuns:        3,
					Rollups:          []RollupSummary{contractsSampleRollup()},
				})
			},
		},
		{
			name: "IR",
			run: func(t *testing.T) {
				contractsJSONRoundTrip(t, *contractsBaseIR())
			},
		},
		{
			name: "MessageEnvelopeInvoke",
			run: func(t *testing.T) {
				contractsJSONRoundTrip(t, MessageEnvelope{
					Type: AdapterMessageInvoke,
					ID:   "msg-1",
					Invoke: &AdapterInvokeRequest{
						NodeID:    "node-1",
						Kind:      "py.run",
						TimeoutMS: 1000,
					},
				})
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, tc.run)
	}
}

func TestContractsConstants(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want string
	}{
		{name: "IRVersion", got: IRVersion, want: "eusocia.ir/v1"},
		{name: "AdapterVersion", got: AdapterVersion, want: "eusocia.adapter/v1"},
		{name: "RegionGraph", got: string(RegionGraph), want: "graph"},
		{name: "RegionLoop", got: string(RegionLoop), want: "loop"},
		{name: "EdgeRequiresSuccess", got: string(EdgeRequiresSuccess), want: "requires_success"},
		{name: "TypeMoney", got: string(TypeMoney), want: "money"},
		{name: "SeverityError", got: string(SeverityError), want: "error"},
		{name: "LifecycleSunset", got: string(LifecycleSunset), want: "sunset"},
		{name: "AdapterStatusDomainFailed", got: AdapterStatusDomainFailed, want: "domain_failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Fatalf("%s = %q, want %q", tc.name, tc.got, tc.want)
			}
		})
	}
}
