// Package compile is the public end-to-end Eusocia compiler and
// tooling driver.
//
// It ties together the internal parser, AST decoder and static
// compiler with the public adapter-manifest and IR JSON target
// packages: Source and File parse, decode and compile Eusocia source
// to eusocia.IR (pure compilation — user code and adapters are never
// executed), while ParseSExpr, Format, CheckFormat, ExplainText,
// ExplainJSON, Emit and EmitIRJSON expose the underlying tooling
// operations.
package compile

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/adapter/stdio"
	"github.com/odvcencio/eusocia/internal/ast"
	"github.com/odvcencio/eusocia/internal/compiler"
	"github.com/odvcencio/eusocia/internal/explain"
	"github.com/odvcencio/eusocia/internal/format"
	"github.com/odvcencio/eusocia/internal/parser"
	"github.com/odvcencio/eusocia/target/ax"
	"github.com/odvcencio/eusocia/target/githubactions"
	"github.com/odvcencio/eusocia/target/irjson"
	"github.com/odvcencio/eusocia/target/local"
	"github.com/odvcencio/eusocia/target/slurm"
)

// Options controls compilation.
type Options struct {
	Dialects       []eusocia.Dialect
	AdapterSchemas []string
	Target         eusocia.Target
	TargetName     string
	AllowSunset    bool
	MaxExpand      int
	Params         map[string]eusocia.Value
}

// GrammarBlob returns a copy of the CLI's compiled gotreesitter language
// for syntax highlighting and editor integrations.
func GrammarBlob() []byte { return parser.Blob() }

// Source compiles Eusocia source bytes from filename to IR.
//
// The SHA-256 hex digest of src is recorded on the returned IR as
// Metadata.SourceDigest (when a non-nil IR is returned). Each path in
// opts.AdapterSchemas is loaded as an adapter manifest and registered
// as a dialect; opts.TargetName "eusocia-ir-json" resolves to the
// canonical IR JSON target when opts.Target is nil.
//
// Syntax errors (EUS1001/EUS1002) are returned early as diagnostics
// with no IR. Decode errors (EUS1003) are combined with the compiler
// diagnostics from compiling the best-effort AST.
func Source(filename string, src []byte, opts Options) (*eusocia.IR, []eusocia.Diagnostic, error) {
	sum := sha256.Sum256(src)
	digest := hex.EncodeToString(sum[:])

	dialects := make([]eusocia.Dialect, 0, len(opts.Dialects)+len(opts.AdapterSchemas))
	dialects = append(dialects, opts.Dialects...)
	for _, schemaPath := range opts.AdapterSchemas {
		manifest, err := stdio.LoadManifest(schemaPath)
		if err != nil {
			return nil, nil, fmt.Errorf("compile: load adapter schema %q: %w", schemaPath, err)
		}
		dialects = append(dialects, stdio.ManifestDialect(manifest))
	}

	target, err := resolveTarget(opts)
	if err != nil {
		return nil, nil, err
	}

	res, err := parser.Parse(filename, src)
	if err != nil {
		return nil, nil, fmt.Errorf("compile: %w", err)
	}
	defer res.Close()

	if eusocia.HasErrors(res.Diagnostics) {
		return nil, res.Diagnostics, nil
	}

	astFile, decodeDiags := ast.DecodeTree(filename, res.Source, res.Tree, res.Language)

	ir, compileDiags := compiler.Compile(astFile, compiler.Options{
		Dialects:    dialects,
		Target:      target,
		AllowSunset: opts.AllowSunset,
		MaxExpand:   opts.MaxExpand,
		Params:      opts.Params,
	})

	diags := make([]eusocia.Diagnostic, 0, len(decodeDiags)+len(compileDiags))
	diags = append(diags, decodeDiags...)
	diags = append(diags, compileDiags...)

	if ir != nil {
		ir.Metadata.SourceDigest = digest
	}
	return ir, diags, nil
}

// resolveTarget returns opts.Target when set, otherwise resolves
// opts.TargetName ("eusocia-ir-json", "github-actions", or "local-shell").
// An empty TargetName leaves the target nil (no target capability negotiation).
func resolveTarget(opts Options) (eusocia.Target, error) {
	if opts.Target != nil {
		return opts.Target, nil
	}
	switch opts.TargetName {
	case "":
		return nil, nil
	case irjson.TargetID: // "eusocia-ir-json"
		return irjson.NewTarget(), nil
	case githubactions.TargetID: // "github-actions"
		return githubactions.NewTarget(), nil
	case local.TargetID: // "local-shell"
		return local.NewTarget(), nil
	case ax.TargetID: // "ax"
		return ax.NewTarget(), nil
	case slurm.TargetID: // "slurm"
		return slurm.NewTarget(), nil
	default:
		return nil, fmt.Errorf("compile: unknown target %q", opts.TargetName)
	}
}

