// Package irjson implements the canonical Eusocia IR JSON target.
//
// The target lowers an eusocia.IR to a Plan holding that IR, and its
// Emitter renders the Plan as deterministic, formatted JSON. Emission
// is pure: it never executes user code and never mutates the IR, the
// Plan, or the source IR.
package irjson

import (
	"encoding/json"
	"fmt"
	"io"

	eusocia "github.com/odvcencio/eusocia"
)

// TargetID is the ID of the canonical IR JSON target.
const TargetID = "eusocia-ir-json"

var (
	_ eusocia.Target  = (*IRTarget)(nil)
	_ eusocia.Emitter = (*Emitter)(nil)
	_ eusocia.Plan    = (*Plan)(nil)
)

// IRTarget is the canonical IR JSON target. It is stateless.
type IRTarget struct{}

// NewTarget returns a new canonical IR JSON target.
func NewTarget() *IRTarget {
	return &IRTarget{}
}

// ID returns the target ID.
func (*IRTarget) ID() string {
	return TargetID
}

// Capabilities reports every capability as supported: the JSON target
// preserves the full typed IR, so no capability needs to be rejected
// statically with EUS4201.
func (*IRTarget) Capabilities() eusocia.Capabilities {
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
		EntityClaims:      true,
		IsolatedWorkspace: true,
		CostAccounting:    true,
		StructuredArgv:    true,
		RunTelemetry:      true,
		RetryFallback:     true,
		InterruptPolicy:   true,
	}
}

// Validate statically checks an IR for this target. A nil IR or an IR
// whose version is not eusocia.IRVersion is rejected with an error
// diagnostic rather than silently accepted.
func (*IRTarget) Validate(ir *eusocia.IR, _ eusocia.CheckOptions) []eusocia.Diagnostic {
	return validateIR(ir)
}

func validateIR(ir *eusocia.IR) []eusocia.Diagnostic {
	if ir == nil {
		return []eusocia.Diagnostic{
			{
				Code:     "EUS0001",
				Severity: eusocia.SeverityError,
				Message:  "nil IR",
				Hint:     "provide a non-nil eusocia IR",
			},
		}
	}
	if ir.Version != eusocia.IRVersion {
		return []eusocia.Diagnostic{
			{
				Code:     "EUS0002",
				Severity: eusocia.SeverityError,
				Message:  fmt.Sprintf("unsupported IR version %q", ir.Version),
				Hint:     fmt.Sprintf("use IR version %q", eusocia.IRVersion),
			},
		}
	}
	return nil
}

// Lower lowers a validated IR to a Plan holding the IR. The plan's
// semantic hash is computed from the IR at lowering time.
//
// Lower stores a normalized deep copy of ir rather than ir itself, so
// later caller mutations of ir cannot change the plan's IR and make
// Encode/Emit diverge from the hash recorded at lowering time.
func (*IRTarget) Lower(ir *eusocia.IR, _ eusocia.LowerOptions) (eusocia.Plan, []eusocia.Diagnostic) {
	if diags := validateIR(ir); eusocia.HasErrors(diags) {
		return nil, diags
	}
	copied, err := normalizedCopy(ir)
	if err != nil {
		return nil, []eusocia.Diagnostic{
			{
				Code:     "EUS0001",
				Severity: eusocia.SeverityError,
				Message:  fmt.Sprintf("copy IR: %v", err),
				Hint:     "provide a valid eusocia IR",
			},
		}
	}
	hash, err := copied.SemanticHash()
	if err != nil {
		return nil, []eusocia.Diagnostic{
			{
				Code:     "EUS0001",
				Severity: eusocia.SeverityError,
				Message:  fmt.Sprintf("compute semantic hash: %v", err),
				Hint:     "provide a valid eusocia IR",
			},
		}
	}
	return &Plan{ir: copied, hash: hash}, nil
}

// Plan is a lowered canonical IR JSON plan wrapping a single IR.
type Plan struct {
	ir   *eusocia.IR
	hash string
}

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

