// Package core registers the universal Eusocia built-in dialect, core@1.
//
// The schema is deliberately permissive about node-to-node wiring: edges,
// exports and dynamic collections live in the IR graph, while each kind
// here declares the configuration attributes, named ports, child kinds,
// effects and generic controls it accepts. A few conventions are used
// throughout:
//
//   - A ChildSpec Max of unbounded (-1) means "no explicit upper bound".
//   - timeout, budget, retry, cache, when and condition attributes mirror
//     the generic IR controls of the same purpose; the ControlSet on each
//     kind records which of those controls a target must honour.
//   - shell prefers a raw command, exec prefers a structured argv, and
//     neither can be expressed as an any-of in AttrSpec, so command/argv
//     are optional attributes whose descriptions state the alternative.
package core

import eusocia "github.com/odvcencio/eusocia"

const (
	dialectName    = "core"
	dialectVersion = "1"

	// unbounded is the ChildSpec Max convention for "no upper bound".
	unbounded = -1
)

// coreBodyKinds are the node kinds that may appear in the body of a
// composition kind (pipeline, stage, swarm, scatter, ...). Adapter kinds
// from other dialects are not enumerated here; they compose through the
// same IR graph.
var coreBodyKinds = []string{
	"pipeline", "stage", "group", "parallel", "matrix", "scatter",
	"race", "join", "route", "loop", "swarm", "worker", "agent",
	"shell", "exec", "container", "cell", "verify", "gate", "approve", "pause", "subscribe",
}

// DialectRef returns the identifier of the universal core dialect.
func DialectRef() eusocia.DialectRef {
	return eusocia.DialectRef{Name: dialectName, Version: dialectVersion}
}

// Dialect returns the universal core dialect (core@1).
func Dialect() eusocia.Dialect {
	return dialect{}
}

type dialect struct{}

func (dialect) ID() eusocia.DialectRef { return DialectRef() }

func (dialect) Schema() eusocia.Schema { return Schema() }

