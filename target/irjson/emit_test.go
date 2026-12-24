package irjson_test

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	irjson "github.com/odvcencio/eusocia/target/irjson"
)

// Compile-time interface conformance, exercised through the public API.
var (
	_ eusocia.Target  = irjson.NewTarget()
	_ eusocia.Emitter = irjson.NewEmitter()
)

func ptr[T any](v T) *T { return &v }

func literalExpr(v eusocia.Value) eusocia.Expr {
	return eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &v}
}

func identExpr(name string) eusocia.Expr {
	return eusocia.Expr{Kind: eusocia.ExprIdent, Ident: name}
}

func fullControls() eusocia.Controls {
	return eusocia.Controls{
		Timeout: ptr(30 * time.Second),
		Retry: &eusocia.RetryPolicy{
			AdditionalAttempts: 2,
			InitialBackoff:     250 * time.Millisecond,
			Fallback: &eusocia.Invocation{
				Callee: eusocia.KindRef{Dialect: "core", Name: "run", Version: "v1"},
				Config: []eusocia.Attribute{
					{Name: "command", Value: literalExpr(eusocia.Value{Kind: eusocia.ValueString, String: "echo fallback"})},
				},
			},
		},
		Cache: &eusocia.CachePolicy{
			Key:   []eusocia.Expr{identExpr("source"), literalExpr(eusocia.Value{Kind: eusocia.ValueString, String: "v1"})},
			Paths: []string{"/work/out", "/work/cache"},
		},
		Budget:      ptr(eusocia.Money{Micros: 2_500_000, Currency: "USD"}),
		Concurrency: ptr(4),
		Condition:   ptr(identExpr("environment")),
	}
}

func stageRegion(id string) eusocia.Region {
	return eusocia.Region{
		ID:       id,
		Kind:     eusocia.RegionStage,
		Label:    id,
		Controls: fullControls(),
		Nodes: []eusocia.Node{
			{
				ID:       id + "-build",
				Kind:     eusocia.KindRef{Dialect: "core", Name: "run", Version: "v1"},
				Label:    "build",
				RegionID: id,
				Config: []eusocia.Attribute{
					{Name: "argv", Value: literalExpr(eusocia.Value{Kind: eusocia.ValueList, List: []eusocia.Value{
						{Kind: eusocia.ValueString, String: "make"},
						{Kind: eusocia.ValueString, String: "all"},
					}})},
					{Name: "budget", Value: literalExpr(eusocia.Value{Kind: eusocia.ValueMoney, Money: eusocia.Money{Micros: 500_000, Currency: "USD"}})},
					{Name: "enabled", Value: literalExpr(eusocia.Value{Kind: eusocia.ValueBool, Bool: false})},
				},
				Inputs: []eusocia.Binding{
					{Port: "environment", Value: identExpr("environment")},
				},
				Outputs: []eusocia.Output{
					{Name: "artifact", Type: eusocia.Type{Kind: eusocia.TypeArtifact, Elem: ptr(eusocia.Type{Kind: eusocia.TypePath})}},
					{Name: "log", Type: eusocia.Type{Kind: eusocia.TypeString}},
				},
				Claims: []eusocia.Claim{
					{Path: "/work/src", Symbol: "src", Mode: "read"},
					{Path: "/work/out", Symbol: "out", Mode: "write"},
				},
				Effects:  []eusocia.Effect{"execute", "write"},
				Controls: fullControls(),
				Origin:   eusocia.Origin{File: "pipeline.eus", StartLine: 4, StartCol: 2, EndLine: 6, EndCol: 3},
			},
			{
				ID:       id + "-test",
				Kind:     eusocia.KindRef{Dialect: "core", Name: "run", Version: "v1"},
				Label:    "test",
				RegionID: id,
				Inputs: []eusocia.Binding{
					{Port: "stdin", Value: eusocia.Expr{Kind: eusocia.ExprPort, Port: id + "-build.log"}},
				},
				Config: []eusocia.Attribute{
					{Name: "command", Value: literalExpr(eusocia.Value{Kind: eusocia.ValueString, String: "go test ./..."})},
				},
				Effects:  []eusocia.Effect{"execute"},
				Controls: fullControls(),
				Origin:   eusocia.Origin{File: "pipeline.eus", StartLine: 8, StartCol: 2, EndLine: 8, EndCol: 20},
			},
		},
		Edges: []eusocia.Edge{
			{
				From:   eusocia.Endpoint{Node: id + "-build", Port: "log"},
				To:     eusocia.Endpoint{Node: id + "-test", Port: "stdin"},
				Kind:   eusocia.EdgePipe,
				Origin: eusocia.Origin{File: "pipeline.eus", StartLine: 6, StartCol: 10, EndLine: 6, EndCol: 12},
			},
			{
				From:  eusocia.Endpoint{Node: id + "-build", Port: "artifact"},
				To:    eusocia.Endpoint{Node: id + "-test", Port: "artifact"},
				Kind:  eusocia.EdgeRequiresSuccess,
				Guard: ptr(identExpr("environment")),
			},
		},
		Exports: []eusocia.Output{
			{Name: "result", Type: eusocia.Type{Kind: eusocia.TypeString}},
			{Name: "artifact", Type: eusocia.Type{Kind: eusocia.TypeArtifact}},
		},
	}
}

