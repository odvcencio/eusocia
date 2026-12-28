// Package local implements the native local executor target for
// eusocia: it lowers an IR to a local Plan and executes it directly on
// the host with shell commands, structured argv processes, verification
// and gate nodes, and bring-your-own stdio adapters pinned by an adapter
// lockfile. Every execution records a persistent RunDiagnostic (with
// per-step timings) into the history store.
package local

import (
	"context"
	"fmt"
	"time"

	eusocia "github.com/odvcencio/eusocia"
)

// TargetID is the ID of the native local-shell target.
const TargetID = "local-shell"

var _ eusocia.Target = LocalTarget{}

// LocalTarget is the native local executor target. It is stateless; all
// execution-time configuration lives in LocalOptions on the Executor.
type LocalTarget struct{}

// NewTarget returns a new local-shell target.
func NewTarget() *LocalTarget {
	return &LocalTarget{}
}

// ID returns the target ID.
func (LocalTarget) ID() string {
	return TargetID
}

// Capabilities reports what the local executor honestly supports. The
// executor starts every step as soon as its own dependencies are done
// (stage barriers, parallel and race concurrency, bounded scatter/matrix
// expansion and bounded loops), honours structured argv, retry with backoff, node-scoped
// secret/env resolution, typed process outputs and run telemetry via
// the history store. It does not provide human approval, entity-claim
// enforcement, or an isolated workspace.
func (LocalTarget) Capabilities() eusocia.Capabilities {
	return eusocia.Capabilities{
		StaticMatrix:      true,
		BoundedScatter:    true,
		TypedArtifacts:    true,
		SecretHandles:     true,
		Retry:             true,
		Backoff:           true,
		Race:              true,
		BoundedLoop:       true,
		Approval:          true,
		EntityClaims:      false,
		IsolatedWorkspace: false,
		CostAccounting:    true,
		StructuredArgv:    true,
		RunTelemetry:      true,
		RetryFallback:     false,
		InterruptPolicy:   true,
	}
}

// Validate statically checks an IR for this target. A nil IR is rejected
// with EUS1301, and a sunset lifecycle that is not explicitly allowed is
// rejected with EUS1702.
func (LocalTarget) Validate(ir *eusocia.IR, opts eusocia.CheckOptions) []eusocia.Diagnostic {
	if ir == nil {
		return []eusocia.Diagnostic{{
			Code:     "EUS1301",
			Severity: eusocia.SeverityError,
			Message:  "nil IR",
			Hint:     "provide a non-nil eusocia IR",
		}}
	}
	if ir.Lifecycle != nil && ir.Lifecycle.Status == eusocia.LifecycleSunset && !opts.AllowSunset {
		return []eusocia.Diagnostic{{
			Code:     "EUS1702",
			Severity: eusocia.SeverityError,
			Message:  "lifecycle status is \"sunset\"",
			Hint:     "Pass --allow-sunset to inspect or archive a sunset configuration",
		}}
	}
	return nil
}

// Lower lowers a validated IR to a local Plan holding the IR. The plan's
// semantic hash is computed from the IR at lowering time, and any
// parameter values supplied in opts are carried into execution.
func (LocalTarget) Lower(ir *eusocia.IR, opts eusocia.LowerOptions) (eusocia.Plan, []eusocia.Diagnostic) {
	if ir == nil {
		return nil, []eusocia.Diagnostic{{
			Code:     "EUS1301",
			Severity: eusocia.SeverityError,
			Message:  "nil IR",
			Hint:     "provide a non-nil eusocia IR",
		}}
	}
	hash, err := ir.SemanticHash()
	if err != nil {
		return nil, []eusocia.Diagnostic{{
			Code:     "EUS1301",
			Severity: eusocia.SeverityError,
			Message:  fmt.Sprintf("compute semantic hash: %v", err),
			Hint:     "provide a valid eusocia IR",
		}}
	}
	var params map[string]eusocia.Value
	if len(opts.Params) > 0 {
		params = make(map[string]eusocia.Value, len(opts.Params))
		for k, v := range opts.Params {
			params[k] = v
		}
	}
	return &Plan{ir: ir, hash: hash, params: params}, nil
}

// Plan is a lowered local-shell plan wrapping a single IR.
type Plan struct {
	ir     *eusocia.IR
	hash   string
	params map[string]eusocia.Value
}

var _ eusocia.Plan = (*Plan)(nil)

// TargetID returns the ID of the target that produced the plan.
func (p *Plan) TargetID() string {
	return TargetID
}

