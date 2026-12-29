package stdio

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/internal/stepenv"
)

// Runner executes one pinned adapter binary per Run over NDJSON stdio.
//
// Verification is strict by default: when Entry.SHA256 is set it is
// always verified against the binary on disk before anything is spawned,
// and an empty Entry.SHA256 is an error. SkipVerify/AllowUnverified
// bypass verification entirely (intended for tests, which should
// normally instead pin the real hash of e.g. the test binary);
// AllowMissingSHA256 permits an empty pin but still verifies a present
// one. Runner is safe for concurrent Runs except that RuntimeVersion
// reports the most recently completed prepare.
type Runner struct {
	Entry eusocia.AdapterLockEntry

	// OnEvent, when set, receives every streamed AdapterEvent.
	OnEvent func(eusocia.AdapterEvent)

	// Env holds extra environment entries ("KEY=value") for the adapter
	// process, added to the inherited ones. Variables that hold
	// secrets are not inherited.
	Env []string

	// Dir is the adapter process working directory (empty = inherit).
	Dir string

	// Stderr, when set, is the adapter process stderr. When nil the
	// process stderr goes to the null device so adapter noise can never
	// corrupt the NDJSON stdout protocol.
	Stderr io.Writer

	// Timeout bounds a whole Run when AdapterInvokeRequest.TimeoutMS
	// does not. The caller's ctx always applies as well.
	Timeout time.Duration

	// SkipVerify disables SHA-256 verification entirely.
	SkipVerify bool

	// AllowUnverified is an alias for SkipVerify (explicit test bypass).
	AllowUnverified bool

	// AllowVerified is a further alias for SkipVerify for callers that
	// have verified the binary out of band.
	AllowVerified bool

	// AllowMissingSHA256 permits an empty pinned SHA-256 (a present one
	// is still verified). It does not bypass a mismatched pin.
	AllowMissingSHA256 bool

	mu             sync.Mutex
	runtimeVersion string
}

// RunnerOption configures a Runner built by NewRunner.
type RunnerOption func(*Runner)

// WithOnEvent sets the streamed-event callback.
func WithOnEvent(fn func(eusocia.AdapterEvent)) RunnerOption {
	return func(r *Runner) { r.OnEvent = fn }
}

// WithEnv appends extra environment entries for the adapter process.
func WithEnv(env ...string) RunnerOption {
	return func(r *Runner) { r.Env = append(r.Env, env...) }
}

// WithStderr sets the adapter process stderr.
func WithStderr(w io.Writer) RunnerOption {
	return func(r *Runner) { r.Stderr = w }
}

// WithTimeout bounds each Run when the request sets no timeout.
func WithTimeout(d time.Duration) RunnerOption {
	return func(r *Runner) { r.Timeout = d }
}

// WithSkipVerify disables SHA-256 verification entirely.
func WithSkipVerify(skip ...bool) RunnerOption {
	return func(r *Runner) { r.SkipVerify = optValue(skip, true) }
}

// WithAllowUnverified is an alias for WithSkipVerify: an explicit test
// bypass for SHA-256 verification.
func WithAllowUnverified(allow ...bool) RunnerOption {
	return func(r *Runner) { r.AllowUnverified = optValue(allow, true) }
}

// WithAllowVerified is an alias for WithSkipVerify.
func WithAllowVerified(allow ...bool) RunnerOption {
	return func(r *Runner) { r.AllowVerified = optValue(allow, true) }
}

// WithAllowMissingSHA256 permits an empty pinned SHA-256.
func WithAllowMissingSHA256(allow ...bool) RunnerOption {
	return func(r *Runner) { r.AllowMissingSHA256 = optValue(allow, true) }
}

func optValue(v []bool, def bool) bool {
	if len(v) == 0 {
		return def
	}
	return v[0]
}

// NewRunner builds a Runner for entry, applying opts in order.
func NewRunner(entry eusocia.AdapterLockEntry, opts ...RunnerOption) *Runner {
	r := &Runner{Entry: entry}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	return r
}

// RuntimeVersion returns the runtime version reported by the most
// recent successful prepare, or "" if none has completed.
func (r *Runner) RuntimeVersion() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runtimeVersion
}

func (r *Runner) setRuntimeVersion(v string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runtimeVersion = v
}

// RunAdapter is a convenience for a one-shot Runner without options
// beyond the event callback.
func RunAdapter(ctx context.Context, entry eusocia.AdapterLockEntry, req eusocia.AdapterInvokeRequest, onEvent func(eusocia.AdapterEvent)) (eusocia.AdapterResult, eusocia.StepDiagnostic, error) {
	return NewRunner(entry, WithOnEvent(onEvent)).Run(ctx, req)
}