// Schema returns a freshly built schema for core@1. Every call constructs
// new maps and values, so callers may mutate the result without affecting
// subsequent calls, and concurrent calls are race-free.
func Schema() eusocia.Schema {
	return eusocia.Schema{
		Types: map[string]eusocia.TypeSpec{
			"lifecycle": {
				Name:        "lifecycle",
				Description: "Pipeline lifecycle configuration; status is active, deprecated or sunset.",
				Fields: map[string]eusocia.Type{
					"version":      stringType(),
					"status":       stringType(),
					"sunset_after": durationType(),
					"sunset_at":    stringType(),
					"replaced_by":  stringType(),
					"reason":       stringType(),
					"retention":    nominalType("retention"),
				},
			},
			"retention": {
				Name:        "retention",
				Description: "Retention policy for detailed run records before rollup.",
				Fields: map[string]eusocia.Type{
					"keep_detailed_runs": intType(),
					"keep_detailed_for":  durationType(),
					"rollup_by":          stringType(),
					"archive_source":     stringType(),
				},
			},
			"telemetry": {
				Name:        "telemetry",
				Description: "Native run telemetry configuration.",
				Fields: map[string]eusocia.Type{
					"capture_environment":  boolType(),
					"capture_step_timings": boolType(),
					"capture_costs":        boolType(),
					"slow_step_warn":       durationType(),
					"tags":                 mapOf(stringType()),
				},
			},
		},
		Kinds: map[string]eusocia.KindSpec{
			"pipeline": addChildren(
				eusocia.NewKind("pipeline").
					Describe("Ordered pipeline of stages and steps.").
					Label(true).
					Optional("description", stringType(), nil, "human-readable description of the pipeline").
					Optional("timeout", durationType(), nil, "generic timeout control").
					Optional("budget", moneyType(), nil, "generic budget control").
					Optional("condition", boolType(), nil, "generic condition control; the pipeline runs only when true"),
				0, unbounded, coreBodyKinds...).
				Output("result", stringType()).
				AllControls().
				Build(),

			"stage": addChildren(
				eusocia.NewKind("stage").
					Describe("Named stage grouping steps that run as a unit.").
					Label(true).
					Optional("description", stringType(), nil, "human-readable description of the stage").
					Optional("after", listOf(stringType()), nil, "labels of stages or steps that must succeed first").
					Optional("timeout", durationType(), nil, "generic timeout control").
					Optional("budget", moneyType(), nil, "generic budget control").
					Optional("condition", boolType(), nil, "generic condition control; the stage runs only when true"),
				0, unbounded, coreBodyKinds...).
				Output("result", stringType()).
				AllControls().
				Build(),

			"group": addChildren(
				eusocia.NewKind("group").
					Describe("Grouping of steps with shared controls.").
					Optional("description", stringType(), nil, "human-readable description of the group").
					Optional("timeout", durationType(), nil, "generic timeout control").
					Optional("budget", moneyType(), nil, "generic budget control").
					Optional("condition", boolType(), nil, "generic condition control; the group runs only when true"),
				0, unbounded, coreBodyKinds...).
				Output("result", stringType()).
				AllControls().
				Build(),

			"parallel": addChildren(
				eusocia.NewKind("parallel").
					Describe("Steps that run concurrently.").
					Optional("description", stringType(), nil, "human-readable description of the parallel block").
					Optional("concurrency", intType(), nil, "maximum number of steps running at once").
					Optional("timeout", durationType(), nil, "generic timeout control").
					Optional("budget", moneyType(), nil, "generic budget control").
					Optional("condition", boolType(), nil, "generic condition control; the block runs only when true"),
				0, unbounded, coreBodyKinds...).
				Output("result", stringType()).
				AllControls().
				Build(),

			"matrix": addChildren(
				eusocia.NewKind("matrix").
					Describe("Static matrix: the body runs once per combination of collection axes. Arbitrary axis names (for example os, runner) are accepted in addition to axes and collection.").
					Optional("axes", mapOf(listOf(stringType())), nil, "named collection axes, each a static list of values").
					Optional("collection", listOf(stringType()), nil, "static collection values expanded by the matrix").
					Optional("yield", stringType(), nil, "name or expression yielded for each combination").
					Optional("concurrency", intType(), nil, "maximum number of combinations running at once").
					Optional("timeout", durationType(), nil, "generic timeout control").
					Optional("budget", moneyType(), nil, "generic budget control").
					Optional("condition", boolType(), nil, "generic condition control; the matrix runs only when true"),
				0, unbounded, coreBodyKinds...).
				Input("collection", eusocia.Type{Kind: eusocia.TypeList}).
				Output("result", listOf(stringType())).
				AllControls().
				Build(),

			"scatter": buildControls(
				addChildren(
					eusocia.NewKind("scatter").
						Describe("Bounded dynamic fan-out: the body runs once per item of a dynamic collection, at most max times.").
						Require("max", intType(), "maximum number of fan-out items (bounded scatter)").
						Optional("from", eusocia.Type{Kind: eusocia.TypeList}, nil, "dynamic collection to fan out over").
						Optional("concurrency", intType(), nil, "maximum number of items running at once").
						Optional("timeout", durationType(), nil, "generic timeout control").
						Optional("budget", moneyType(), nil, "generic budget control").
						Optional("condition", boolType(), nil, "generic condition control; the scatter runs only when true"),
					0, unbounded, coreBodyKinds...).
					Child(kindRef("stage"), 1, unbounded).
					Input("from", eusocia.Type{Kind: eusocia.TypeList}).
					Output("results", listOf(stringType())),
				eusocia.ControlSet{Timeout: true, Budget: true, Condition: true}),

			"race": buildControls(
				addChildren(
					eusocia.NewKind("race").
						Describe("Speculative race: the body alternatives run concurrently and the first success wins.").
						Optional("timeout", durationType(), nil, "generic timeout control").
						Optional("budget", moneyType(), nil, "generic budget control"),
					0, unbounded, coreBodyKinds...).
					Child(kindRef("worker"), 1, unbounded).
					Output("result", stringType()).
					Output("winner", stringType()),
				eusocia.ControlSet{Timeout: true, Budget: true}),

			"join": buildControls(
				eusocia.NewKind("join").
					Describe("Fan-in: collects the outputs of parallel branches into a single result.").
					Optional("ports", listOf(stringType()), nil, "named input ports to collect").
					Optional("outputs", mapOf(stringType()), nil, "named outputs assembled from the collected ports").
					Optional("timeout", durationType(), nil, "generic timeout control").
					Optional("condition", boolType(), nil, "generic condition control; the join runs only when true").
					Input("input", stringType()).
					Output("result", stringType()).
					Output("outputs", mapOf(stringType())),
				eusocia.ControlSet{Timeout: true, Condition: true}),

			"route": buildControls(
				addChildren(
					eusocia.NewKind("route").
						Describe("Conditional routing to the yes or no branch.").
						Require("on", boolType(), "routing predicate: a bool condition, or a string discriminator expression").
						Optional("yes", stringType(), nil, "branch taken when on is true or matches").
						Optional("no", stringType(), nil, "branch taken when on is false or does not match"),
					0, unbounded, coreBodyKinds...).
					Input("on", boolType()).
					Output("result", stringType()),
				eusocia.ControlSet{Condition: true}),

			"loop": addChildren(
				eusocia.NewKind("loop").
					Describe("Bounded loop: the body repeats until the exit condition holds, at most max times.").
					Require("max", intType(), "maximum number of iterations (bounded loop)").
					Optional("seed", stringType(), nil, "initial state expression supplied to the first iteration").
					Optional("until", boolType(), nil, "exit condition; the loop stops when this is true").
					Optional("condition", boolType(), nil, "alias for the until exit condition").
					Optional("timeout", durationType(), nil, "generic timeout control").
					Optional("budget", moneyType(), nil, "generic budget control").
					Optional("retry", intType(), nil, "generic retry control: additional attempts per iteration"),
				0, unbounded, coreBodyKinds...).
				Child(kindRef("stage"), 1, unbounded).
				Input("seed", stringType()).
				Output("result", stringType()).
				AllControls().
				Build(),

			"swarm": addChildren(
				eusocia.NewKind("swarm").
					Describe("Swarm of workers and agents, with generic defaults shared by its members.").
					Label(true).
					Optional("description", stringType(), nil, "human-readable description of the swarm").
					Optional("model", stringType(), nil, "default model for member workers and agents").
					Optional("concurrency", intType(), nil, "maximum number of members running at once").
					Optional("timeout", durationType(), nil, "generic timeout control and member default").
					Optional("budget", moneyType(), nil, "generic budget control and member default").
					Optional("condition", boolType(), nil, "generic condition control; the swarm runs only when true"),
				0, unbounded, coreBodyKinds...).
				Output("result", stringType()).
				AllControls().
				Build(),

			"worker": addProcessPorts(
				addExecAttrs(
					eusocia.NewKind("worker").
						Describe("A single worker execution unit with generic compatible defaults.").
						Optional("description", stringType(), nil, "human-readable description of the worker").
						Optional("model", stringType(), nil, "model or runner used by the worker").
						Optional("command", commandType(), nil, "raw shell command run by the worker").
						Optional("prompt", stringType(), nil, "prompt given to the worker").
						Optional("notes", stringType(), nil, "free-form notes about the worker"))).
				Output("result", stringType()).
				Output("evidence", evidenceType()).
				Effects(eusocia.Effect("execute")).
				AllControls().
				Build(),

			"agent": addProcessPorts(
				addChildren(
					addExecAttrs(
						eusocia.NewKind("agent").
							Describe("An agent execution unit driven by a model, prompt and optional tools.").
							Optional("description", stringType(), nil, "human-readable description of the agent").
							Optional("model", stringType(), nil, "model used by the agent").
							Optional("prompt", stringType(), nil, "prompt given to the agent").
							Optional("instructions", stringType(), nil, "standing instructions for the agent").
							Optional("command", commandType(), nil, "raw shell command run by the agent").
							Optional("tools", listOf(stringType()), nil, "tool names available to the agent")),
					0, unbounded, "pipeline", "stage").
					Input("input", stringType())).
				Output("result", stringType()).
				Output("evidence", evidenceType()).
				Effects(eusocia.Effect("execute")).
				AllControls().
				Build(),

			"shell": addProcessPorts(
				addExecAttrs(
					eusocia.NewKind("shell").
						Describe("Run a raw shell command string.").
						Optional("command", commandType(), nil, "raw shell command; required unless argv is set").
						Optional("argv", listOf(stringType()), nil, "structured argv alternative to command; command is required unless argv is set"))).
				Effects(eusocia.Effect("execute")).
				AllControls().
				Build(),

			"exec": addProcessPorts(
				addExecAttrs(
					eusocia.NewKind("exec").
						Describe("Run a process directly from a structured argv, without a shell.").
						Require("argv", listOf(stringType()), "structured argument vector, first element is the program").
						Optional("command", commandType(), nil, "optional shell command fallback"))).
				Effects(eusocia.Effect("execute")).
				AllControls().
				Build(),

			"container": addProcessPorts(
				addExecAttrs(
					eusocia.NewKind("container").
						Describe("Run a container image.").
						Require("image", stringType(), "container image reference").
						Optional("command", commandType(), nil, "raw command run in the container").
						Optional("argv", listOf(stringType()), nil, "structured argv run in the container").
						Optional("memory", bytesType(), nil, "memory limit for the container"))).
				Effects(eusocia.Effect("execute")).
				AllControls().
				Build(),

			"cell": addChildren(
				addProcessPorts(
					addExecAttrs(
						eusocia.NewKind("cell").
							Describe("Run work inside an isolated disposable workspace and toolchain Cell.").
							Optional("toolchain", stringType(), nil, "immutable toolchain bundle reference").
							Optional("image", stringType(), nil, "container or cell image reference").
							Optional("workspace", stringType(), nil, "workspace isolation mode (cow, readonly, host)").
							Optional("isolation", stringType(), nil, "isolation tier (workspace, hardened, vm, multi_tenant)").
							Optional("multi_tenant", boolType(), nil, "require hardware-VM multi-tenant isolation (Tier 2)").
							Optional("network", stringType(), nil, "network policy (none, proxy, gateway, host)").
							Optional("network_allowlist", listOf(stringType()), nil, "outbound host/prefix allowlist enforced by gateway").
							Optional("egress", stringType(), nil, "egress gateway reference or policy name").
							Optional("cpu", decimalType(), nil, "CPU quota limit").
							Optional("memory", bytesType(), nil, "memory limit").
							Optional("pids", intType(), nil, "maximum PIDs").
							Optional("max_pids", intType(), nil, "maximum PIDs (alias for pids)").
							Optional("artifacts", listOf(pathType()), nil, "zero-copy read-only artifact mounts").
							Optional("secrets", listOf(stringType()), nil, "secret references injected outside the cell").
							Optional("command", commandType(), nil, "raw command run in the cell").
							Optional("argv", listOf(stringType()), nil, "structured argv run in the cell"))),
				0, unbounded, coreBodyKinds...).
				Effects(eusocia.Effect("execute")).
				AllControls().
				Build(),

			"verify": eusocia.NewKind("verify").
				Describe("Run a verification command and report an ok result with evidence.").
				Optional("command", commandType(), nil, "raw verification command").
				Optional("argv", listOf(stringType()), nil, "structured verification argv").
				Optional("input", artifactType(), nil, "primary input artifact to verify").
				Optional("inputs", mapOf(artifactType()), nil, "named input artifacts to verify").
				Optional("outputs", mapOf(evidenceType()), nil, "declared verification outputs, including ok, report and evidence").
				Optional("working_dir", pathType(), nil, "working directory for the verification").
				Optional("env", mapOf(stringType()), nil, "environment variables; values may be secret or env references").
				Optional("timeout", durationType(), nil, "generic timeout control").
				Optional("retry", intType(), nil, "generic retry control: additional attempts").
				Optional("cache", boolType(), nil, "generic cache control").
				Optional("budget", moneyType(), nil, "generic budget control").
				Optional("when", boolType(), nil, "run only when this predicate is true").
				Optional("condition", boolType(), nil, "alias for when").
				Input("input", artifactType()).
				Output("ok", boolType()).
				Output("report", stringType()).
				Output("evidence", evidenceType()).
				Output("stdout", stringType()).
				Effects(eusocia.Effect("execute")).
				AllControls().
				Build(),

			"gate": eusocia.NewKind("gate").
				Describe("Quality gate: require named evidence or checks, optionally by running a command.").
				Optional("require", listOf(stringType()), nil, "evidence or check names that must be present and ok").
				Optional("command", commandType(), nil, "raw command run by the gate").
				Optional("argv", listOf(stringType()), nil, "structured argv run by the gate").
				Optional("evidence", evidenceType(), nil, "evidence the gate must produce or present").
				Optional("input", artifactType(), nil, "primary input artifact").
				Optional("inputs", mapOf(artifactType()), nil, "named input artifacts").
				Optional("working_dir", pathType(), nil, "working directory for the gate command").
				Optional("env", mapOf(stringType()), nil, "environment variables; values may be secret or env references").
				Optional("timeout", durationType(), nil, "generic timeout control").
				Optional("retry", intType(), nil, "generic retry control: additional attempts").
				Optional("cache", boolType(), nil, "generic cache control").
				Optional("budget", moneyType(), nil, "generic budget control").
				Optional("when", boolType(), nil, "run only when this predicate is true").
				Optional("condition", boolType(), nil, "alias for when").
				Input("input", artifactType()).
				Output("ok", boolType()).
				Output("evidence", evidenceType()).
				Effects(eusocia.Effect("execute")).
				AllControls().
				Build(),

			"approve": buildControls(
				eusocia.NewKind("approve").
					Describe("Human or policy approval checkpoint.").
					Optional("message", stringType(), nil, "message presented for approval").
					Optional("evidence", evidenceType(), nil, "evidence presented for approval").
					Optional("policy", stringType(), nil, "approval policy name or expression").
					Optional("timeout", durationType(), nil, "generic timeout control").
					Optional("when", boolType(), nil, "request approval only when this predicate is true").
					Optional("condition", boolType(), nil, "alias for when").
					Output("ok", boolType()).
					Output("approved", boolType()).
					Output("reason", stringType()).
					Output("decided_by", stringType()).
					Output("evidence", evidenceType()).
					Effects(eusocia.Effect("approve")),
				eusocia.ControlSet{Timeout: true, Condition: true}),

			"subscribe": buildControls(
				eusocia.NewKind("subscribe").
					Describe("Wait for a source run or node to complete successfully.").
					Require("run", stringType(), "source run ID").
					Optional("node", stringType(), nil, "exact source node ID").
					Optional("when", boolType(), nil, "subscribe only when this predicate is true").
					Optional("condition", boolType(), nil, "alias for when").
					Output("ok", boolType()).
					Output("run_id", stringType()).
					Output("node_id", stringType()).
					Output("payload", stringType()).
					Effects(eusocia.Effect("subscribe")),
				eusocia.ControlSet{Condition: true}),

			"pause": buildControls(
				eusocia.NewKind("pause").
					Describe("Pause execution until resumed manually, by named signal, or by durable timer.").
					Optional("message", stringType(), nil, "message presented while paused").
					Optional("delay", durationType(), nil, "durable timer duration before auto-resuming").
					Optional("until", stringType(), nil, "RFC3339 wall-clock timestamp before auto-resuming").
					Optional("signal", stringType(), nil, "named external signal required before resuming").
					Optional("evidence", evidenceType(), nil, "evidence presented while paused").
					Optional("timeout", durationType(), nil, "generic timeout control").
					Optional("when", boolType(), nil, "pause only when this predicate is true").
					Optional("condition", boolType(), nil, "alias for when").
					Output("ok", boolType()).
					Output("payload", stringType()).
					Output("resumed_by", stringType()).
					Output("evidence", evidenceType()).
					Effects(eusocia.Effect("pause")),
				eusocia.ControlSet{Timeout: true, Condition: true}),

			"lifecycle": eusocia.NewKind("lifecycle").
				Describe("Lifecycle configuration: version, status (active|deprecated|sunset), sunset timing and replacement.").
				Optional("version", stringType(), nil, "configuration version").
				Optional("status", stringType(), valuePtr(eusocia.Value{Kind: eusocia.ValueString, String: "active"}), "lifecycle status: active, deprecated or sunset").
				Optional("sunset_after", durationType(), nil, "duration after which this configuration sunsets").
				Optional("sunset_at", stringType(), nil, "time at which this configuration sunsets").
				Optional("replaced_by", stringType(), nil, "configuration that replaces this one").
				Optional("reason", stringType(), nil, "reason for the lifecycle status").
				Child(kindRef("retention"), 0, 1).
				Build(),

			"retention": eusocia.NewKind("retention").
				Describe("Retention policy for detailed run records before rollup.").
				Optional("keep_detailed_runs", intType(), nil, "number of detailed runs kept before rollup").
				Optional("keep_detailed_for", durationType(), nil, "how long detailed runs are kept before rollup").
				Optional("rollup_by", stringType(), nil, "rollup grouping key, for example env").
				Optional("archive_source", stringType(), nil, "source archive mode at sunset: hash, compressed or full").
				Build(),

			"telemetry": eusocia.NewKind("telemetry").
				Describe("Native run telemetry configuration.").
				Optional("capture_environment", boolType(), nil, "capture a sanitized environment snapshot per run").
				Optional("capture_step_timings", boolType(), nil, "capture per-step timings").
				Optional("capture_costs", boolType(), nil, "capture per-step costs in exact micro-USD").
				Optional("slow_step_warn", durationType(), nil, "warn when a step takes longer than this duration").
				Optional("tags", mapOf(stringType()), nil, "string tags attached to every run record").
				Build(),
		},
	}
}