// Emitter emits a Plan as canonical IR JSON. It is stateless.
type Emitter struct{}

// NewEmitter returns a new canonical IR JSON emitter.
func NewEmitter() *Emitter {
	return &Emitter{}
}

// Emit writes plan's IR to out as deterministic formatted JSON. Only
// plans carrying an IR (such as plans produced by IRTarget.Lower) can
// be emitted; other eusocia.Plan implementations are rejected.
func (*Emitter) Emit(plan eusocia.Plan, out io.Writer) error {
	if out == nil {
		return fmt.Errorf("eusocia-ir-json: emit: nil writer")
	}
	if plan == nil {
		return fmt.Errorf("eusocia-ir-json: emit: nil plan")
	}
	carrier, ok := plan.(interface{ IR() *eusocia.IR })
	if !ok {
		return fmt.Errorf("eusocia-ir-json: emit: unsupported plan type %T (want a plan carrying an *eusocia.IR)", plan)
	}
	ir := carrier.IR()
	if ir == nil {
		return fmt.Errorf("eusocia-ir-json: emit: nil IR in plan")
	}
	return Encode(ir, out)
}

// Encode writes ir to out as deterministic formatted JSON: a normalized
// deep copy of the IR marshaled with two-space indentation (map keys
// sorted by encoding/json) followed by a trailing newline. Encoding
// never mutates ir, and decoding the output yields an IR with the same
// SemanticHash. A nil IR, a nil writer, or an IR whose version is not
// eusocia.IRVersion is rejected.
func Encode(ir *eusocia.IR, out io.Writer) error {
	if ir == nil {
		return fmt.Errorf("eusocia-ir-json: encode: nil IR")
	}
	if out == nil {
		return fmt.Errorf("eusocia-ir-json: encode: nil writer")
	}
	if ir.Version != eusocia.IRVersion {
		return fmt.Errorf("eusocia-ir-json: encode: unsupported IR version %q (want %q)", ir.Version, eusocia.IRVersion)
	}
	normalized, err := normalizedCopy(ir)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(normalized, "", "  ")
	if err != nil {
		return fmt.Errorf("eusocia-ir-json: encode: marshal IR: %w", err)
	}
	data = append(data, '\n')
	if _, err := out.Write(data); err != nil {
		return fmt.Errorf("eusocia-ir-json: encode: write IR: %w", err)
	}
	return nil
}

// Decode reads one canonical IR JSON document from r. Unknown version
// tags (anything other than eusocia.IRVersion, including a missing
// version), malformed JSON, trailing data, and a nil reader are all
// rejected with an error.
func Decode(r io.Reader) (*eusocia.IR, error) {
	if r == nil {
		return nil, fmt.Errorf("eusocia-ir-json: decode: nil reader")
	}
	dec := json.NewDecoder(r)
	var ir eusocia.IR
	if err := dec.Decode(&ir); err != nil {
		return nil, fmt.Errorf("eusocia-ir-json: decode: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("eusocia-ir-json: decode: unexpected trailing JSON data")
		}
		return nil, fmt.Errorf("eusocia-ir-json: decode: %w", err)
	}
	if ir.Version != eusocia.IRVersion {
		return nil, fmt.Errorf("eusocia-ir-json: decode: unsupported IR version %q (want %q)", ir.Version, eusocia.IRVersion)
	}
	return &ir, nil
}

// normalizedCopy returns a deep copy of ir produced by a JSON
// round-trip. The copy shares no storage with ir, so encoding it can
// never mutate the caller's IR; re-marshaling the copy also normalizes
// representations such as empty-versus-nil collections and tagged
// values that encoding/json already handles canonically.
func normalizedCopy(ir *eusocia.IR) (*eusocia.IR, error) {
	data, err := json.Marshal(ir)
	if err != nil {
		return nil, fmt.Errorf("eusocia-ir-json: encode: marshal IR: %w", err)
	}
	var out eusocia.IR
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("eusocia-ir-json: encode: normalize IR: %w", err)
	}
	return &out, nil
}