// Invoke is an alias for Run; it uses Runner.OnEvent.
func (r *Runner) Invoke(ctx context.Context, req eusocia.AdapterInvokeRequest) (eusocia.AdapterResult, eusocia.StepDiagnostic, error) {
	return r.Run(ctx, req)
}

// Execute is an alias for Run; it uses Runner.OnEvent.
func (r *Runner) Execute(ctx context.Context, req eusocia.AdapterInvokeRequest) (eusocia.AdapterResult, eusocia.StepDiagnostic, error) {
	return r.Run(ctx, req)
}

// RunWithEventHandler runs req, streaming events to onEvent (falling
// back to Runner.OnEvent when onEvent is nil).
func (r *Runner) RunWithEventHandler(ctx context.Context, req eusocia.AdapterInvokeRequest, onEvent func(eusocia.AdapterEvent)) (eusocia.AdapterResult, eusocia.StepDiagnostic, error) {
	if onEvent == nil && r != nil {
		onEvent = r.OnEvent
	}
	return r.run(ctx, req, onEvent)
}

// Run spawns the pinned adapter, performs the prepare handshake, sends
// one invoke request, streams events to Runner.OnEvent, and returns the
// terminal AdapterResult together with a fully populated
// StepDiagnostic.
//
// Status/error contract:
//   - ok and domain_failed results return err == nil (a domain failure
//     is the program's outcome, not a Go error);
//   - infra_error results, EOF, malformed NDJSON, prepare failures,
//     verification failures, and context cancellation/timeout return a
//     non-nil err, a result with Status infra_error, and a diagnostic
//     with Status infra_error. Context errors wrap ctx.Err() so
//     errors.Is(err, context.DeadlineExceeded) holds.
func (r *Runner) Run(ctx context.Context, req eusocia.AdapterInvokeRequest) (eusocia.AdapterResult, eusocia.StepDiagnostic, error) {
	var onEvent func(eusocia.AdapterEvent)
	if r != nil {
		onEvent = r.OnEvent
	}
	return r.run(ctx, req, onEvent)
}