// SemanticHash returns the semantic hash recorded at lowering time. If
// no hash was recorded (for example for a zero Plan), it is computed
// from the wrapped IR; a nil plan or nil IR yields "".
func (p *Plan) SemanticHash() string {
	if p == nil {
		return ""
	}
	if p.hash != "" {
		return p.hash
	}
	if p.ir == nil {
		return ""
	}
	hash, err := p.ir.SemanticHash()
	if err != nil {
		return ""
	}
	return hash
}

// IR returns the IR wrapped by the plan, or nil for a nil plan.
func (p *Plan) IR() *eusocia.IR {
	if p == nil {
		return nil
	}
	return p.ir
}

// NodeHandler implements a node kind that the local executor does not
// natively understand (for example a composite dialect node). It receives
// the node's subgraph (child nodes, regions and edges flattened into the
// enclosing region) via NodeRequest and returns outputs/status via
// NodeResponse. A handler that returns status "waiting" pauses the run
// durably, mirroring approve/pause nodes.
type NodeHandler func(ctx context.Context, req NodeRequest) (NodeResponse, error)

// NodeRequest carries everything a NodeHandler needs to execute a node:
// the node itself, the full IR, the handler node's subgraph collected
// from the IR, execution context (run id, working directory, vars,
// prior node outputs, env pairs) and the runtime.
type NodeRequest struct {
	Node         *eusocia.Node
	IR           *eusocia.IR
	ChildNodes   []eusocia.Node
	ChildRegions []eusocia.Region
	ChildEdges   []eusocia.Edge
	RunID        string
	WorkDir      string
	Vars         map[string]eusocia.Value
	NodeOutputs  map[string]map[string]eusocia.Value
	Env          []string
	Runtime      eusocia.Runtime

	// InstanceID is the node ID plus the item, round or retry it runs for.
	InstanceID string
	// IdempotencyKey stays the same when this step is retried or run again
	// after a crash. Pass it to services that can recognize repeated work.
	IdempotencyKey string
}

// NodeResponse is the result returned by a NodeHandler. An empty Status
// defaults to "ok". WaitKind/WaitMessage/WaitSignal/WakeAt describe a
// durable wait when Status is "waiting".
type NodeResponse struct {
	Status         string
	Outputs        map[string]eusocia.Value
	CostMicros     int64
	Evidence       []string
	WaitKind       string
	WaitMessage    string
	WaitSignal     string
	WakeAt         string
	FaultKind      string
	FaultDigest    string
	FaultResources []string
}

// LocalOptions configures a local Executor.
type LocalOptions struct {
	// PipelineID identifies the pipeline in the history store. When
	// empty, the IR metadata name (then root label/ID) is used.
	PipelineID string
	// SourcePath is the source file recorded in run diagnostics.
	SourcePath string
	// LockfilePath points to a eusocia.adapters.lock file for BYO
	// stdio adapters. Ignored when Lockfile is set.
	LockfilePath string
	// EusociaVersion overrides the version recorded in environment
	// snapshots when non-empty.
	EusociaVersion string
	// Lockfile pins BYO adapters by dialect. Takes precedence over
	// LockfilePath.
	Lockfile *eusocia.AdapterLockfile
	// AllowSunset permits executing an IR whose lifecycle is sunset.
	AllowSunset bool
	// NoCache disables reading from or writing to the local action cache.
	NoCache bool
	// RefreshCache bypasses action cache lookups while still publishing fresh results.
	RefreshCache bool
	// CacheDigestMode selects how cached artifacts are fingerprinted ("sha256", "stat", "merkle").
	CacheDigestMode string
	// WorkspaceDigestMode selects run-end workspace fingerprinting ("auto", "git", "stat", "full", "none").
	// Empty defaults to "auto" (git HEAD+dirty only; zero file reads on non-git dirs).
	WorkspaceDigestMode string
	// ZeroCopyArtifacts prefers zero-copy hardlink staging when caching/restoring artifacts.
	ZeroCopyArtifacts bool
	// CacheDir overrides the action cache root (defaults to <workDir>/.eusocia/cache).
	CacheDir string
	// RemoteCacheURL configures an optional shared HTTP CAS cache endpoint.
	RemoteCacheURL string
	// RemoteCacheToken configures an optional Bearer token for RemoteCacheURL.
	RemoteCacheToken string
	// RemoteCacheReadOnly reads from RemoteCacheURL without uploading new entries.
	RemoteCacheReadOnly bool
	// HistoryBackend selects the history storage engine ("corkscrew" or "json").
	HistoryBackend string
	// RunsDir overrides the durable execution journal root (defaults to rt.RunsDir or <workDir>/.eusocia/runs).
	RunsDir string
	// RunID optionally pins the run identifier assigned to a new execution.
	RunID string
	// ResumeRunID resumes an existing durable execution from its journal without re-running completed nodes.
	ResumeRunID string
	// Unattended marks a resume that no person asked for, such as recovery
	// after a timer or a crash. Plain pauses then keep waiting for a person.
	Unattended bool
	// AllowPlanPatch permits resuming with an updated IR SemanticPlanHash while
	// still replaying already-completed nodes verbatim.
	AllowPlanPatch bool
	// MaxParallel limits how many steps of a run execute at once. Zero means
	// twice the number of CPUs, and at least 16, because many steps mostly wait
	// for something else.
	MaxParallel int
	// Now optionally supplies the wall-clock time used for durable timers. Defaults to time.Now.
	Now func() time.Time
	// OnEvent, when set, receives events streamed by BYO adapters.
	OnEvent func(eusocia.AdapterEvent)
	// KindHandlers registers pluggable handlers for node kinds the local
	// executor does not natively understand (dialect-qualified keys such
	// as "custom.composite" take precedence over bare kind names such as
	// "composite"). Handler nodes' child subgraphs are not executed
	// directly; they are passed to the handler via NodeRequest instead.
	KindHandlers map[string]NodeHandler
}

