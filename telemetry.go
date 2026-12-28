package eusocia

import "time"

// LifecycleStatus is the lifecycle state of a pipeline configuration.
type LifecycleStatus string

// Lifecycle statuses.
const (
	LifecycleActive     LifecycleStatus = "active"
	LifecycleDeprecated LifecycleStatus = "deprecated"
	LifecycleSunset     LifecycleStatus = "sunset"
)

// Lifecycle status aliases.
const (
	LifecycleStatusActive     = LifecycleActive
	LifecycleStatusDeprecated = LifecycleDeprecated
	LifecycleStatusSunset     = LifecycleSunset
)

// ArchiveSourceMode selects how source text is preserved in a SunsetRecord.
type ArchiveSourceMode string

// Archive source modes.
const (
	ArchiveHash       ArchiveSourceMode = "hash"
	ArchiveCompressed ArchiveSourceMode = "compressed"
	ArchiveFull       ArchiveSourceMode = "full"
)

// ArchiveSourceHash is an alias for ArchiveHash.
const ArchiveSourceHash = ArchiveHash

// ArchiveSourceCompressed is an alias for ArchiveCompressed.
const ArchiveSourceCompressed = ArchiveCompressed

// ArchiveSourceFull is an alias for ArchiveFull.
const ArchiveSourceFull = ArchiveFull

// RetentionPolicy controls how long detailed run records are kept before
// they are folded into rollups, and how source is archived at sunset.
type RetentionPolicy struct {
	KeepDetailedRuns int               `json:"keep_detailed_runs"`
	KeepDetailedFor  time.Duration     `json:"keep_detailed_for"`
	RollupBy         string            `json:"rollup_by"`
	ArchiveSource    ArchiveSourceMode `json:"archive_source"`
}

// LifecycleConfig is the first-class lifecycle/retention configuration of
// a pipeline.
type LifecycleConfig struct {
	Version     string           `json:"version"`
	Status      LifecycleStatus  `json:"status"`
	SunsetAfter *time.Duration   `json:"sunset_after,omitempty"`
	SunsetAt    string           `json:"sunset_at,omitempty"`
	ReplacedBy  string           `json:"replaced_by,omitempty"`
	Reason      string           `json:"reason,omitempty"`
	Retention   *RetentionPolicy `json:"retention,omitempty"`
}

// TelemetryConfig is the first-class telemetry configuration of a pipeline.
type TelemetryConfig struct {
	CaptureEnvironment bool              `json:"capture_environment"`
	CaptureStepTimings bool              `json:"capture_step_timings"`
	CaptureCosts       bool              `json:"capture_costs"`
	SlowStepWarn       *time.Duration    `json:"slow_step_warn,omitempty"`
	Tags               map[string]string `json:"tags,omitempty"`
}

// EnvironmentSnapshot is a sanitized snapshot of the run environment. Its
// Fingerprint identifies the environment class without identifying a host.
type EnvironmentSnapshot struct {
	Target            string            `json:"target"`
	HostClass         string            `json:"host_class"`
	OS                string            `json:"os"`
	Arch              string            `json:"arch"`
	CPUCount          int               `json:"cpu_count"`
	GitCommit         string            `json:"git_commit,omitempty"`
	GitBranch         string            `json:"git_branch,omitempty"`
	GitDirty          bool              `json:"git_dirty"`
	EusociaVersion    string            `json:"eusocia_version"`
	AdapterVersions   map[string]string `json:"adapter_versions,omitempty"`
	EnvironmentDigest string            `json:"environment_digest,omitempty"`
	CellImageDigest   string            `json:"cell_image_digest,omitempty"`
	WorkspaceDigest   string            `json:"workspace_digest,omitempty"`
	Fingerprint       string            `json:"fingerprint"`
}

// StepDiagnostic is the recorded outcome of a single step attempt.
type StepDiagnostic struct {
	NodeID          string   `json:"node_id"`
	InstanceID      string   `json:"instance_id,omitempty"` // set when the node runs once per item, round or region retry
	Kind            string   `json:"kind"`
	RegionID        string   `json:"region_id,omitempty"`
	Model           string   `json:"model,omitempty"`
	WorkerID        string   `json:"worker_id,omitempty"`
	ClaimedLOC      int      `json:"claimed_loc,omitempty"`
	ClaimedFiles    int      `json:"claimed_files,omitempty"`
	Attempt         int      `json:"attempt"`
	Status          string   `json:"status"`
	StartedAt       string   `json:"started_at"`
	FinishedAt      string   `json:"finished_at"`
	DurationMS      int64    `json:"duration_ms"`
	QueueMS         int64    `json:"queue_ms"`
	CacheHit        bool     `json:"cache_hit"`
	CostMicrosUSD   int64    `json:"cost_micros_usd"`
	Adapter         string   `json:"adapter,omitempty"`
	SlowWarning     bool     `json:"slow_warning"`
	Error           string   `json:"error,omitempty"`
	EvidenceDigests []string `json:"evidence_digests,omitempty"`
}