func (r *Runner) run(ctx context.Context, req eusocia.AdapterInvokeRequest, onEvent func(eusocia.AdapterEvent)) (eusocia.AdapterResult, eusocia.StepDiagnostic, error) {
	runner := r
	if runner == nil {
		runner = &Runner{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	entry := runner.Entry
	adapterName := adapterDisplayName(entry)

	start := time.Now()
	diag := eusocia.StepDiagnostic{
		NodeID:    req.NodeID,
		Kind:      req.Kind,
		Attempt:   1,
		StartedAt: formatTime(start),
		Adapter:   adapterName,
	}
	finish := func(res eusocia.AdapterResult, err error) (eusocia.AdapterResult, eusocia.StepDiagnostic, error) {
		finished := time.Now()
		if res.Status == "" {
			res.Status = eusocia.AdapterStatusInfraError
		}
		diag.Status = res.Status
		diag.FinishedAt = formatTime(finished)
		diag.DurationMS = finished.Sub(start).Milliseconds()
		if diag.DurationMS < 0 {
			diag.DurationMS = 0
		}
		diag.CostMicrosUSD = res.CostMicrosUSD
		diag.EvidenceDigests = sortedEvidenceDigests(res.EvidenceDigests)
		return res, diag, err
	}
	infra := func(err error) (eusocia.AdapterResult, eusocia.StepDiagnostic, error) {
		res := eusocia.AdapterResult{Status: eusocia.AdapterStatusInfraError, Error: err.Error()}
		return finish(res, err)
	}

	if strings.TrimSpace(entry.Command) == "" {
		return infra(fmt.Errorf("eusocia stdio: run adapter %q: empty command", adapterName))
	}

	resolvedCmd := strings.TrimSpace(entry.Command)
	if !strings.Contains(resolvedCmd, "/") {
		if p, lerr := exec.LookPath(resolvedCmd); lerr == nil {
			resolvedCmd = p
		}
	} else if abs, aerr := filepath.Abs(resolvedCmd); aerr == nil {
		resolvedCmd = abs
	}
	pinnedEntry := entry
	pinnedEntry.Command = resolvedCmd

	// Step 0 (strict by default): verify the pinned binary before
	// spawning anything.
	if !runner.SkipVerify && !runner.AllowUnverified && !runner.AllowVerified {
		if normalizeSHA256(pinnedEntry.SHA256) == "" {
			if !runner.AllowMissingSHA256 {
				return finish(eusocia.AdapterResult{
					Status: eusocia.AdapterStatusInfraError,
					Error:  fmt.Sprintf("missing sha256 for adapter %q", adapterName),
				}, fmt.Errorf("eusocia stdio: run adapter %q: %w", adapterName, ErrEmptySHA256))
			}
		} else if err := VerifyEntrySHA256(pinnedEntry); err != nil {
			return finish(eusocia.AdapterResult{
				Status: eusocia.AdapterStatusInfraError,
				Error:  err.Error(),
			}, err)
		}
	}

	if err := ctx.Err(); err != nil {
		return infra(fmt.Errorf("eusocia stdio: run adapter %q: %w", adapterName, err))
	}

	timeout := runner.Timeout
	if req.TimeoutMS > 0 {
		timeout = time.Duration(req.TimeoutMS) * time.Millisecond
	}
	runCtx := ctx
	cancel := context.CancelFunc(func() {})
	if timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()

	ctxErr := func() error { return runCtx.Err() }
	infraCtx := func(err error) (eusocia.AdapterResult, eusocia.StepDiagnostic, error) {
		cerr := ctxErr()
		if cerr == nil {
			cerr = err
		}
		wrapped := fmt.Errorf("eusocia stdio: run adapter %q: %w", adapterName, cerr)
		return infra(wrapped)
	}

	cmd := exec.CommandContext(runCtx, resolvedCmd, entry.Args...)
	cmd.Dir = runner.Dir
	cmd.Env = append(stepenv.Inherited(), runner.Env...)
	release, err := stepenv.TrackWorker(cmd)
	if err != nil {
		return infra(fmt.Errorf("eusocia stdio: track adapter %q: %w", adapterName, err))
	}
	defer release()
	if runner.Stderr != nil {
		cmd.Stderr = runner.Stderr
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return infra(fmt.Errorf("eusocia stdio: run adapter %q: stdin pipe: %w", adapterName, err))
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return infra(fmt.Errorf("eusocia stdio: run adapter %q: stdout pipe: %w", adapterName, err))
	}
	if err := cmd.Start(); err != nil {
		if ctxErr() != nil {
			return infraCtx(err)
		}
		return infra(fmt.Errorf("eusocia stdio: run adapter %q: start %q: %w", adapterName, entry.Command, err))
	}

	var cleanupOnce sync.Once
	// terminate kills the process (via CommandContext cancellation)
	// and waits for it. Used on every error path.
	terminate := func() {
		cleanupOnce.Do(func() {
			cancel()
			_ = stdin.Close()
			_ = cmd.Wait()
		})
	}
	// graceful closes stdin so a well-behaved adapter exits on EOF,
	// then escalates to kill if it lingers.
	graceful := func() {
		cleanupOnce.Do(func() {
			_ = stdin.Close()
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case <-done:
			case <-runCtx.Done():
				cancel()
				<-done
			case <-time.After(2 * time.Second):
				cancel()
				<-done
			}
		})
	}

	reader := bufio.NewReader(stdout)
	enc := json.NewEncoder(stdin)
	enc.SetEscapeHTML(false)

	writeMsg := func(env eusocia.MessageEnvelope) error {
		if err := enc.Encode(env); err != nil {
			if cerr := ctxErr(); cerr != nil {
				return fmt.Errorf("eusocia stdio: run adapter %q: write %q message: %w", adapterName, env.Type, cerr)
			}
			return fmt.Errorf("eusocia stdio: run adapter %q: write %q message: %w", adapterName, env.Type, err)
		}
		return nil
	}
	readMsg := func() (eusocia.MessageEnvelope, []byte, error) {
		line, err := readLine(reader)
		if err != nil {
			if cerr := ctxErr(); cerr != nil {
				return eusocia.MessageEnvelope{}, nil, fmt.Errorf("eusocia stdio: run adapter %q: %w", adapterName, cerr)
			}
			return eusocia.MessageEnvelope{}, nil, fmt.Errorf("eusocia stdio: run adapter %q: read message: %w", adapterName, err)
		}
		env, derr := decodeEnvelope(line)
		if derr != nil {
			if cerr := ctxErr(); cerr != nil {
				return eusocia.MessageEnvelope{}, nil, fmt.Errorf("eusocia stdio: run adapter %q: %w", adapterName, cerr)
			}
			return eusocia.MessageEnvelope{}, nil, fmt.Errorf("eusocia stdio: run adapter %q: malformed NDJSON message: %w", adapterName, derr)
		}
		return env, line, nil
	}

	// Step 1: prepare handshake.
	prepareReq := eusocia.AdapterPrepareRequest{Version: eusocia.AdapterVersion}
	if err := writeMsg(eusocia.MessageEnvelope{Type: eusocia.AdapterMessagePrepare, Prepare: &prepareReq}); err != nil {
		terminate()
		return infra(err)
	}
	for {
		env, line, err := readMsg()
		if err != nil {
			terminate()
			return infra(err)
		}
		typ := envelopeType(env)
		if typ == eusocia.AdapterMessageEvent {
			ev, eerr := extractEvent(env)
			if eerr != nil {
				terminate()
				return infra(fmt.Errorf("eusocia stdio: run adapter %q: malformed event message: %w", adapterName, eerr))
			}
			if onEvent != nil {
				onEvent(ev)
			}
			continue
		}
		if typ != eusocia.AdapterMessagePrepare {
			terminate()
			if env.Error != "" {
				return infra(fmt.Errorf("eusocia stdio: run adapter %q: prepare failed: %s", adapterName, env.Error))
			}
			return infra(fmt.Errorf("eusocia stdio: run adapter %q: expected prepare response, got message type %q", adapterName, typ))
		}
		resp, perr := extractPrepareResponse(env, line)
		if perr != nil {
			terminate()
			return infra(fmt.Errorf("eusocia stdio: run adapter %q: malformed prepare response: %w", adapterName, perr))
		}
		if !resp.Ready {
			msg := resp.Error
			if msg == "" {
				msg = env.Error
			}
			if msg == "" {
				msg = "adapter reported not ready"
			}
			terminate()
			return infra(fmt.Errorf("eusocia stdio: run adapter %q: prepare failed: %s", adapterName, msg))
		}
		runner.setRuntimeVersion(resp.RuntimeVersion)
		break
	}

	// Step 2: invoke, streaming events until the terminal result.
	reqCopy := req
	if err := writeMsg(eusocia.MessageEnvelope{Type: eusocia.AdapterMessageInvoke, Invoke: &reqCopy}); err != nil {
		terminate()
		return infra(err)
	}

	var result eusocia.AdapterResult
loop:
	for {
		env, _, err := readMsg()
		if err != nil {
			terminate()
			return infra(err)
		}
		switch envelopeType(env) {
		case eusocia.AdapterMessageEvent:
			ev, eerr := extractEvent(env)
			if eerr != nil {
				terminate()
				return infra(fmt.Errorf("eusocia stdio: run adapter %q: malformed event message: %w", adapterName, eerr))
			}
			if onEvent != nil {
				onEvent(ev)
			}
		case eusocia.AdapterMessageResult:
			res, rerr := extractResult(env)
			if rerr != nil {
				terminate()
				return infra(fmt.Errorf("eusocia stdio: run adapter %q: malformed result message: %w", adapterName, rerr))
			}
			result = res
			break loop
		default:
			terminate()
			if env.Error != "" {
				return infra(fmt.Errorf("eusocia stdio: run adapter %q: adapter error: %s", adapterName, env.Error))
			}
			return infra(fmt.Errorf("eusocia stdio: run adapter %q: unexpected message type %q during invoke", adapterName, envelopeType(env)))
		}
	}

	switch result.Status {
	case eusocia.AdapterStatusOK, eusocia.AdapterStatusDomainFailed:
		graceful()
		return finish(result, nil)
	case eusocia.AdapterStatusInfraError:
		msg := result.Error
		if msg == "" {
			msg = "adapter reported infra_error"
		}
		err := fmt.Errorf("eusocia stdio: run adapter %q: infra_error: %s", adapterName, msg)
		terminate()
		return finish(result, err)
	case "":
		err := fmt.Errorf("eusocia stdio: run adapter %q: infra_error: adapter returned empty status", adapterName)
		result.Status = eusocia.AdapterStatusInfraError
		if result.Error == "" {
			result.Error = "adapter returned empty status"
		}
		terminate()
		return finish(result, err)
	default:
		orig := result.Status
		err := fmt.Errorf("eusocia stdio: run adapter %q: infra_error: unknown adapter status %q", adapterName, orig)
		result.Status = eusocia.AdapterStatusInfraError
		if result.Error == "" {
			result.Error = fmt.Sprintf("unknown adapter status %q", orig)
		}
		terminate()
		return finish(result, err)
	}
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func sortedEvidenceDigests(m map[string]string) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, m[k])
	}
	return out
}

