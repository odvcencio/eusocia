package eusocia

import (
	"context"
	"io"
)

// Dialect is a registered language/domain dialect with a static schema.
type Dialect interface {
	ID() DialectRef
	Schema() Schema
}

// Validator statically checks an IR, returning diagnostics instead of
// panicking on invalid programs.
type Validator interface {
	Validate(*IR, CheckOptions) []Diagnostic
}

// Lowerer lowers a validated IR to a target Plan.
type Lowerer interface {
	Lower(*IR, LowerOptions) (Plan, []Diagnostic)
}

// Target is a compilation/execution target. Unsupported capabilities
// must fail statically with a diagnostic rather than silently degrade.
type Target interface {
	ID() string
	Capabilities() Capabilities
	Validator
	Lowerer
}

// Plan is a lowered, target-specific executable program.
type Plan interface {
	TargetID() string
	SemanticHash() string
}

// Emitter writes a Plan in a human- or machine-readable form. Emitting
// never executes user code.
type Emitter interface {
	Emit(Plan, io.Writer) error
}

// Executor executes a Plan. It is kept separate from pure compilation:
// parse, check, fmt, explain, and emit never call an Executor.
type Executor interface {
	Execute(context.Context, Plan, Runtime) (Receipt, error)
}

// CheckOptions controls static validation.
type CheckOptions struct {
	Target      string `json:"target,omitempty"`
	AllowSunset bool   `json:"allow_sunset"`
}

// LowerOptions controls lowering a validated IR.
type LowerOptions struct {
	Params map[string]Value `json:"params,omitempty"`
}

// Runtime is the execution environment supplied to an Executor. Secret
// and Env lookups are host functions so secrets are never embedded in a
// Plan or in IR.
type Runtime struct {
	WorkDir    string                                        `json:"work_dir,omitempty"`
	Secrets    func(context.Context, string) (string, error) `json:"-"`
	Env        func(string) string                           `json:"-"`
	HistoryDir string                                        `json:"history_dir,omitempty"`
	RunsDir    string                                        `json:"runs_dir,omitempty"`
	Cells      CellRuntime                                   `json:"-"`
}

// Capabilities declares what a target honestly supports. A capability
// that is false must be rejected statically (EUS4201), not degraded.
type Capabilities struct {
	StaticMatrix      bool `json:"static_matrix"`
	BoundedScatter    bool `json:"bounded_scatter"`
	TypedArtifacts    bool `json:"typed_artifacts"`
	SecretHandles     bool `json:"secret_handles"`
	Retry             bool `json:"retry"`
	Backoff           bool `json:"backoff"`
	Race              bool `json:"race"`
	BoundedLoop       bool `json:"bounded_loop"`
	Approval          bool `json:"approval"`
	EntityClaims      bool `json:"entity_claims"`
	IsolatedWorkspace bool `json:"isolated_workspace"`
	CostAccounting    bool `json:"cost_accounting"`
	StructuredArgv    bool `json:"structured_argv"`
	RunTelemetry      bool `json:"run_telemetry"`
	RetryFallback     bool `json:"retry_fallback"`
	InterruptPolicy   bool `json:"interrupt_policy"`
}

// Receipt is the outcome of executing a Plan. CostMicrosUSD is exact
// micro-USD; CostMicros is retained as the shorter alias name used by
// some contracts, in micro-USD.
type Receipt struct {
	RunID         string           `json:"run_id"`
	TargetID      string           `json:"target_id"`
	PlanHash      string           `json:"plan_hash"`
	Succeeded     bool             `json:"succeeded"`
	Status        string           `json:"status,omitempty"`
	WaitingNodeID string           `json:"waiting_node_id,omitempty"`
	WaitKind      string           `json:"wait_kind,omitempty"`
	WaitSignal    string           `json:"wait_signal,omitempty"`
	WaitUntil     string           `json:"wait_until,omitempty"`
	Outputs       map[string]Value `json:"outputs,omitempty"`
	Diagnostic    *RunDiagnostic   `json:"diagnostic,omitempty"`
	CostMicros    int64            `json:"cost_micros,omitempty"`
	CostMicrosUSD int64            `json:"cost_micros_usd,omitempty"`
}
