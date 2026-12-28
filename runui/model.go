// Package runui serves the single-operator Eusocia console. The browser and
// MCP clients use the same commands. No command accepts source, argv or paths.
package runui

import (
	"errors"
	"slices"
)

type ParamSpec struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Default  string `json:"default,omitempty"`
	Required bool   `json:"required"`
}

// Environment contains the allowlisted fields that may leave a worker.
// In particular this is not a serialised IR, receipt, or journal.
type Environment struct {
	ID           string      `json:"environment"`
	Pipeline     string      `json:"pipeline"`
	Plan         string      `json:"plan"`
	Source       string      `json:"source_sha256"`
	Online       bool        `json:"online"`
	Drained      bool        `json:"drained"`
	Busy         bool        `json:"busy"`
	Pending      string      `json:"pending,omitempty"`
	Notice       string      `json:"notice,omitempty"`
	Remote       bool        `json:"remote"`
	CPUs         int         `json:"vcpus,omitempty"`
	LabelsHidden bool        `json:"labels_hidden"`
	CompileError string      `json:"compile_error,omitempty"`
	Params       []ParamSpec `json:"params,omitempty"`
	Steps        []Step      `json:"steps"`
	Runs         []Run       `json:"runs"`
}

type Step struct {
	ID          string   `json:"node"`
	Kind        string   `json:"kind"`
	Wave        int      `json:"wave"`
	Line        uint32   `json:"line,omitempty"`
	Deps        []string `json:"deps,omitempty"`
	TimeoutMS   int64    `json:"timeout_ms,omitempty"`
	Cacheable   bool     `json:"cacheable,omitempty"`
	Secret      string   `json:"secret_handling,omitempty"`
	Command     bool     `json:"command_redacted,omitempty"`
	Environment bool     `json:"environment_redacted,omitempty"`
	Message     bool     `json:"message_redacted,omitempty"`
	Retries     uint32   `json:"retry_limit"`
}

type Run struct {
	ID          string            `json:"run_id"`
	Status      string            `json:"status"`
	Started     string            `json:"started"`
	Finished    string            `json:"finished,omitempty"`
	Revision    string            `json:"revision"`
	Resumes     int               `json:"resumes"`
	Node        string            `json:"node"`
	Live        bool              `json:"live,omitempty"`
	Wait        string            `json:"wait,omitempty"`
	WaitUntil   string            `json:"wait_until,omitempty"`
	Decision    string            `json:"decision,omitempty"`
	Recoverable string            `json:"recoverable,omitempty"`
	Cost        int64             `json:"cost_micros_usd"`
	Estimate    *int64            `json:"estimate_micros_usd,omitempty"`
	Steps       map[string]Result `json:"steps"`
}

type Result struct {
	Status   string `json:"status"`
	Duration int64  `json:"duration_ms"`
	Cached   bool   `json:"cache_hit"`
	Started  string `json:"started_at,omitempty"`
	Finished string `json:"finished_at,omitempty"`
	Attempt  int    `json:"attempt"`
	Queue    int64  `json:"queue_ms"`
	Cost     int64  `json:"cost_micros_usd"`
}

type Command struct {
	Action      string `json:"action"`
	Environment string `json:"environment"`
	Plan        string `json:"plan"`
	RunID       string `json:"run_id,omitempty"`
	Revision    string `json:"revision,omitempty"`
	Node        string `json:"node,omitempty"`
}

type Backend interface {
	Environments() ([]Environment, error)
	Dispatch(Command) error
}

// ControlBackend extends Backend for multi-workflow fleet control centers.
type ControlBackend interface {
	Backend
	DefaultTab() string
	LabelsHidden() bool
	Overview() (Overview, error)
	Workflows() ([]WorkflowEntry, error)
	CheckSource(DispatchRequest) CheckResponse
	Launch(DispatchRequest) (LaunchResponse, error)
	Rescan() error
	RunEvents(runID string) ([]EventSummary, error)
	EventsHub() *EventHub
	Schema() SchemaCatalog
}

type DurationMetrics struct {
	MinMS  int64   `json:"min_ms"`
	MeanMS float64 `json:"mean_ms"`
	P50MS  int64   `json:"p50_ms"`
	P95MS  int64   `json:"p95_ms"`
	P99MS  int64   `json:"p99_ms"`
	MaxMS  int64   `json:"max_ms"`
}