// maxNDJSONLineBytes bounds a single NDJSON line (including its trailing
// newline when present) so an unterminated stream cannot force unbounded
// allocation while looking for '\n'.
const maxNDJSONLineBytes = 16 * 1024 * 1024

// ErrNDJSONLineTooLong reports an NDJSON line exceeding
// maxNDJSONLineBytes.
var ErrNDJSONLineTooLong = errors.New("NDJSON line too long")

func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(frag) > 0 {
			if len(line)+len(frag) > maxNDJSONLineBytes {
				return nil, fmt.Errorf("%w: exceeds %d-byte (16 MiB) limit", ErrNDJSONLineTooLong, maxNDJSONLineBytes)
			}
			line = append(line, frag...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			// Data plus EOF on the same read is a complete final
			// line; the next read observes the EOF.
			if errors.Is(err, io.EOF) {
				if len(line) > 0 {
					return line, nil
				}
				return nil, err
			}
			if len(line) > 0 {
				return line, err
			}
			return nil, err
		}
		return line, nil
	}
}

// envelopeType returns env.Type, inferring it from payload fields when
// the sender left Type empty.
func envelopeType(env eusocia.MessageEnvelope) string {
	if env.Type != "" {
		return env.Type
	}
	switch {
	case env.Prepare != nil:
		return eusocia.AdapterMessagePrepare
	case env.Invoke != nil:
		return eusocia.AdapterMessageInvoke
	case env.Event != nil:
		return eusocia.AdapterMessageEvent
	case env.Result != nil:
		return eusocia.AdapterMessageResult
	default:
		return ""
	}
}