// File reads path and compiles its contents, using path as the source
// filename recorded in spans and origins.
func File(path string, opts Options) (*eusocia.IR, []eusocia.Diagnostic, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("compile: read %q: %w", path, err)
	}
	return Source(path, src, opts)
}

// ParseSExpr parses src and returns the S-expression rendering of its
// concrete syntax tree together with any parse diagnostics.
func ParseSExpr(filename string, src []byte) (string, []eusocia.Diagnostic, error) {
	res, err := parser.Parse(filename, src)
	if err != nil {
		return "", nil, fmt.Errorf("compile: %w", err)
	}
	defer res.Close()

	if res.Tree == nil || res.Tree.RootNode() == nil {
		return "", res.Diagnostics, nil
	}
	return res.Tree.RootNode().SExpr(res.Language), res.Diagnostics, nil
}

// Format formats src as Eusocia source, preserving comments.
func Format(src []byte) ([]byte, error) {
	return format.Format(src)
}

// CheckFormat reports whether src is already formatted exactly as
// Format would produce it.
func CheckFormat(src []byte) (bool, error) {
	return format.Check(src)
}

// ExplainText renders a human-readable explanation of ir.
func ExplainText(ir *eusocia.IR) (string, error) {
	report, err := explain.Explain(ir)
	if err != nil {
		return "", err
	}
	return explain.RenderText(report), nil
}

// ExplainJSON renders a machine-readable JSON explanation of ir.
func ExplainJSON(ir *eusocia.IR) ([]byte, error) {
	report, err := explain.Explain(ir)
	if err != nil {
		return nil, err
	}
	return explain.RenderJSON(report)
}

// Emit lowers ir with target and writes the resulting plan using
// emitter. Diagnostics from lowering are returned; emission failures
// (including nil arguments and write errors) are returned as errors.
func Emit(ir *eusocia.IR, target eusocia.Target, emitter eusocia.Emitter, out io.Writer) ([]eusocia.Diagnostic, error) {
	if target == nil {
		return nil, fmt.Errorf("compile: emit: nil target")
	}
	if emitter == nil {
		return nil, fmt.Errorf("compile: emit: nil emitter")
	}
	if out == nil {
		return nil, fmt.Errorf("compile: emit: nil writer")
	}

	plan, diags := target.Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(diags) {
		return diags, nil
	}
	if plan == nil {
		return diags, fmt.Errorf("compile: emit: target %q returned a nil plan", target.ID())
	}
	if err := emitter.Emit(plan, out); err != nil {
		return diags, fmt.Errorf("compile: emit: %w", err)
	}
	return diags, nil
}

// EmitIRJSON emits ir as canonical Eusocia IR JSON using the
// eusocia-ir-json target and emitter.
func EmitIRJSON(ir *eusocia.IR, out io.Writer) ([]eusocia.Diagnostic, error) {
	return Emit(ir, irjson.NewTarget(), irjson.NewEmitter(), out)
}

// EmitTarget emits ir for the named text target ("eusocia-ir-json" or
// "github-actions"). Empty targetName defaults to "eusocia-ir-json".
func EmitTarget(ir *eusocia.IR, targetName string, out io.Writer) ([]eusocia.Diagnostic, error) {
	switch targetName {
	case "", irjson.TargetID:
		return EmitIRJSON(ir, out)
	case githubactions.TargetID:
		return Emit(ir, githubactions.NewTarget(), githubactions.NewEmitter(), out)
	case ax.TargetID:
		return Emit(ir, ax.NewTarget(), ax.NewEmitter(), out)
	case slurm.TargetID:
		return Emit(ir, slurm.NewTarget(), slurm.NewEmitter(), out)
	case local.TargetID:
		return nil, fmt.Errorf("compile: emit: target %q is an execution target and cannot be emitted (use run instead)", targetName)
	default:
		return nil, fmt.Errorf("compile: emit: unknown target %q", targetName)
	}
}