type FleetMetrics struct {
	TotalRuns       int             `json:"total_runs"`
	Running         int             `json:"running"`
	Waiting         int             `json:"waiting"`
	Recoverable     int             `json:"recoverable"`
	Passed          int             `json:"passed"`
	Failed          int             `json:"failed"`
	PassRatePct     float64         `json:"pass_rate_pct"`
	CacheHits       int             `json:"cache_hits"`
	TotalSteps      int             `json:"total_steps"`
	CacheRatePct    float64         `json:"cache_rate_pct"`
	TotalCostMicros int64           `json:"total_cost_micros_usd"`
	Duration        DurationMetrics `json:"duration"`
}

type TrendPoint struct {
	RunID      string `json:"run_id"`
	Pipeline   string `json:"pipeline"`
	EnvID      string `json:"environment"`
	Status     string `json:"status"`
	DurationMS int64  `json:"duration_ms"`
	CostMicros int64  `json:"cost_micros_usd"`
	Started    string `json:"started"`
}

type AttentionItem struct {
	RunID    string   `json:"run_id"`
	Pipeline string   `json:"pipeline"`
	EnvID    string   `json:"environment"`
	Plan     string   `json:"plan"`
	Revision string   `json:"revision"`
	Node     string   `json:"node"`
	Status   string   `json:"status"`
	Reason   string   `json:"reason"`
	WaitKind string   `json:"wait_kind,omitempty"`
	Decision string   `json:"decision,omitempty"`
	Actions  []string `json:"actions,omitempty"`
}

type PipelineMetric struct {
	Pipeline        string  `json:"pipeline"`
	EnvID           string  `json:"environment"`
	Runs            int     `json:"runs"`
	Passed          int     `json:"passed"`
	Failed          int     `json:"failed"`
	Waiting         int     `json:"waiting"`
	PassRatePct     float64 `json:"pass_rate_pct"`
	P50MS           int64   `json:"p50_ms"`
	P95MS           int64   `json:"p95_ms"`
	TotalCostMicros int64   `json:"total_cost_micros_usd"`
	LastStatus      string  `json:"last_status,omitempty"`
	LastStarted     string  `json:"last_started,omitempty"`
}

type StepKindMetric struct {
	Kind       string  `json:"kind"`
	Count      int     `json:"count"`
	PassCount  int     `json:"pass_count"`
	FailCount  int     `json:"fail_count"`
	MeanMS     float64 `json:"mean_ms"`
	P95MS      int64   `json:"p95_ms"`
	CostMicros int64   `json:"cost_micros_usd"`
}

type RunSummary struct {
	RunID       string `json:"run_id"`
	Pipeline    string `json:"pipeline"`
	EnvID       string `json:"environment"`
	Plan        string `json:"plan"`
	Revision    string `json:"revision"`
	Node        string `json:"node,omitempty"`
	Status      string `json:"status"`
	Started     string `json:"started"`
	Finished    string `json:"finished,omitempty"`
	DurationMS  int64  `json:"duration_ms"`
	StepDone    int    `json:"step_done"`
	StepTotal   int    `json:"step_total"`
	CacheHits   int    `json:"cache_hits"`
	CostMicros  int64  `json:"cost_micros_usd"`
	Resumes     int    `json:"resumes"`
	Recoverable string `json:"recoverable,omitempty"`
	Wait        string `json:"wait,omitempty"`
}