// representativeIR exercises a graph root containing stage, scatter,
// and loop regions, with lifecycle, telemetry, and full controls.
func representativeIR() *eusocia.IR {
	return &eusocia.IR{
		Version: eusocia.IRVersion,
		Dialects: []eusocia.DialectRef{
			{Name: "core", Version: "v1"},
			{Name: "py", Version: "v1"},
		},
		Inputs: []eusocia.Parameter{
			{
				Name:   "environment",
				Type:   eusocia.Type{Kind: eusocia.TypeString},
				Origin: eusocia.Origin{File: "pipeline.eus", StartLine: 1, StartCol: 1, EndLine: 1, EndCol: 14},
			},
			{
				Name:    "retries",
				Type:    eusocia.Type{Kind: eusocia.TypeInt},
				Default: ptr(eusocia.Value{Kind: eusocia.ValueInt, Int: 2}),
				Origin:  eusocia.Origin{File: "pipeline.eus", StartLine: 2, StartCol: 1, EndLine: 2, EndCol: 8},
			},
		},
		Root: eusocia.Region{
			ID:       "root",
			Kind:     eusocia.RegionGraph,
			Label:    "release",
			Controls: fullControls(),
			Children: []eusocia.Region{
				stageRegion("stage"),
				{
					ID:       "scatter",
					Kind:     eusocia.RegionScatter,
					Label:    "fan-out",
					Controls: fullControls(),
					Collection: ptr(eusocia.Expr{Kind: eusocia.ExprList, List: []eusocia.Expr{
						literalExpr(eusocia.Value{Kind: eusocia.ValueString, String: "a"}),
						literalExpr(eusocia.Value{Kind: eusocia.ValueString, String: "b"}),
					}}),
					MaxBound: 8,
					Children: []eusocia.Region{stageRegion("scatter-item")},
				},
				{
					ID:         "loop",
					Kind:       eusocia.RegionLoop,
					Label:      "accumulate",
					Controls:   fullControls(),
					Collection: ptr(identExpr("items")),
					MaxBound:   16,
					Seed:       ptr(literalExpr(eusocia.Value{Kind: eusocia.ValueInt, Int: 0})),
					Yield: ptr(eusocia.Expr{
						Kind:  eusocia.ExprBinary,
						Op:    "+",
						Left:  ptr(identExpr("acc")),
						Right: ptr(literalExpr(eusocia.Value{Kind: eusocia.ValueInt, Int: 1})),
					}),
					ExitCond: ptr(eusocia.Expr{
						Kind:  eusocia.ExprBinary,
						Op:    "<",
						Left:  ptr(identExpr("index")),
						Right: ptr(literalExpr(eusocia.Value{Kind: eusocia.ValueInt, Int: 16})),
					}),
					Children: []eusocia.Region{stageRegion("loop-item")},
				},
			},
			Exports: []eusocia.Output{
				{Name: "result", Type: eusocia.Type{Kind: eusocia.TypeString}},
			},
		},
		Lifecycle: &eusocia.LifecycleConfig{
			Version:     "1",
			Status:      eusocia.LifecycleActive,
			SunsetAfter: ptr(365 * 24 * time.Hour),
			Retention: &eusocia.RetentionPolicy{
				KeepDetailedRuns: 100,
				KeepDetailedFor:  30 * 24 * time.Hour,
				RollupBy:         "day",
				ArchiveSource:    eusocia.ArchiveHash,
			},
		},
		Telemetry: &eusocia.TelemetryConfig{
			CaptureEnvironment: true,
			CaptureStepTimings: true,
			CaptureCosts:       true,
			SlowStepWarn:       ptr(5 * time.Second),
			Tags:               map[string]string{"tier": "gold", "owner": "platform", "team": "core"},
		},
		Metadata: eusocia.Metadata{
			Name:         "release",
			SourceDigest: "sha256:abc123",
			Labels:       map[string]string{"tier": "gold", "team": "core"},
		},
	}
}

