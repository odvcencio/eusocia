package eusocia

import (
	"context"
	"io"
	"time"
)

// CellTier identifies the requested or achieved isolation boundary for a Cell.
type CellTier uint8

const (
	// CellTierWorkspace provides an isolated copy-on-write workspace and
	// controlled environment (Tier 0).
	CellTierWorkspace CellTier = iota
	// CellTierHardened adds OS kernel namespace, seccomp, network, and resource
	// enforcement (Tier 1).
	CellTierHardened
	// CellTierDedicatedVM allocates a dedicated guest VM boundary (Tier 2).
	CellTierDedicatedVM
)

// CellCacheMode selects how toolchain/build caches attach to a Cell.
type CellCacheMode string

const (
	CellCachePrivate   CellCacheMode = "private"
	CellCacheShared    CellCacheMode = "shared"
	CellCacheSnapshot  CellCacheMode = "snapshot"
	CellCacheExclusive CellCacheMode = "exclusive"
	CellCacheReadOnly  CellCacheMode = "readonly"
)

// CellCapabilities describes what a CellRuntime honestly enforces on the host.
type CellCapabilities struct {
	HostOS            string `json:"host_os"`
	ExecutionOS       string `json:"execution_os"`
	ExecutionArch     string `json:"execution_arch"`
	PrivateWorkspace  bool   `json:"private_workspace"`
	CopyOnWrite       bool   `json:"copy_on_write"`
	ReadOnlyRoot      bool   `json:"read_only_root"`
	ProcessIsolation  bool   `json:"process_isolation"`
	NetworkIsolation  bool   `json:"network_isolation"`
	Seccomp           bool   `json:"seccomp"`
	Landlock          bool   `json:"landlock"`
	MemoryLimit       bool   `json:"memory_limit"`
	CPUQuota          bool   `json:"cpu_quota"`
	PIDLimit          bool   `json:"pid_limit"`
	GuestKernel       bool   `json:"guest_kernel"`
	DedicatedGuest    bool   `json:"dedicated_guest"`
	Backend           string `json:"backend"`
	MaxTier           uint8  `json:"max_tier"`
	TrustBoundary     string `json:"trust_boundary,omitempty"`
	MultiTenantSafe   bool   `json:"multi_tenant_safe"`
	Hypervisor        string `json:"hypervisor,omitempty"`
	UnavailableReason string `json:"unavailable_reason,omitempty"`
}

// CellLimits bounds Cell CPU, memory, process count, and wall clock.
type CellLimits struct {
	MemoryBytes int64         `json:"memory_bytes,omitempty"`
	CPUMillis   int64         `json:"cpu_millis,omitempty"`
	MaxPIDs     int64         `json:"max_pids,omitempty"`
	Timeout     time.Duration `json:"timeout,omitempty"`
}

// CellNetworkPolicy controls outbound connectivity inside a Cell.
type CellNetworkPolicy struct {
	Mode          string   `json:"mode,omitempty"`
	Allowlist     []string `json:"allowlist,omitempty"`
	Gateway       string   `json:"gateway,omitempty"`
	GatewaySocket string   `json:"gateway_socket,omitempty"`
}

// CellCacheMount attaches a named build/package cache into a Cell.
type CellCacheMount struct {
	Name      string        `json:"name"`
	Target    string        `json:"target"`
	Namespace string        `json:"namespace,omitempty"`
	Mode      CellCacheMode `json:"mode,omitempty"`
}

// CellSecretRef declares an authorized secret reference passed to a Cell.
type CellSecretRef struct {
	Provider string `json:"provider,omitempty"`
	Name     string `json:"name"`
	Target   string `json:"target,omitempty"`
}