// --- small type helpers (fresh values on every call) ---

func boolType() eusocia.Type     { return eusocia.Type{Kind: eusocia.TypeBool} }
func stringType() eusocia.Type   { return eusocia.Type{Kind: eusocia.TypeString} }
func intType() eusocia.Type      { return eusocia.Type{Kind: eusocia.TypeInt} }
func decimalType() eusocia.Type  { return eusocia.Type{Kind: eusocia.TypeDecimal} }
func durationType() eusocia.Type { return eusocia.Type{Kind: eusocia.TypeDuration} }
func bytesType() eusocia.Type    { return eusocia.Type{Kind: eusocia.TypeBytes} }
func moneyType() eusocia.Type    { return eusocia.Type{Kind: eusocia.TypeMoney} }
func pathType() eusocia.Type     { return eusocia.Type{Kind: eusocia.TypePath} }
func commandType() eusocia.Type  { return eusocia.Type{Kind: eusocia.TypeCommand} }
func artifactType() eusocia.Type { return eusocia.Type{Kind: eusocia.TypeArtifact} }
func evidenceType() eusocia.Type { return eusocia.Type{Kind: eusocia.TypeEvidence} }

func nominalType(name string) eusocia.Type {
	return eusocia.Type{Kind: eusocia.TypeNominal, Name: name}
}

