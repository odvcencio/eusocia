package core_test

import (
	"encoding/json"
	"reflect"
	"sync"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	core "github.com/odvcencio/eusocia/dialect/core"
)

var expectedKinds = []string{
	"pipeline", "stage", "group", "parallel", "matrix", "scatter",
	"race", "join", "route", "loop", "swarm", "worker", "agent",
	"shell", "exec", "container", "cell",
	"verify", "gate", "approve", "pause", "subscribe",
	"telemetry", "lifecycle", "retention",
}

func mustKind(t *testing.T, schema eusocia.Schema, name string) eusocia.KindSpec {
	t.Helper()
	spec, ok := schema.Kinds[name]
	if !ok {
		t.Fatalf("schema missing kind %q", name)
	}
	return spec
}

func mustAttr(t *testing.T, schema eusocia.Schema, kind, attr string) eusocia.AttrSpec {
	t.Helper()
	spec := mustKind(t, schema, kind)
	got, ok := spec.Attributes[attr]
	if !ok {
		t.Fatalf("kind %q missing attribute %q", kind, attr)
	}
	return got
}

func assertAttr(t *testing.T, schema eusocia.Schema, kind, attr string, wantKind eusocia.TypeKind, wantRequired bool) eusocia.AttrSpec {
	t.Helper()
	got := mustAttr(t, schema, kind, attr)
	if got.Type.Kind != wantKind {
		t.Errorf("kind %q attr %q type kind = %q, want %q", kind, attr, got.Type.Kind, wantKind)
	}
	if got.Required != wantRequired {
		t.Errorf("kind %q attr %q required = %v, want %v", kind, attr, got.Required, wantRequired)
	}
	if got.Description == "" {
		t.Errorf("kind %q attr %q has empty description", kind, attr)
	}
	return got
}

func assertElem(t *testing.T, schema eusocia.Schema, kind, attr string, container, elem eusocia.TypeKind) {
	t.Helper()
	got := mustAttr(t, schema, kind, attr)
	if got.Type.Kind != container {
		t.Fatalf("kind %q attr %q type kind = %q, want %q", kind, attr, got.Type.Kind, container)
	}
	if got.Type.Elem == nil {
		t.Fatalf("kind %q attr %q (%q) has nil Elem, want element %q", kind, attr, container, elem)
	}
	if got.Type.Elem.Kind != elem {
		t.Errorf("kind %q attr %q element kind = %q, want %q", kind, attr, got.Type.Elem.Kind, elem)
	}
}