func TestIRTargetIdentityAndCapabilities(t *testing.T) {
	target := irjson.NewTarget()
	if got := target.ID(); got != irjson.TargetID {
		t.Fatalf("ID() = %q, want %q", got, irjson.TargetID)
	}
	if irjson.TargetID != "eusocia-ir-json" {
		t.Fatalf("TargetID = %q, want %q", irjson.TargetID, "eusocia-ir-json")
	}

	want := eusocia.Capabilities{
		StaticMatrix:      true,
		BoundedScatter:    true,
		TypedArtifacts:    true,
		SecretHandles:     true,
		Retry:             true,
		Backoff:           true,
		Race:              true,
		BoundedLoop:       true,
		Approval:          true,
		EntityClaims:      true,
		IsolatedWorkspace: true,
		CostAccounting:    true,
		StructuredArgv:    true,
		RunTelemetry:      true,
		RetryFallback:     true,
		InterruptPolicy:   true,
	}
	if got := target.Capabilities(); got != want {
		t.Fatalf("Capabilities() = %+v, want %+v", got, want)
	}
}

func TestValidateLowerEmitDecodeRoundTrip(t *testing.T) {
	ir := representativeIR()
	wantHash, err := ir.SemanticHash()
	if err != nil {
		t.Fatalf("SemanticHash: %v", err)
	}
	if wantHash == "" {
		t.Fatal("SemanticHash returned empty hash")
	}

	target := irjson.NewTarget()
	if diags := target.Validate(ir, eusocia.CheckOptions{}); eusocia.HasErrors(diags) {
		t.Fatalf("Validate(%+v) reported errors: %v", ir.Metadata.Name, diags)
	}

	plan, diags := target.Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(diags) {
		t.Fatalf("Lower reported errors: %v", diags)
	}
	if plan == nil {
		t.Fatal("Lower returned nil plan")
	}
	if got := plan.TargetID(); got != irjson.TargetID {
		t.Fatalf("plan.TargetID() = %q, want %q", got, irjson.TargetID)
	}
	if got := plan.SemanticHash(); got != wantHash {
		t.Fatalf("plan.SemanticHash() = %q, want %q", got, wantHash)
	}
	carrier, ok := plan.(interface{ IR() *eusocia.IR })
	if !ok {
		t.Fatalf("plan %T does not expose IR()", plan)
	}
	if carrier.IR() == nil {
		t.Fatal("plan.IR() = nil")
	}
	if got, err := carrier.IR().SemanticHash(); err != nil || got != wantHash {
		t.Fatalf("plan.IR().SemanticHash() = %q, %v; want %q", got, err, wantHash)
	}

	emitter := irjson.NewEmitter()
	var buf bytes.Buffer
	if err := emitter.Emit(plan, &buf); err != nil {
		t.Fatalf("Emit: %v", err)
	}
	emitted := append([]byte(nil), buf.Bytes()...)
	if len(emitted) == 0 {
		t.Fatal("Emit produced no output")
	}
	if !bytes.HasSuffix(emitted, []byte("\n")) {
		t.Fatal("Emit output does not end with a newline")
	}
	if !bytes.Contains(emitted, []byte("\n  \"version\": ")) {
		t.Fatalf("Emit output is not indented JSON:\n%s", emitted)
	}
	if !bytes.Contains(emitted, []byte(eusocia.IRVersion)) {
		t.Fatalf("Emit output does not contain IR version %q:\n%s", eusocia.IRVersion, emitted)
	}

	decoded, err := irjson.Decode(bytes.NewReader(emitted))
	if err != nil {
		t.Fatalf("Decode(Emit output): %v", err)
	}
	gotHash, err := decoded.SemanticHash()
	if err != nil {
		t.Fatalf("decoded SemanticHash: %v", err)
	}
	if gotHash != wantHash {
		t.Fatalf("round-trip SemanticHash = %q, want %q", gotHash, wantHash)
	}
	if decoded.Version != eusocia.IRVersion {
		t.Fatalf("decoded Version = %q, want %q", decoded.Version, eusocia.IRVersion)
	}
	if decoded.Root.Kind != eusocia.RegionGraph {
		t.Fatalf("decoded root kind = %q, want %q", decoded.Root.Kind, eusocia.RegionGraph)
	}
	kinds := map[eusocia.RegionKind]bool{}
	for _, child := range decoded.Root.Children {
		kinds[child.Kind] = true
	}
	for _, want := range []eusocia.RegionKind{eusocia.RegionStage, eusocia.RegionScatter, eusocia.RegionLoop} {
		if !kinds[want] {
			t.Fatalf("decoded root children kinds = %v, missing %q", kinds, want)
		}
	}
	if decoded.Lifecycle == nil || decoded.Lifecycle.Status != eusocia.LifecycleActive {
		t.Fatalf("decoded Lifecycle = %+v, want active", decoded.Lifecycle)
	}
	if decoded.Telemetry == nil || !decoded.Telemetry.CaptureCosts || decoded.Telemetry.Tags["team"] != "core" {
		t.Fatalf("decoded Telemetry = %+v", decoded.Telemetry)
	}
	if decoded.Root.Controls.Timeout == nil || *decoded.Root.Controls.Timeout != 30*time.Second {
		t.Fatalf("decoded root timeout = %v, want 30s", decoded.Root.Controls.Timeout)
	}

	// Encode of the source IR matches Emit of its plan, and re-encoding
	// the decoded IR is a fixed point.
	var encoded bytes.Buffer
	if err := irjson.Encode(ir, &encoded); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if !bytes.Equal(encoded.Bytes(), emitted) {
		t.Fatalf("Encode output differs from Emit output\nencode:\n%s\nemit:\n%s", encoded.Bytes(), emitted)
	}
	var reencoded bytes.Buffer
	if err := irjson.Encode(decoded, &reencoded); err != nil {
		t.Fatalf("re-Encode decoded: %v", err)
	}
	if !bytes.Equal(reencoded.Bytes(), emitted) {
		t.Fatalf("re-encoded output differs from first emission\nfirst:\n%s\nsecond:\n%s", emitted, reencoded.Bytes())
	}

	// Emission must not mutate the source IR.
	if got, err := ir.SemanticHash(); err != nil || got != wantHash {
		t.Fatalf("source SemanticHash after emission = %q, %v; want %q", got, err, wantHash)
	}
}