func listOf(elem eusocia.Type) eusocia.Type {
	e := elem
	return eusocia.Type{Kind: eusocia.TypeList, Elem: &e}
}

func mapOf(elem eusocia.Type) eusocia.Type {
	e := elem
	return eusocia.Type{Kind: eusocia.TypeMap, Elem: &e}
}

func valuePtr(v eusocia.Value) *eusocia.Value {
	return &v
}

func kindRef(name string) eusocia.KindRef {
	return eusocia.KindRef{Dialect: dialectName, Name: name, Version: dialectVersion}
}

// addChildren registers min..max children for each named core kind.
func addChildren(b *eusocia.KindBuilder, min, max int, names ...string) *eusocia.KindBuilder {
	for _, name := range names {
		b.Child(kindRef(name), min, max)
	}
	return b
}

// addExecAttrs adds the attributes shared by process-running kinds. The
// timeout/retry/cache/budget/when/condition attributes mirror the generic
// IR controls; each kind's ControlSet declares which controls are honoured.
func addExecAttrs(b *eusocia.KindBuilder) *eusocia.KindBuilder {
	return b.
		Optional("working_dir", pathType(), nil, "working directory for the process").
		Optional("env", mapOf(stringType()), nil, "environment variables; values may be secret or env references").
		Optional("inputs", mapOf(artifactType()), nil, "named input artifacts").
		Optional("outputs", mapOf(artifactType()), nil, "named output artifacts").
		Optional("artifacts", listOf(artifactType()), nil, "zero-copy staged artifact inputs").
		Optional("cpu", decimalType(), nil, "CPU quota / cores requested").
		Optional("memory", bytesType(), nil, "memory quota limit").
		Optional("gpu", stringType(), nil, "accelerator/GPU specification (e.g. a100:1)").
		Optional("partition", stringType(), nil, "cluster queue or partition name (for batch targets such as slurm)").
		Optional("account", stringType(), nil, "cluster billing/allocation account (for batch targets such as slurm)").
		Optional("digest_mode", stringType(), nil, "artifact cache digest strategy: sha256, stat, or merkle").
		Optional("when", boolType(), nil, "run only when this predicate is true").
		Optional("condition", boolType(), nil, "alias for when").
		Optional("timeout", durationType(), nil, "generic timeout control").
		Optional("retry", intType(), nil, "generic retry control: additional attempts").
		Optional("cache", boolType(), nil, "generic cache control").
		Optional("budget", moneyType(), nil, "generic budget control").
		Optional("on_interrupt", stringType(), nil, "what a resume does with a step that a crash cut off: rerun (default), ask for approval, or fail")
}

// addProcessPorts adds the standard process ports.
func addProcessPorts(b *eusocia.KindBuilder) *eusocia.KindBuilder {
	return b.
		Input("stdin", stringType()).
		Output("stdout", stringType()).
		Output("stderr", stringType()).
		Output("exit_code", intType())
}

// buildControls builds b and overrides its ControlSet. KindBuilder only
// offers AllControls, so kinds with a selective control set use this helper.
func buildControls(b *eusocia.KindBuilder, controls eusocia.ControlSet) eusocia.KindSpec {
	spec := b.Build()
	spec.Controls = controls
	return spec
}