// CellArtifactMount declares a zero-copy read-only (or staged) large artifact
// mount attached into a Cell before command execution.
type CellArtifactMount struct {
	Name     string `json:"name,omitempty"`
	Source   string `json:"source"`
	Target   string `json:"target,omitempty"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

// CellSpec describes a requested Cell execution environment.
type CellSpec struct {
	Image       string              `json:"image,omitempty"`
	Toolchain   string              `json:"toolchain,omitempty"`
	Platform    string              `json:"platform,omitempty"`
	Workspace   string              `json:"workspace,omitempty"`
	MinimumTier CellTier            `json:"minimum_tier"`
	Network     CellNetworkPolicy   `json:"network,omitempty"`
	Limits      CellLimits          `json:"limits,omitempty"`
	Caches      []CellCacheMount    `json:"caches,omitempty"`
	Artifacts   []CellArtifactMount `json:"artifacts,omitempty"`
	Secrets     []CellSecretRef     `json:"secrets,omitempty"`
}

// CellResolved is a pinned toolchain and policy resolution produced by Resolve.
type CellResolved struct {
	ImageDigest     string   `json:"image_digest"`
	RootTree        string   `json:"root_tree,omitempty"`
	PolicyDigest    string   `json:"policy_digest,omitempty"`
	RuntimeIdentity string   `json:"runtime_identity,omitempty"`
	Platform        string   `json:"platform,omitempty"`
	Spec            CellSpec `json:"spec"`
}

// CellCommand describes one process invocation inside an instantiated Cell.
type CellCommand struct {
	Argv    []string          `json:"argv,omitempty"`
	Command string            `json:"command,omitempty"`
	Dir     string            `json:"dir,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Timeout time.Duration     `json:"timeout,omitempty"`
}

// CellStreams attaches stdio streams to CellInstance.Exec.
type CellStreams struct {
	Stdin  io.Reader `json:"-"`
	Stdout io.Writer `json:"-"`
	Stderr io.Writer `json:"-"`
}

// CellExit captures workload termination and resource telemetry.
type CellExit struct {
	Code       int           `json:"code"`
	Signal     string        `json:"signal,omitempty"`
	Reason     string        `json:"reason,omitempty"`
	Duration   time.Duration `json:"duration,omitempty"`
	CPUTime    time.Duration `json:"cpu_time,omitempty"`
	PeakMemory int64         `json:"peak_memory,omitempty"`
}

// CellChangeKind identifies one workspace delta operation.
type CellChangeKind string

const (
	CellChangeCreate CellChangeKind = "create"
	CellChangeModify CellChangeKind = "modify"
	CellChangeDelete CellChangeKind = "delete"
	CellChangeMode   CellChangeKind = "mode"
)

// CellChange records one file modification inside a Cell workspace.
type CellChange struct {
	Path       string         `json:"path"`
	Before     string         `json:"before,omitempty"`
	After      string         `json:"after,omitempty"`
	BeforeMode uint32         `json:"before_mode,omitempty"`
	AfterMode  uint32         `json:"after_mode,omitempty"`
	Kind       CellChangeKind `json:"kind"`
}

// CellPatch is a canonical workspace delta relative to BaseTree.
type CellPatch struct {
	BaseTree   string       `json:"base_tree"`
	ResultTree string       `json:"result_tree"`
	Changes    []CellChange `json:"changes,omitempty"`
	Digest     string       `json:"digest,omitempty"`
}

// CellInstance is a live disposable execution workspace.
type CellInstance interface {
	ID() string
	Effective() CellCapabilities
	Exec(ctx context.Context, cmd CellCommand, streams CellStreams) (CellExit, error)
	Snapshot(ctx context.Context) (string, error)
	Diff(ctx context.Context, baseTree string) (CellPatch, error)
	Destroy(ctx context.Context) error
}

// CellBrancher optionally creates an instance branched from a live Cell.
type CellBrancher interface {
	Branch(ctx context.Context) (CellInstance, error)
}

// CellRuntime is the pluggable SPI implemented by micro-container runtimes
// such as Cells.
type CellRuntime interface {
	Probe(ctx context.Context) (CellCapabilities, error)
	Resolve(ctx context.Context, spec CellSpec) (CellResolved, error)
	Instantiate(ctx context.Context, resolved CellResolved, workspaceTree string) (CellInstance, error)
}