// RunDiagnostic is one recorded pipeline run. RunNumber is monotonic per
// pipeline and costs are exact micro-USD.
type RunDiagnostic struct {
	RunID              string              `json:"run_id"`
	RunNumber          uint64              `json:"run_number"`
	PipelineID         string              `json:"pipeline_id"`
	SourcePath         string              `json:"source_path"`
	SourceDigest       string              `json:"source_digest"`
	SemanticPlanHash   string              `json:"semantic_plan_hash"`
	BindingHash        string              `json:"binding_hash,omitempty"`
	WorkspaceDigest    string              `json:"workspace_digest,omitempty"`
	EnvironmentDigest  string              `json:"environment_digest,omitempty"`
	ConfigVersion      string              `json:"config_version"`
	LifecycleStatus    LifecycleStatus     `json:"lifecycle_status"`
	Environment        EnvironmentSnapshot `json:"environment"`
	StartedAt          string              `json:"started_at"`
	FinishedAt         string              `json:"finished_at"`
	TotalDurationMS    int64               `json:"total_duration_ms"`
	QueueDurationMS    int64               `json:"queue_duration_ms"`
	Status             string              `json:"status"`
	TotalCostMicrosUSD int64               `json:"total_cost_micros_usd"`
	Steps              []StepDiagnostic    `json:"steps,omitempty"`
	Tags               map[string]string   `json:"tags,omitempty"`
}

// DurationStats summarizes durations in milliseconds. MeanMS is the only
// floating-point field; all other statistics are exact integers.
type DurationStats struct {
	MinMS  int64   `json:"min_ms"`
	MeanMS float64 `json:"mean_ms"`
	P50MS  int64   `json:"p50_ms"`
	P95MS  int64   `json:"p95_ms"`
	P99MS  int64   `json:"p99_ms"`
	MaxMS  int64   `json:"max_ms"`
	SumMS  int64   `json:"sum_ms"`
}

// StepRollup aggregates diagnostics for one step kind.
type StepRollup struct {
	Kind          string        `json:"kind"`
	Count         int           `json:"count"`
	PassCount     int           `json:"pass_count"`
	FailCount     int           `json:"fail_count"`
	Duration      DurationStats `json:"duration"`
	CostMicrosUSD int64         `json:"cost_micros_usd"`
}

// RollupSummary is a compacted bucket of runs sharing a semantic plan
// hash, configuration version, and environment fingerprint.
type RollupSummary struct {
	PipelineID         string                `json:"pipeline_id"`
	SemanticPlanHash   string                `json:"semantic_plan_hash"`
	ConfigVersion      string                `json:"config_version"`
	EnvFingerprint     string                `json:"env_fingerprint"`
	Environment        EnvironmentSnapshot   `json:"environment"`
	RunCount           int                   `json:"run_count"`
	SuccessCount       int                   `json:"success_count"`
	DomainFailCount    int                   `json:"domain_fail_count"`
	InfraFailCount     int                   `json:"infra_fail_count"`
	CanceledCount      int                   `json:"canceled_count"`
	FirstRunAt         string                `json:"first_run_at"`
	LastRunAt          string                `json:"last_run_at"`
	TotalDuration      DurationStats         `json:"total_duration"`
	TotalCostMicrosUSD int64                 `json:"total_cost_micros_usd"`
	Steps              map[string]StepRollup `json:"steps,omitempty"`
	FoldedRunIDsDigest string                `json:"folded_run_ids_digest"`
}

// SunsetRecord is the queryable tombstone left when a configuration is
// retired, preserving its rollup history and (per ArchiveMode) its source.
type SunsetRecord struct {
	PipelineID       string            `json:"pipeline_id"`
	SourcePath       string            `json:"source_path"`
	ConfigVersion    string            `json:"config_version"`
	SourceDigest     string            `json:"source_digest"`
	SemanticPlanHash string            `json:"semantic_plan_hash"`
	SunsetAt         string            `json:"sunset_at"`
	Reason           string            `json:"reason"`
	ReplacedBy       string            `json:"replaced_by,omitempty"`
	ArchiveMode      ArchiveSourceMode `json:"archive_mode"`
	SourceGzipBase64 string            `json:"source_gzip_base64,omitempty"`
	SourceText       string            `json:"source_text,omitempty"`
	TotalRuns        int               `json:"total_runs"`
	Rollups          []RollupSummary   `json:"rollups,omitempty"`
}