func decodeEnvelope(line []byte) (eusocia.MessageEnvelope, error) {
	var env eusocia.MessageEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return eusocia.MessageEnvelope{}, err
	}
	return env, nil
}

// extractPrepareResponse reads an AdapterPrepareResponse from a prepare
// envelope raw line. The canonical encoding (produced by ServeStdio)
// carries it in Payload because MessageEnvelope has no dedicated field;
// flattened {"ready":...,"runtime_version":...} fields and an Error
// string are also accepted for interoperability.
func extractPrepareResponse(env eusocia.MessageEnvelope, line []byte) (eusocia.AdapterPrepareResponse, error) {
	if len(env.Payload) > 0 {
		var resp eusocia.AdapterPrepareResponse
		if err := json.Unmarshal(env.Payload, &resp); err != nil {
			return eusocia.AdapterPrepareResponse{}, err
		}
		return resp, nil
	}
	var flat struct {
		Ready          *bool  `json:"ready"`
		RuntimeVersion string `json:"runtime_version"`
	}
	if len(line) > 0 {
		if err := json.Unmarshal(line, &flat); err != nil {
			return eusocia.AdapterPrepareResponse{}, err
		}
	}
	if flat.Ready != nil {
		return eusocia.AdapterPrepareResponse{
			Ready:          *flat.Ready,
			RuntimeVersion: flat.RuntimeVersion,
			Error:          env.Error,
		}, nil
	}
	if env.Error != "" {
		return eusocia.AdapterPrepareResponse{Ready: false, Error: env.Error}, nil
	}
	if env.Result != nil {
		return eusocia.AdapterPrepareResponse{Ready: false, Error: "prepare response carried in result field"}, nil
	}
	return eusocia.AdapterPrepareResponse{}, fmt.Errorf("prepare response missing payload")
}

func extractEvent(env eusocia.MessageEnvelope) (eusocia.AdapterEvent, error) {
	if env.Event != nil {
		return *env.Event, nil
	}
	if len(env.Payload) > 0 {
		var ev eusocia.AdapterEvent
		if err := json.Unmarshal(env.Payload, &ev); err != nil {
			return eusocia.AdapterEvent{}, err
		}
		return ev, nil
	}
	return eusocia.AdapterEvent{}, fmt.Errorf("event message missing event payload")
}

func extractResult(env eusocia.MessageEnvelope) (eusocia.AdapterResult, error) {
	if env.Result != nil {
		return *env.Result, nil
	}
	if len(env.Payload) > 0 {
		var res eusocia.AdapterResult
		if err := json.Unmarshal(env.Payload, &res); err != nil {
			return eusocia.AdapterResult{}, err
		}
		return res, nil
	}
	if env.Error != "" {
		return eusocia.AdapterResult{Status: eusocia.AdapterStatusInfraError, Error: env.Error}, nil
	}
	return eusocia.AdapterResult{}, fmt.Errorf("result message missing result payload")
}
