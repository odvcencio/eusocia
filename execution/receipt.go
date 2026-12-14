package execution

// StepReceipt records exact provenance for one executed or cache-reused node.
type StepReceipt struct {
	RunID             string `json:"run_id"`
	NodeID            string `json:"node_id"`
	InstanceID        string `json:"instance_id,omitempty"`
	Attempt           uint32 `json:"attempt"`
	SemanticPlanHash  string `json:"semantic_plan_hash,omitempty"`
	BindingHash       string `json:"binding_hash,omitempty"`
	WorkspaceDigest   string `json:"workspace_digest,omitempty"`
	EnvironmentDigest string `json:"environment_digest,omitempty"`
	EffectivePolicy   string `json:"effective_policy,omitempty"`
	StepKey           string `json:"step_key,omitempty"`
	Status            string `json:"status"`
	ExitCode          int    `json:"exit_code,omitempty"`
	DurationNS        int64  `json:"duration_ns"`
	OutputDigest      string `json:"output_digest,omitempty"`
	PatchDigest       string `json:"patch_digest,omitempty"`
	LogDigest         string `json:"log_digest,omitempty"`
	CacheHit          bool   `json:"cache_hit,omitempty"`
	ReusedFrom        string `json:"reused_from,omitempty"`
}