type EventSummary struct {
	Seq        uint64 `json:"seq"`
	Kind       string `json:"kind"`
	At         string `json:"at"`
	Node       string `json:"node,omitempty"`
	Status     string `json:"status,omitempty"`
	WaitKind   string `json:"wait_kind,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	CostMicros int64  `json:"cost_micros_usd,omitempty"`
	Cached     bool   `json:"cache_hit,omitempty"`
}

type WorkflowEntry struct {
	ID           string      `json:"id"`
	Pipeline     string      `json:"pipeline"`
	Plan         string      `json:"plan"`
	Source       string      `json:"source_sha256"`
	WaveCount    int         `json:"wave_count"`
	StepCount    int         `json:"step_count"`
	Params       []ParamSpec `json:"params,omitempty"`
	Steps        []Step      `json:"steps,omitempty"`
	CompileError string      `json:"compile_error,omitempty"`
}

type DispatchRequest struct {
	Mode        string            `json:"mode"`
	Environment string            `json:"environment,omitempty"`
	Source      string            `json:"source,omitempty"`
	SaveAs      string            `json:"save_as,omitempty"`
	Params      map[string]string `json:"params,omitempty"`
	TargetNodes []string          `json:"target_nodes,omitempty"`
	FromNodes   []string          `json:"from_nodes,omitempty"`
	NoCache     bool              `json:"no_cache,omitempty"`
}

type DiagnosticSummary struct {
	Code     string `json:"code,omitempty"`
	Severity string `json:"severity"`
	Line     uint32 `json:"line,omitempty"`
	Col      uint32 `json:"col,omitempty"`
	Message  string `json:"message"`
	Hint     string `json:"hint,omitempty"`
}

type CheckResponse struct {
	OK          bool                `json:"ok"`
	Pipeline    string              `json:"pipeline,omitempty"`
	PlanHash    string              `json:"plan_hash,omitempty"`
	WaveCount   int                 `json:"wave_count,omitempty"`
	StepCount   int                 `json:"step_count,omitempty"`
	Waves       [][]string          `json:"waves,omitempty"`
	Params      []ParamSpec         `json:"params,omitempty"`
	Diagnostics []DiagnosticSummary `json:"diagnostics,omitempty"`
	Error       string              `json:"error,omitempty"`
}

type LaunchResponse struct {
	RunID       string `json:"run_id"`
	Environment string `json:"environment"`
	Pipeline    string `json:"pipeline"`
	PlanHash    string `json:"plan_hash"`
}

type Overview struct {
	Workspace     string           `json:"workspace"`
	Metrics       FleetMetrics     `json:"metrics"`
	Trend         []TrendPoint     `json:"trend,omitempty"`
	Attention     []AttentionItem  `json:"attention,omitempty"`
	Pipelines     []PipelineMetric `json:"pipelines,omitempty"`
	StepRollups   []StepKindMetric `json:"step_rollups,omitempty"`
	Runs          []RunSummary     `json:"runs,omitempty"`
	WorkflowCount int              `json:"workflow_count"`
	ActiveRuns    int              `json:"active_runs"`
}

func (e Environment) Find(id string) (Run, bool) {
	for _, r := range e.Runs {
		if id == r.ID {
			return r, true
		}
	}
	return Run{}, false
}

func (e Environment) CanStart() bool {
	return e.Online && !e.Busy && !e.Drained && e.Pending == "" && e.Plan != ""
}

func (e Environment) Actions(r Run) []string {
	if !e.Online || e.Pending != "" {
		return nil
	}
	if r.Status == "running" && e.Busy {
		return []string{"cancel"}
	}
	if e.Busy {
		return nil
	}
	switch r.Status {
	case "running":
		if r.Recoverable == "crashed_pid" {
			return []string{"resume"}
		}
		return nil
	case "waiting":
		if r.Wait == "approve" && r.Decision == "" {
			return []string{"approve", "reject"}
		}
		if r.Wait == "signal" && r.Decision == "" {
			return []string{"signal"}
		}
		if r.Live {
			return nil
		}
	case "domain_failed", "infra_error":
		if r.Decision == "rejected" {
			return nil
		}
	default:
		return nil
	}
	return []string{"resume"}
}

// Validate checks the exact plan and journal revision the caller saw. A
// delayed decision must never apply to the next approval in the same run.
func (e Environment) Validate(c Command) error {
	if c.Environment != e.ID || e.Plan == "" || c.Plan != e.Plan || e.Pending != "" {
		return errors.New("environment or plan changed")
	}
	if c.RunID == "" && c.Revision == "" && c.Node == "" {
		if c.Action == "start" && e.CanStart() {
			return nil
		}
		if c.Action == "drain" && !e.Drained || c.Action == "enable" && e.Drained {
			return nil
		}
	} else if r, ok := e.Find(c.RunID); ok && c.Revision == r.Revision && c.Node == r.Node && slices.Contains(e.Actions(r), c.Action) {
		return nil
	}
	return errors.New("action unavailable for this revision")
}