func mustPort(t *testing.T, ports []eusocia.PortSpec, kind, name string) eusocia.PortSpec {
	t.Helper()
	for _, p := range ports {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("kind %q missing port %q in %+v", kind, name, ports)
	return eusocia.PortSpec{}
}

func TestDialectRefAndID(t *testing.T) {
	want := eusocia.DialectRef{Name: "core", Version: "1"}
	if got := core.DialectRef(); got != want {
		t.Fatalf("DialectRef() = %+v, want %+v", got, want)
	}
	d := core.Dialect()
	if d == nil {
		t.Fatal("Dialect() returned nil")
	}
	if got := d.ID(); got != want {
		t.Fatalf("Dialect().ID() = %+v, want %+v", got, want)
	}
}

func TestSchemaCompletenessAndNoNilMaps(t *testing.T) {
	schema := core.Schema()
	if schema.Kinds == nil {
		t.Fatal("Schema().Kinds is nil")
	}
	if schema.Types == nil {
		t.Fatal("Schema().Types is nil")
	}
	if len(schema.Kinds) != len(expectedKinds) {
		t.Fatalf("Schema() has %d kinds, want %d (%v)", len(schema.Kinds), len(expectedKinds), expectedKinds)
	}
	for _, name := range expectedKinds {
		spec := mustKind(t, schema, name)
		if spec.Attributes == nil {
			t.Errorf("kind %q Attributes is nil", name)
		}
		if spec.Children == nil {
			t.Errorf("kind %q Children is nil", name)
		}
		if spec.Description == "" {
			t.Errorf("kind %q has empty description", name)
		}
	}
	for name, ts := range schema.Types {
		if ts.Fields == nil {
			t.Errorf("type %q Fields is nil", name)
		}
	}
	// Dialect().Schema() must agree with the package-level Schema().
	dSchema := core.Dialect().Schema()
	if len(dSchema.Kinds) != len(schema.Kinds) {
		t.Fatalf("Dialect().Schema() has %d kinds, want %d", len(dSchema.Kinds), len(schema.Kinds))
	}
}

func TestCompositionKinds(t *testing.T) {
	schema := core.Schema()

	for _, name := range []string{"pipeline", "stage", "swarm"} {
		if spec := mustKind(t, schema, name); !spec.RequiresLabel {
			t.Errorf("kind %q RequiresLabel = false, want true", name)
		}
	}
	// pipeline and similar bodies accept stage children.
	pipeline := mustKind(t, schema, "pipeline")
	child, ok := pipeline.Children["stage"]
	if !ok {
		t.Fatalf("pipeline missing stage child, got %v", pipeline.Children)
	}
	if child.Kind != (eusocia.KindRef{Dialect: "core", Name: "stage", Version: "1"}) {
		t.Errorf("pipeline stage child kind = %+v, want core/stage/1", child.Kind)
	}
	// Generic swarm/worker/agent kinds carry model-style defaults.
	assertAttr(t, schema, "swarm", "model", eusocia.TypeString, false)
	assertAttr(t, schema, "worker", "model", eusocia.TypeString, false)
	assertAttr(t, schema, "worker", "command", eusocia.TypeCommand, false)
	assertAttr(t, schema, "agent", "model", eusocia.TypeString, false)
	assertAttr(t, schema, "agent", "prompt", eusocia.TypeString, false)
	assertElem(t, schema, "agent", "tools", eusocia.TypeList, eusocia.TypeString)
}

func TestScatter(t *testing.T) {
	schema := core.Schema()
	spec := mustKind(t, schema, "scatter")

	assertAttr(t, schema, "scatter", "max", eusocia.TypeInt, true)
	from := assertAttr(t, schema, "scatter", "from", eusocia.TypeList, false)
	if from.Type.Kind != eusocia.TypeList {
		t.Fatalf("scatter.from type = %+v, want Kind list", from.Type)
	}
	assertAttr(t, schema, "scatter", "timeout", eusocia.TypeDuration, false)
	assertAttr(t, schema, "scatter", "budget", eusocia.TypeMoney, false)
	assertAttr(t, schema, "scatter", "condition", eusocia.TypeBool, false)

	if !spec.Controls.Timeout || !spec.Controls.Budget || !spec.Controls.Condition {
		t.Errorf("scatter controls = %+v, want timeout, budget and condition enabled", spec.Controls)
	}
	child, ok := spec.Children["stage"]
	if !ok || child.Min != 1 {
		t.Errorf("scatter stage child = %+v (present=%v), want min 1", child, ok)
	}
}

func TestRouteMatrixRaceJoinLoop(t *testing.T) {
	schema := core.Schema()

	// route: on (bool predicate), yes/no branches.
	assertAttr(t, schema, "route", "on", eusocia.TypeBool, true)
	assertAttr(t, schema, "route", "yes", eusocia.TypeString, false)
	assertAttr(t, schema, "route", "no", eusocia.TypeString, false)
	if !mustKind(t, schema, "route").Controls.Condition {
		t.Error("route controls.Condition = false, want true")
	}

	// matrix: collection axes and yield.
	assertElem(t, schema, "matrix", "axes", eusocia.TypeMap, eusocia.TypeList)
	assertElem(t, schema, "matrix", "collection", eusocia.TypeList, eusocia.TypeString)
	assertAttr(t, schema, "matrix", "yield", eusocia.TypeString, false)

	// race: timeout and budget controls, at least one worker.
	race := mustKind(t, schema, "race")
	assertAttr(t, schema, "race", "timeout", eusocia.TypeDuration, false)
	assertAttr(t, schema, "race", "budget", eusocia.TypeMoney, false)
	if !race.Controls.Timeout || !race.Controls.Budget {
		t.Errorf("race controls = %+v, want timeout and budget enabled", race.Controls)
	}
	if child, ok := race.Children["worker"]; !ok || child.Min != 1 {
		t.Errorf("race worker child = %+v (present=%v), want min 1", child, ok)
	}

	// join: ports and outputs.
	join := mustKind(t, schema, "join")
	assertElem(t, schema, "join", "ports", eusocia.TypeList, eusocia.TypeString)
	assertElem(t, schema, "join", "outputs", eusocia.TypeMap, eusocia.TypeString)
	if len(join.Inputs) == 0 {
		t.Error("join has no input ports")
	}
	if p := mustPort(t, join.Outputs, "join", "result"); p.Type.Kind != eusocia.TypeString {
		t.Errorf("join result port type = %q, want string", p.Type.Kind)
	}
	mustPort(t, join.Outputs, "join", "outputs")

	// loop: bounded iteration with an exit condition.
	assertAttr(t, schema, "loop", "max", eusocia.TypeInt, true)
	assertAttr(t, schema, "loop", "seed", eusocia.TypeString, false)
	assertAttr(t, schema, "loop", "until", eusocia.TypeBool, false)
	loop := mustKind(t, schema, "loop")
	if !loop.Controls.Timeout || !loop.Controls.Budget || !loop.Controls.Condition {
		t.Errorf("loop controls = %+v, want timeout, budget and condition enabled", loop.Controls)
	}
}

func TestExecutionPrimitives(t *testing.T) {
	schema := core.Schema()

	t.Run("shell", func(t *testing.T) {
		// command is required unless argv is set: both optional, either suffices.
		assertAttr(t, schema, "shell", "command", eusocia.TypeCommand, false)
		assertElem(t, schema, "shell", "argv", eusocia.TypeList, eusocia.TypeString)
		assertAttr(t, schema, "shell", "working_dir", eusocia.TypePath, false)
		assertElem(t, schema, "shell", "env", eusocia.TypeMap, eusocia.TypeString)
		assertElem(t, schema, "shell", "inputs", eusocia.TypeMap, eusocia.TypeArtifact)
		assertElem(t, schema, "shell", "outputs", eusocia.TypeMap, eusocia.TypeArtifact)
		assertAttr(t, schema, "shell", "when", eusocia.TypeBool, false)
		assertAttr(t, schema, "shell", "timeout", eusocia.TypeDuration, false)
		assertAttr(t, schema, "shell", "retry", eusocia.TypeInt, false)
		assertAttr(t, schema, "shell", "cache", eusocia.TypeBool, false)
		c := mustKind(t, schema, "shell").Controls
		if !c.Timeout || !c.Retry || !c.Cache || !c.Condition {
			t.Errorf("shell controls = %+v, want timeout/retry/cache/condition", c)
		}
	})

	t.Run("exec", func(t *testing.T) {
		assertElem(t, schema, "exec", "argv", eusocia.TypeList, eusocia.TypeString)
		if got := mustAttr(t, schema, "exec", "argv"); !got.Required {
			t.Error("exec.argv Required = false, want true")
		}
		assertAttr(t, schema, "exec", "command", eusocia.TypeCommand, false)
		assertAttr(t, schema, "exec", "working_dir", eusocia.TypePath, false)
		assertElem(t, schema, "exec", "env", eusocia.TypeMap, eusocia.TypeString)
		assertElem(t, schema, "exec", "inputs", eusocia.TypeMap, eusocia.TypeArtifact)
		assertElem(t, schema, "exec", "outputs", eusocia.TypeMap, eusocia.TypeArtifact)
		assertAttr(t, schema, "exec", "when", eusocia.TypeBool, false)
		assertAttr(t, schema, "exec", "timeout", eusocia.TypeDuration, false)
		assertAttr(t, schema, "exec", "retry", eusocia.TypeInt, false)
		assertAttr(t, schema, "exec", "cache", eusocia.TypeBool, false)
	})

	t.Run("container", func(t *testing.T) {
		assertAttr(t, schema, "container", "image", eusocia.TypeString, true)
		assertAttr(t, schema, "container", "command", eusocia.TypeCommand, false)
		assertElem(t, schema, "container", "argv", eusocia.TypeList, eusocia.TypeString)
		assertAttr(t, schema, "container", "working_dir", eusocia.TypePath, false)
		assertElem(t, schema, "container", "env", eusocia.TypeMap, eusocia.TypeString)
		assertAttr(t, schema, "container", "cache", eusocia.TypeBool, false)
		assertAttr(t, schema, "container", "memory", eusocia.TypeBytes, false)
		assertElem(t, schema, "container", "inputs", eusocia.TypeMap, eusocia.TypeArtifact)
		assertElem(t, schema, "container", "outputs", eusocia.TypeMap, eusocia.TypeArtifact)
		assertAttr(t, schema, "container", "when", eusocia.TypeBool, false)
		assertAttr(t, schema, "container", "timeout", eusocia.TypeDuration, false)
		assertAttr(t, schema, "container", "retry", eusocia.TypeInt, false)
	})
}

func TestVerifyGateApprovePause(t *testing.T) {
	schema := core.Schema()

	// verify
	assertAttr(t, schema, "verify", "command", eusocia.TypeCommand, false)
	assertElem(t, schema, "verify", "argv", eusocia.TypeList, eusocia.TypeString)
	assertAttr(t, schema, "verify", "input", eusocia.TypeArtifact, false)
	assertElem(t, schema, "verify", "inputs", eusocia.TypeMap, eusocia.TypeArtifact)
	assertAttr(t, schema, "verify", "timeout", eusocia.TypeDuration, false)
	verify := mustKind(t, schema, "verify")
	if !verify.Controls.Timeout {
		t.Error("verify controls.Timeout = false, want true")
	}
	if p := mustPort(t, verify.Outputs, "verify", "ok"); p.Type.Kind != eusocia.TypeBool {
		t.Errorf("verify ok port type = %q, want bool", p.Type.Kind)
	}
	mustPort(t, verify.Outputs, "verify", "report")
	if p := mustPort(t, verify.Outputs, "verify", "evidence"); p.Type.Kind != eusocia.TypeEvidence {
		t.Errorf("verify evidence port type = %q, want evidence", p.Type.Kind)
	}

	// gate
	assertElem(t, schema, "gate", "require", eusocia.TypeList, eusocia.TypeString)
	assertAttr(t, schema, "gate", "command", eusocia.TypeCommand, false)
	assertAttr(t, schema, "gate", "evidence", eusocia.TypeEvidence, false)
	assertAttr(t, schema, "gate", "timeout", eusocia.TypeDuration, false)
	assertAttr(t, schema, "gate", "when", eusocia.TypeBool, false)

	// approvals, pauses and cross-run waits
	assertAttr(t, schema, "subscribe", "run", eusocia.TypeString, true)
	assertAttr(t, schema, "subscribe", "node", eusocia.TypeString, false)
	assertAttr(t, schema, "approve", "message", eusocia.TypeString, false)
	assertAttr(t, schema, "approve", "evidence", eusocia.TypeEvidence, false)
	assertAttr(t, schema, "approve", "policy", eusocia.TypeString, false)
	assertAttr(t, schema, "pause", "message", eusocia.TypeString, false)
	assertAttr(t, schema, "pause", "evidence", eusocia.TypeEvidence, false)
}

func TestLifecycleRetentionTelemetry(t *testing.T) {
	schema := core.Schema()

	// lifecycle: everything optional, retention child is 0..1.
	assertAttr(t, schema, "lifecycle", "version", eusocia.TypeString, false)
	status := assertAttr(t, schema, "lifecycle", "status", eusocia.TypeString, false)
	if status.Default == nil || !reflect.DeepEqual(*status.Default, eusocia.Value{Kind: eusocia.ValueString, String: "active"}) {
		t.Errorf("lifecycle.status default = %+v, want active string", status.Default)
	}
	assertAttr(t, schema, "lifecycle", "sunset_after", eusocia.TypeDuration, false)
	assertAttr(t, schema, "lifecycle", "sunset_at", eusocia.TypeString, false)
	assertAttr(t, schema, "lifecycle", "replaced_by", eusocia.TypeString, false)
	assertAttr(t, schema, "lifecycle", "reason", eusocia.TypeString, false)

	child, ok := mustKind(t, schema, "lifecycle").Children["retention"]
	if !ok {
		t.Fatal("lifecycle missing retention child")
	}
	if child.Min != 0 || child.Max != 1 {
		t.Errorf("lifecycle retention child min/max = %d/%d, want 0/1", child.Min, child.Max)
	}
	if child.Kind != (eusocia.KindRef{Dialect: "core", Name: "retention", Version: "1"}) {
		t.Errorf("lifecycle retention child kind = %+v, want core/retention/1", child.Kind)
	}

	// retention
	assertAttr(t, schema, "retention", "keep_detailed_runs", eusocia.TypeInt, false)
	assertAttr(t, schema, "retention", "keep_detailed_for", eusocia.TypeDuration, false)
	assertAttr(t, schema, "retention", "rollup_by", eusocia.TypeString, false)
	assertAttr(t, schema, "retention", "archive_source", eusocia.TypeString, false)

	// telemetry
	assertAttr(t, schema, "telemetry", "capture_environment", eusocia.TypeBool, false)
	assertAttr(t, schema, "telemetry", "capture_step_timings", eusocia.TypeBool, false)
	assertAttr(t, schema, "telemetry", "capture_costs", eusocia.TypeBool, false)
	assertAttr(t, schema, "telemetry", "slow_step_warn", eusocia.TypeDuration, false)
	assertElem(t, schema, "telemetry", "tags", eusocia.TypeMap, eusocia.TypeString)

	// Named types mirror the same fields.
	for _, name := range []string{"lifecycle", "retention", "telemetry"} {
		ts, ok := schema.Types[name]
		if !ok {
			t.Fatalf("schema.Types missing %q", name)
		}
		if len(ts.Fields) == 0 {
			t.Errorf("schema.Types[%q] has no fields", name)
		}
	}
	if got := schema.Types["telemetry"].Fields["tags"]; got.Kind != eusocia.TypeMap || got.Elem == nil || got.Elem.Kind != eusocia.TypeString {
		t.Errorf("telemetry type tags = %+v, want map<string>", got)
	}
}

func TestDeterministicSchema(t *testing.T) {
	first, err := json.Marshal(core.Schema())
	if err != nil {
		t.Fatalf("marshal Schema(): %v", err)
	}
	second, err := json.Marshal(core.Schema())
	if err != nil {
		t.Fatalf("marshal Schema() again: %v", err)
	}
	if string(first) != string(second) {
		t.Fatal("Schema() JSON is not deterministic across calls")
	}
	viaDialect, err := json.Marshal(core.Dialect().Schema())
	if err != nil {
		t.Fatalf("marshal Dialect().Schema(): %v", err)
	}
	if string(first) != string(viaDialect) {
		t.Fatal("Dialect().Schema() JSON differs from Schema() JSON")
	}
	if !reflect.DeepEqual(core.Schema(), core.Schema()) {
		t.Fatal("successive Schema() values are not deeply equal")
	}
}

func TestSchemaFreshnessAndConcurrency(t *testing.T) {
	// Mutating a returned schema (maps, element types and defaults) must
	// not leak into the next call.
	mutated := core.Schema()
	delete(mutated.Kinds, "shell")
	mutated.Kinds["exec"].Attributes["argv"].Type.Elem.Kind = eusocia.TypeInt
	mutated.Kinds["lifecycle"].Attributes["status"].Default.String = "sunset"

	fresh := core.Schema()
	if _, ok := fresh.Kinds["shell"]; !ok {
		t.Fatal("fresh Schema() missing shell after mutating a previous schema")
	}
	if got := fresh.Kinds["exec"].Attributes["argv"].Type.Elem.Kind; got != eusocia.TypeString {
		t.Errorf("fresh exec.argv element kind = %q, want string (shared state leaked)", got)
	}
	if got := fresh.Kinds["lifecycle"].Attributes["status"].Default.String; got != "active" {
		t.Errorf("fresh lifecycle.status default = %q, want active (shared state leaked)", got)
	}

	// Concurrent construction must be race-free and stable.
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan string, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if got := core.Dialect().ID(); got != (eusocia.DialectRef{Name: "core", Version: "1"}) {
					errs <- "unexpected dialect id"
					return
				}
				s := core.Schema()
				if len(s.Kinds) != len(expectedKinds) {
					errs <- "unexpected kind count"
					return
				}
				if _, err := json.Marshal(s); err != nil {
					errs <- err.Error()
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}
}
