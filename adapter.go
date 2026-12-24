package eusocia

import "encoding/json"

// AdapterVersion is the BYO out-of-process runtime adapter ABI version.
const AdapterVersion = "eusocia.adapter/v1"

// Adapter message types for the NDJSON stdio protocol: prepare, invoke,
// event, result.
const (
	AdapterMessagePrepare = "prepare"
	AdapterMessageInvoke  = "invoke"
	AdapterMessageEvent   = "event"
	AdapterMessageResult  = "result"
)

// Adapter result statuses.
const (
	AdapterStatusOK           = "ok"
	AdapterStatusDomainFailed = "domain_failed"
	AdapterStatusInfraError   = "infra_error"
)

// AdapterManifest is a static adapter.schema.json manifest describing the
// kinds an out-of-process adapter implements. Installing an adapter never
// changes the Eusocia grammar.
type AdapterManifest struct {
	Version        string                `json:"version"`
	Name           string                `json:"name"`
	Dialect        string                `json:"dialect"`
	DialectVersion string                `json:"dialect_version"`
	Description    string                `json:"description,omitempty"`
	Kinds          []AdapterKindManifest `json:"kinds,omitempty"`
	Capabilities   Capabilities          `json:"capabilities"`
}

// AdapterKindManifest describes one kind implemented by an adapter.
type AdapterKindManifest struct {
	Name          string                         `json:"name"`
	Description   string                         `json:"description,omitempty"`
	RequiresLabel bool                           `json:"requires_label"`
	Attributes    map[string]AdapterAttrManifest `json:"attributes,omitempty"`
	Inputs        []AdapterPortManifest          `json:"inputs,omitempty"`
	Outputs       []AdapterPortManifest          `json:"outputs,omitempty"`
	Effects       []Effect                       `json:"effects,omitempty"`
}

// AdapterAttrManifest describes one adapter kind attribute. Type is the
// textual type name from the adapter schema.
type AdapterAttrManifest struct {
	Type        string `json:"type"`
	Required    bool   `json:"required"`
	Description string `json:"description,omitempty"`
	Deprecated  string `json:"deprecated,omitempty"`
}

// AdapterPortManifest describes one adapter kind port.
type AdapterPortManifest struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
}

// AdapterLockfile pins adapter commands by digest (eusocia.adapters.lock),
// so execution uses exactly the verified adapter binaries.
type AdapterLockfile struct {
	Version  string             `json:"version"`
	Adapters []AdapterLockEntry `json:"adapters,omitempty"`
}

// AdapterLockEntry pins one adapter command.
type AdapterLockEntry struct {
	Name    string   `json:"name"`
	Dialect string   `json:"dialect"`
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
	Schema  string   `json:"schema,omitempty"`
	SHA256  string   `json:"sha256"`
	Sandbox string   `json:"sandbox,omitempty"`
}

// MessageEnvelope is one NDJSON protocol message. Exactly one payload
// field is normally set and Type says which; Payload may carry a raw
// provider-specific message.
type MessageEnvelope struct {
	Type    string                 `json:"type"`
	ID      string                 `json:"id,omitempty"`
	Prepare *AdapterPrepareRequest `json:"prepare,omitempty"`
	Invoke  *AdapterInvokeRequest  `json:"invoke,omitempty"`
	Event   *AdapterEvent          `json:"event,omitempty"`
	Result  *AdapterResult         `json:"result,omitempty"`
	Error   string                 `json:"error,omitempty"`
	Payload json.RawMessage        `json:"payload,omitempty"`
}

// AdapterEnvelope is an alias for MessageEnvelope.
type AdapterEnvelope = MessageEnvelope

// AdapterPrepareRequest asks an adapter to report readiness. Version is
// the ABI version the host requires (see AdapterVersion).
type AdapterPrepareRequest struct {
	Version string `json:"version,omitempty"`
}

// AdapterPrepareResponse reports adapter readiness after prepare.
type AdapterPrepareResponse struct {
	Ready          bool   `json:"ready"`
	RuntimeVersion string `json:"runtime_version,omitempty"`
	Error          string `json:"error,omitempty"`
}

// AdapterInvokeRequest asks an adapter to execute one node. Secrets are
// passed only for this invocation over the local channel, never stored in
// the IR or in a Plan.
type AdapterInvokeRequest struct {
	NodeID           string            `json:"node_id"`
	Kind             string            `json:"kind"`
	Config           map[string]Value  `json:"config,omitempty"`
	Artifacts        map[string]string `json:"artifacts,omitempty"`
	Secrets          map[string]string `json:"secrets,omitempty"`
	WorkspaceDir     string            `json:"workspace_dir,omitempty"`
	CapabilitySocket string            `json:"capability_socket,omitempty"`
	TimeoutMS        int64             `json:"timeout_ms,omitempty"`

	// IdempotencyKey stays the same when the step is retried or run again
	// after a crash.
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

// AdapterEvent is a progress/log event streamed during an invoke.
// Progress is a fraction in [0,1] when the adapter can report it, and
// CostMicrosUSD is exact micro-USD spent so far.
type AdapterEvent struct {
	Type          string  `json:"type"`
	Level         string  `json:"level"`
	Message       string  `json:"message"`
	Progress      float64 `json:"progress,omitempty"`
	CostMicrosUSD int64   `json:"cost_micros_usd,omitempty"`
}

// AdapterResult is the terminal message of an invoke. Status is one of
// AdapterStatusOK, AdapterStatusDomainFailed, or AdapterStatusInfraError:
// a domain failure is the program's outcome, an infra error is the
// adapter/runtime's failure.
type AdapterResult struct {
	Status          string            `json:"status"`
	Outputs         map[string]Value  `json:"outputs,omitempty"`
	EvidenceDigests map[string]string `json:"evidence_digests,omitempty"`
	Error           string            `json:"error,omitempty"`
	CostMicrosUSD   int64             `json:"cost_micros_usd,omitempty"`
}