func TestEmitDeterministicAcrossRepeatedCalls(t *testing.T) {
	ir := representativeIR()
	target := irjson.NewTarget()
	plan, diags := target.Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(diags) {
		t.Fatalf("Lower reported errors: %v", diags)
	}
	emitter := irjson.NewEmitter()

	var first []byte
	for i := 0; i < 5; i++ {
		var buf bytes.Buffer
		if err := emitter.Emit(plan, &buf); err != nil {
			t.Fatalf("Emit call %d: %v", i, err)
		}
		if i == 0 {
			first = append([]byte(nil), buf.Bytes()...)
			continue
		}
		if !bytes.Equal(buf.Bytes(), first) {
			t.Fatalf("Emit call %d differs from first call\nfirst:\n%s\ngot:\n%s", i, first, buf.Bytes())
		}
	}

	for i := 0; i < 3; i++ {
		var buf bytes.Buffer
		if err := irjson.Encode(ir, &buf); err != nil {
			t.Fatalf("Encode call %d: %v", i, err)
		}
		if !bytes.Equal(buf.Bytes(), first) {
			t.Fatalf("Encode call %d differs from Emit output", i)
		}
	}

	// A separately built but identical IR must emit identical bytes.
	other := representativeIR()
	var buf bytes.Buffer
	if err := irjson.Encode(other, &buf); err != nil {
		t.Fatalf("Encode identical IR: %v", err)
	}
	if !bytes.Equal(buf.Bytes(), first) {
		t.Fatalf("identical IRs emitted different bytes\nfirst:\n%s\ngot:\n%s", first, buf.Bytes())
	}
}