// mergeLocalOptions folds opts in order into a single LocalOptions:
// non-zero fields of later options win, and AllowSunset is sticky-true.
func mergeLocalOptions(opts []LocalOptions) LocalOptions {
	var out LocalOptions
	for _, o := range opts {
		if o.PipelineID != "" {
			out.PipelineID = o.PipelineID
		}
		if o.SourcePath != "" {
			out.SourcePath = o.SourcePath
		}
		if o.LockfilePath != "" {
			out.LockfilePath = o.LockfilePath
		}
		if o.EusociaVersion != "" {
			out.EusociaVersion = o.EusociaVersion
		}
		if o.Lockfile != nil {
			out.Lockfile = o.Lockfile
		}
		if o.AllowSunset {
			out.AllowSunset = true
		}
		if o.NoCache {
			out.NoCache = true
		}
		if o.RefreshCache {
			out.RefreshCache = true
		}
		if o.CacheDigestMode != "" {
			out.CacheDigestMode = o.CacheDigestMode
		}
		if o.WorkspaceDigestMode != "" {
			out.WorkspaceDigestMode = o.WorkspaceDigestMode
		}
		if o.ZeroCopyArtifacts {
			out.ZeroCopyArtifacts = true
		}
		if o.CacheDir != "" {
			out.CacheDir = o.CacheDir
		}
		if o.RemoteCacheURL != "" {
			out.RemoteCacheURL = o.RemoteCacheURL
		}
		if o.RemoteCacheToken != "" {
			out.RemoteCacheToken = o.RemoteCacheToken
		}
		if o.RemoteCacheReadOnly {
			out.RemoteCacheReadOnly = true
		}
		if o.HistoryBackend != "" {
			out.HistoryBackend = o.HistoryBackend
		}
		if o.RunsDir != "" {
			out.RunsDir = o.RunsDir
		}
		if o.MaxParallel != 0 {
			out.MaxParallel = o.MaxParallel
		}
		if o.RunID != "" {
			out.RunID = o.RunID
		}
		if o.ResumeRunID != "" {
			out.ResumeRunID = o.ResumeRunID
		}
		if o.Unattended {
			out.Unattended = true
		}
		if o.AllowPlanPatch {
			out.AllowPlanPatch = true
		}
		if o.Now != nil {
			out.Now = o.Now
		}
		if o.OnEvent != nil {
			out.OnEvent = o.OnEvent
		}
		if len(o.KindHandlers) > 0 {
			if out.KindHandlers == nil {
				out.KindHandlers = make(map[string]NodeHandler, len(o.KindHandlers))
			}
			for k, h := range o.KindHandlers {
				out.KindHandlers[k] = h
			}
		}
	}
	return out
}

// Executor executes local-shell plans. It is safe for concurrent use:
// each Execute call carries its own execution state, and node-scoped
// secrets/environment are resolved per node, never through global state.
type Executor struct {
	opts LocalOptions
}

var _ eusocia.Executor = (*Executor)(nil)

// NewExecutor returns an Executor configured by merging opts in order.
func NewExecutor(opts ...LocalOptions) *Executor {
	return &Executor{opts: mergeLocalOptions(opts)}
}