// foreignPlan implements eusocia.Plan without carrying an IR.
type foreignPlan struct{ id, hash string }

func (p foreignPlan) TargetID() string     { return p.id }
func (p foreignPlan) SemanticHash() string { return p.hash }

func TestNilIRAndInvalidVersionHandling(t *testing.T) {
	target := irjson.NewTarget()
	emitter := irjson.NewEmitter()
	ir := representativeIR()

	badVersion := representativeIR()
	badVersion.Version = "eusocia.ir/v999"

	tests := []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "validate nil IR",
			run: func(t *testing.T) {
				diags := target.Validate(nil, eusocia.CheckOptions{})
				if !eusocia.HasErrors(diags) {
					t.Fatalf("Validate(nil) = %v, want an error diagnostic", diags)
				}
			},
		},
		{
			name: "validate unsupported version",
			run: func(t *testing.T) {
				diags := target.Validate(badVersion, eusocia.CheckOptions{})
				if !eusocia.HasErrors(diags) {
					t.Fatalf("Validate(version=%q) = %v, want an error diagnostic", badVersion.Version, diags)
				}
			},
		},
		{
			name: "lower nil IR",
			run: func(t *testing.T) {
				plan, diags := target.Lower(nil, eusocia.LowerOptions{})
				if plan != nil {
					t.Fatalf("Lower(nil) plan = %v, want nil", plan)
				}
				if !eusocia.HasErrors(diags) {
					t.Fatalf("Lower(nil) diagnostics = %v, want errors", diags)
				}
			},
		},
		{
			name: "lower unsupported version",
			run: func(t *testing.T) {
				plan, diags := target.Lower(badVersion, eusocia.LowerOptions{})
				if plan != nil {
					t.Fatalf("Lower(bad version) plan = %v, want nil", plan)
				}
				if !eusocia.HasErrors(diags) {
					t.Fatalf("Lower(bad version) diagnostics = %v, want errors", diags)
				}
			},
		},
		{
			name: "encode nil IR",
			run: func(t *testing.T) {
				var buf bytes.Buffer
				if err := irjson.Encode(nil, &buf); err == nil {
					t.Fatal("Encode(nil) succeeded, want error")
				}
			},
		},
		{
			name: "encode nil writer",
			run: func(t *testing.T) {
				if err := irjson.Encode(ir, nil); err == nil {
					t.Fatal("Encode(ir, nil) succeeded, want error")
				}
			},
		},
		{
			name: "encode unsupported version",
			run: func(t *testing.T) {
				var buf bytes.Buffer
				err := irjson.Encode(badVersion, &buf)
				if err == nil {
					t.Fatal("Encode(bad version) succeeded, want error")
				}
				if !strings.Contains(err.Error(), badVersion.Version) {
					t.Fatalf("Encode error = %q, want it to name version %q", err, badVersion.Version)
				}
			},
		},
		{
			name: "decode nil reader",
			run: func(t *testing.T) {
				if _, err := irjson.Decode(nil); err == nil {
					t.Fatal("Decode(nil) succeeded, want error")
				}
			},
		},
		{
			name: "decode empty input",
			run: func(t *testing.T) {
				if _, err := irjson.Decode(strings.NewReader("")); err == nil {
					t.Fatal("Decode(empty) succeeded, want error")
				}
			},
		},
		{
			name: "decode malformed JSON",
			run: func(t *testing.T) {
				if _, err := irjson.Decode(strings.NewReader("{not json")); err == nil {
					t.Fatal("Decode(malformed) succeeded, want error")
				}
			},
		},
		{
			name: "decode unknown version",
			run: func(t *testing.T) {
				doc := `{"version":"eusocia.ir/v999","root":{"id":"root","kind":"graph","controls":{}},"metadata":{"name":"x"}}`
				_, err := irjson.Decode(strings.NewReader(doc))
				if err == nil {
					t.Fatal("Decode(unknown version) succeeded, want error")
				}
				if !strings.Contains(err.Error(), "eusocia.ir/v999") {
					t.Fatalf("Decode error = %q, want it to name the unknown version", err)
				}
			},
		},
		{
			name: "decode missing version",
			run: func(t *testing.T) {
				doc := `{"root":{"id":"root","kind":"graph","controls":{}},"metadata":{"name":"x"}}`
				if _, err := irjson.Decode(strings.NewReader(doc)); err == nil {
					t.Fatal("Decode(missing version) succeeded, want error")
				}
			},
		},
		{
			name: "decode trailing data",
			run: func(t *testing.T) {
				var buf bytes.Buffer
				if err := irjson.Encode(ir, &buf); err != nil {
					t.Fatalf("Encode: %v", err)
				}
				buf.WriteString("{}\n")
				if _, err := irjson.Decode(bytes.NewReader(buf.Bytes())); err == nil {
					t.Fatal("Decode(trailing data) succeeded, want error")
				}
			},
		},
		{
			name: "emit nil plan",
			run: func(t *testing.T) {
				var buf bytes.Buffer
				if err := emitter.Emit(nil, &buf); err == nil {
					t.Fatal("Emit(nil plan) succeeded, want error")
				}
			},
		},
		{
			name: "emit nil writer",
			run: func(t *testing.T) {
				plan, diags := target.Lower(ir, eusocia.LowerOptions{})
				if eusocia.HasErrors(diags) {
					t.Fatalf("Lower: %v", diags)
				}
				if err := emitter.Emit(plan, nil); err == nil {
					t.Fatal("Emit(plan, nil) succeeded, want error")
				}
			},
		},
		{
			name: "emit typed nil plan",
			run: func(t *testing.T) {
				var buf bytes.Buffer
				var plan *irjson.Plan
				if err := emitter.Emit(plan, &buf); err == nil {
					t.Fatal("Emit(typed nil plan) succeeded, want error")
				}
				if plan.SemanticHash() != "" || plan.IR() != nil {
					t.Fatalf("typed nil plan: hash=%q ir=%v, want empty/nil", plan.SemanticHash(), plan.IR())
				}
				if plan.TargetID() != irjson.TargetID {
					t.Fatalf("typed nil plan TargetID = %q, want %q", plan.TargetID(), irjson.TargetID)
				}
			},
		},
		{
			name: "emit foreign plan",
			run: func(t *testing.T) {
				var buf bytes.Buffer
				plan := foreignPlan{id: irjson.TargetID, hash: "abc"}
				if err := emitter.Emit(plan, &buf); err == nil {
					t.Fatal("Emit(foreign plan) succeeded, want error")
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, tc.run)
	}
}

func TestNilTargetAndEmitterReceivers(t *testing.T) {
	var target *irjson.IRTarget
	if got := target.ID(); got != irjson.TargetID {
		t.Fatalf("nil target ID() = %q, want %q", got, irjson.TargetID)
	}
	if diags := target.Validate(nil, eusocia.CheckOptions{}); !eusocia.HasErrors(diags) {
		t.Fatalf("nil target Validate(nil) = %v, want errors", diags)
	}

	ir := representativeIR()
	plan, diags := irjson.NewTarget().Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(diags) {
		t.Fatalf("Lower: %v", diags)
	}
	var emitter *irjson.Emitter
	var buf bytes.Buffer
	if err := emitter.Emit(plan, &buf); err != nil {
		t.Fatalf("nil emitter Emit: %v", err)
	}
	decoded, err := irjson.Decode(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	wantHash, err := ir.SemanticHash()
	if err != nil {
		t.Fatalf("SemanticHash: %v", err)
	}
	if gotHash, err := decoded.SemanticHash(); err != nil || gotHash != wantHash {
		t.Fatalf("round-trip hash = %q, %v; want %q", gotHash, err, wantHash)
	}
}

func TestRoundTripPreservesControlsAndValues(t *testing.T) {
	ir := representativeIR()
	var buf bytes.Buffer
	if err := irjson.Encode(ir, &buf); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	decoded, err := irjson.Decode(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}

	// The scatter and loop specifics survive the round-trip.
	var scatter, loop *eusocia.Region
	for i := range decoded.Root.Children {
		switch decoded.Root.Children[i].Kind {
		case eusocia.RegionScatter:
			scatter = &decoded.Root.Children[i]
		case eusocia.RegionLoop:
			loop = &decoded.Root.Children[i]
		}
	}
	if scatter == nil || scatter.MaxBound != 8 || scatter.Collection == nil {
		t.Fatalf("decoded scatter = %+v, want MaxBound 8 with a collection", scatter)
	}
	if loop == nil || loop.MaxBound != 16 || loop.Seed == nil || loop.Yield == nil || loop.ExitCond == nil {
		t.Fatalf("decoded loop = %+v, want MaxBound 16 with seed/yield/exit_cond", loop)
	}

	// A node's non-semantic origin is preserved in the emitted JSON,
	// even though it does not affect SemanticHash.
	stage := decoded.Root.Children[0]
	if len(stage.Nodes) == 0 || stage.Nodes[0].Origin.File != "pipeline.eus" {
		t.Fatalf("decoded stage first node origin = %+v", stage.Nodes)
	}
	if !reflect.DeepEqual(decoded.Metadata.Labels, ir.Metadata.Labels) {
		t.Fatalf("decoded metadata labels = %v, want %v", decoded.Metadata.Labels, ir.Metadata.Labels)
	}
	if decoded.Inputs[1].Default == nil || decoded.Inputs[1].Default.Int != 2 {
		t.Fatalf("decoded retries default = %+v, want int 2", decoded.Inputs[1].Default)
	}
}

func TestLower_IsolatesSubsequentIRMutations(t *testing.T) {
	ir := &eusocia.IR{
		Version:  eusocia.IRVersion,
		Dialects: []eusocia.DialectRef{{Name: "core", Version: "v1"}},
		Metadata: eusocia.Metadata{Name: "orig"},
		Root:     stageRegion("s1"),
	}
	tgt := irjson.NewTarget()
	em := irjson.NewEmitter()
	plan, diags := tgt.Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(diags) {
		t.Fatalf("Lower diags: %+v", diags)
	}
	beforeHash := plan.SemanticHash()
	ir.Metadata.Name = "mutated-after-lower"
	var buf bytes.Buffer
	if err := em.Emit(plan, &buf); err != nil {
		t.Fatalf("Emit: %v", err)
	}
	decoded, err := irjson.Decode(&buf)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if decoded.Metadata.Name != "orig" {
		t.Fatalf("emitted IR mutated after Lower: name=%q, want orig", decoded.Metadata.Name)
	}
	if gotHash, err := decoded.SemanticHash(); err != nil || gotHash != beforeHash {
		t.Fatalf("decoded SemanticHash = (%q, %v), want %q", gotHash, err, beforeHash)
	}
}
