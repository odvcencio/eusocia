// Package githubactions implements the GitHub Actions YAML emitter
// target for eusocia.
//
// The target lowers a validated eusocia.IR to a GitHub Actions
// workflow plan and renders that plan as deterministic YAML. Emission
// is pure: it never executes user code, and lowering never mutates
// the input IR.
//
// Honest portability: constructs GitHub Actions cannot represent
// faithfully -- race regions, scatter regions, loop-until regions
// and approve/pause nodes -- are rejected statically with EUS4201
// diagnostics instead of being silently downgraded into ordinary
// parallel jobs.
package githubactions

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
)

// TargetID is the ID of the GitHub Actions target.
const TargetID = "github-actions"

// Action versions used for generated steps.
const (
	checkoutAction         = "actions/checkout@v4"
	cacheAction            = "actions/cache@v4"
	uploadArtifactAction   = "actions/upload-artifact@v4"
	downloadArtifactAction = "actions/download-artifact@v4"
)

var (
	_ eusocia.Target = (*GHATarget)(nil)
	_ eusocia.Plan   = (*Plan)(nil)
)

// GHATarget lowers eusocia IR to a GitHub Actions workflow. It is
// stateless.
type GHATarget struct{}

// NewTarget returns a new GitHub Actions target.
func NewTarget() *GHATarget {
	return &GHATarget{}
}

// ID returns the target ID.
func (*GHATarget) ID() string {
	return TargetID
}

// Capabilities reports exactly what GitHub Actions can represent
// honestly: static matrices, typed artifacts (via the artifact
// actions), secret handles, structured argv and timeout/retry-shaped
// controls expressed through steps this target emits. Race, bounded
// scatter, bounded loop, approval, entity claims, isolated
// workspaces, cost accounting, backoff, telemetry and every other
// capability outside that list are unsupported and must fail
// statically with EUS4201 rather than silently degrade.
func (*GHATarget) Capabilities() eusocia.Capabilities {
	return eusocia.Capabilities{
		StaticMatrix:      true,
		BoundedScatter:    false,
		TypedArtifacts:    true,
		SecretHandles:     true,
		Retry:             true,
		Backoff:           false,
		Race:              false,
		BoundedLoop:       false,
		Approval:          false,
		EntityClaims:      false,
		IsolatedWorkspace: false,
		CostAccounting:    false,
		StructuredArgv:    true,
		RunTelemetry:      false,
	}
}

// Validate statically checks ir for this target. It walks every
// region and node and reports an EUS4201 error for every construct
// GitHub Actions cannot represent faithfully: race regions, scatter
// regions, loop-until regions and approve/pause nodes.
func (*GHATarget) Validate(ir *eusocia.IR, _ eusocia.CheckOptions) []eusocia.Diagnostic {
	if ir == nil {
		return []eusocia.Diagnostic{{
			Code:     "EUS0001",
			Severity: eusocia.SeverityError,
			Message:  "nil IR",
			Hint:     "provide a non-nil eusocia IR",
		}}
	}
	if ir.Version != "" && ir.Version != eusocia.IRVersion {
		return []eusocia.Diagnostic{{
			Code:     "EUS0002",
			Severity: eusocia.SeverityError,
			Message:  fmt.Sprintf("unsupported IR version %q", ir.Version),
			Hint:     fmt.Sprintf("use IR version %q", eusocia.IRVersion),
		}}
	}
	var diags []eusocia.Diagnostic
	var walk func(r *eusocia.Region)
	walk = func(r *eusocia.Region) {
		if r == nil {
			return
		}
		switch r.Kind {
		case eusocia.RegionRace:
			diags = append(diags, eusocia.Diagnostic{
				Code:     "EUS4201",
				Severity: eusocia.SeverityError,
				Message: fmt.Sprintf(
					"target %q does not support race regions (%s): race requires isolated candidate workspaces and atomic winner cancellation",
					TargetID, describeRegion(r)),
				Hint: "choose a target with Race",
			})
		case eusocia.RegionScatter:
			diags = append(diags, eusocia.Diagnostic{
				Code:     "EUS4201",
				Severity: eusocia.SeverityError,
				Message: fmt.Sprintf(
					"target %q does not support bounded scatter (%s): scatter requires runtime dynamic fan-out",
					TargetID, describeRegion(r)),
				Hint: "choose a target with BoundedScatter",
			})
		case eusocia.RegionLoop:
			diags = append(diags, eusocia.Diagnostic{
				Code:     "EUS4201",
				Severity: eusocia.SeverityError,
				Message: fmt.Sprintf(
					"target %q does not support bounded loop (%s): loop ... until requires bounded mutable iteration",
					TargetID, describeRegion(r)),
				Hint: "choose a target with BoundedLoop",
			})
		}
		for i := range r.Nodes {
			n := &r.Nodes[i]
			switch strings.ToLower(n.Kind.Name) {
			case "approve":
				diags = append(diags, eusocia.Diagnostic{
					Code:     "EUS4201",
					Severity: eusocia.SeverityError,
					Message: fmt.Sprintf(
						"target %q does not support approval (%s): approve requires an interactive approval/suspension gate",
						TargetID, describeNode(n)),
					Hint:    "choose a target with Approval",
					Primary: spanFromOrigin(n.Origin),
				})
			case "subscribe":
				if n.Kind.Dialect == "core" || n.Kind.Dialect == "" {
					diags = append(diags, eusocia.Diagnostic{Code: "EUS4201", Severity: eusocia.SeverityError, Message: fmt.Sprintf("target %q cannot subscribe to a local journal (%s)", TargetID, describeNode(n)), Primary: spanFromOrigin(n.Origin)})
				}
			case "pause":
				diags = append(diags, eusocia.Diagnostic{
					Code:     "EUS4201",
					Severity: eusocia.SeverityError,
					Message: fmt.Sprintf(
						"target %q does not support approval (%s): pause requires an interactive approval/suspension gate",
						TargetID, describeNode(n)),
					Hint:    "choose a target with Approval",
					Primary: spanFromOrigin(n.Origin),
				})
			}
		}
		for i := range r.Children {
			walk(&r.Children[i])
		}
	}
	walk(&ir.Root)
	return diags
}

// Lower lowers ir to a GitHub Actions workflow plan. Constructs the
// target cannot represent are rejected with the same EUS4201
// diagnostics as Validate, and no plan is returned for them.
func (t *GHATarget) Lower(ir *eusocia.IR, _ eusocia.LowerOptions) (eusocia.Plan, []eusocia.Diagnostic) {
	diags := t.Validate(ir, eusocia.CheckOptions{})
	if eusocia.HasErrors(diags) {
		return nil, diags
	}

	l := newLowerer()
	l.processRegionAsJobs(&ir.Root, lowerContext{})
	l.collectEdges(&ir.Root)
	l.resolveNeeds()
	l.finalize()

	name := workflowName(ir)
	hash, err := ir.SemanticHash()
	if err != nil || hash == "" {
		hash = jobsHash(name, l.jobs())
	}
	plan := &Plan{
		Name:     name,
		Workflow: name,
		Hash:     hash,
		Jobs:     l.jobs(),
		ir:       ir,
	}
	return plan, diags
}

// Plan is a lowered GitHub Actions workflow: a name, the semantic
// hash of the IR it was lowered from, and the workflow jobs in a
// deterministic (dependency-ordered) sequence.
type Plan struct {
	Name     string
	Workflow string
	Hash     string
	Jobs     []Job

	ir *eusocia.IR
}

// TargetID returns the ID of the target that produced the plan.
func (p *Plan) TargetID() string {
	return TargetID
}

// SemanticHash returns the hash recorded at lowering time. For a
// hand-built plan with no recorded hash it is computed
// deterministically from the workflow name and jobs; a nil plan
// yields "".
func (p *Plan) SemanticHash() string {
	if p == nil {
		return ""
	}
	if p.Hash != "" {
		return p.Hash
	}
	if p.ir != nil {
		if hash, err := p.ir.SemanticHash(); err == nil && hash != "" {
			return hash
		}
	}
	name := p.Name
	if name == "" {
		name = p.Workflow
	}
	return jobsHash(name, p.Jobs)
}

// IR returns the IR the plan was lowered from, or nil for a
// hand-built plan.
func (p *Plan) IR() *eusocia.IR {
	if p == nil {
		return nil
	}
	return p.ir
}

func jobsHash(name string, jobs []Job) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%q\n%#v", name, jobs)))
	return hex.EncodeToString(sum[:])
}

// Job is one GitHub Actions job. RunsOn, Needs, If, Container,
// Matrix, Env and Steps map directly onto the job keys of the same
// names in the emitted YAML. Condition, ContainerImage, Runner and
// StrategyMatrix are aliases kept in sync with If, Container, RunsOn
// and Matrix respectively.
type Job struct {
	ID             string
	Name           string
	RunsOn         string
	Runner         string
	Needs          []string
	If             string
	Condition      string
	Container      string
	ContainerImage string
	Matrix         map[string][]string
	StrategyMatrix map[string][]string
	Env            map[string]string
	Steps          []Step
	CacheKey       string
	CachePaths     []string
	TimeoutMinutes int
}

// Step is one GitHub Actions step. Exactly one of Uses (an action
// reference, optionally with With inputs) or Run (a shell command
// line) is normally set; Command and Condition are aliases of Run
// and If.
type Step struct {
	Name             string
	Uses             string
	Run              string
	Command          string
	With             map[string]string
	Env              map[string]string
	If               string
	Condition        string
	Shell            string
	WorkingDirectory string
}

// --- small shared helpers ---------------------------------------------------

func spanFromOrigin(o eusocia.Origin) eusocia.Span {
	return eusocia.Span{
		File:      o.File,
		StartLine: o.StartLine,
		StartCol:  o.StartCol,
		EndLine:   o.EndLine,
		EndCol:    o.EndCol,
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func describeRegion(r *eusocia.Region) string {
	name := r.Label
	if name == "" {
		name = shortSegment(r.ID)
	}
	if name == "" {
		name = r.ID
	}
	if name != "" {
		return fmt.Sprintf("%s %q", string(r.Kind), name)
	}
	return string(r.Kind)
}

func describeNode(n *eusocia.Node) string {
	name := n.Label
	if name == "" {
		name = shortSegment(n.ID)
	}
	if name != "" {
		return fmt.Sprintf("%s %q", n.Kind.Name, name)
	}
	return n.Kind.Name
}

func shortSegment(id string) string {
	if idx := strings.LastIndex(id, "."); idx >= 0 {
		return id[idx+1:]
	}
	return id
}

// sanitizeJobID converts an arbitrary entity name into a legal
// GitHub Actions job id.
func sanitizeJobID(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	for strings.Contains(out, "--") {
		out = strings.ReplaceAll(out, "--", "-")
	}
	if out == "" {
		return "job"
	}
	if out[0] >= '0' && out[0] <= '9' {
		out = "job-" + out
	}
	return out
}

func entityLabel(label, id string) string {
	if label != "" {
		return label
	}
	return shortSegment(id)
}

func workflowName(ir *eusocia.IR) string {
	if ir.Metadata.Name != "" {
		return ir.Metadata.Name
	}
	if ir.Root.Label != "" {
		return ir.Root.Label
	}
	// A pipeline/swarm region at the top level names the workflow.
	for i := range ir.Root.Children {
		if ir.Root.Children[i].Label != "" {
			return ir.Root.Children[i].Label
		}
	}
	if seg := shortSegment(ir.Root.ID); seg != "" && seg != "root" {
		return seg
	}
	return "main"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := in[:0:0]
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// --- expression rendering ---------------------------------------------------

// exprToString renders an IR expression as the text used in shell
// commands, env values, conditions and matrix axes. Secret and
// artifact references become GitHub Actions expressions or plain
// artifact names; the secret value itself never appears.
func exprToString(e eusocia.Expr) string {
	if e.Kind == eusocia.ExprLiteral || (e.Kind == "" && e.Literal != nil) {
		if e.Literal != nil {
			return valueToString(*e.Literal)
		}
		return ""
	}
	switch e.Kind {
	case eusocia.ExprIdent:
		if e.Ident != "" {
			return e.Ident
		}
		return e.Port
	case eusocia.ExprPort:
		switch {
		case e.Ident != "" && e.Port != "":
			return e.Ident + "." + e.Port
		case e.Ident != "":
			return e.Ident
		default:
			return e.Port
		}
	case eusocia.ExprCall:
		return callToString(e)
	case eusocia.ExprBinary:
		left := ""
		if e.Left != nil {
			left = exprToString(*e.Left)
		}
		if e.Right != nil {
			right := exprToString(*e.Right)
			if e.Op != "" {
				return strings.TrimSpace(left + " " + e.Op + " " + right)
			}
			return strings.TrimSpace(left + " " + right)
		}
		switch e.Op {
		case "!":
			return "!" + left
		case "":
			return left
		default:
			return e.Op + left
		}
	case eusocia.ExprList:
		parts := make([]string, 0, len(e.List))
		for _, el := range e.List {
			parts = append(parts, exprToString(el))
		}
		return strings.Join(parts, " ")
	case eusocia.ExprRecord:
		parts := make([]string, 0, len(e.Record))
		for _, k := range sortedKeys(e.Record) {
			parts = append(parts, k+"="+exprToString(e.Record[k]))
		}
		return strings.Join(parts, " ")
	}
	// Fallbacks for hand-built expressions that leave Kind unset.
	if e.Literal != nil {
		return valueToString(*e.Literal)
	}
	if e.Callee != "" {
		return callToString(e)
	}
	if e.Ident != "" && e.Port != "" {
		return e.Ident + "." + e.Port
	}
	if e.Ident != "" {
		return e.Ident
	}
	if len(e.List) > 0 {
		parts := make([]string, 0, len(e.List))
		for _, el := range e.List {
			parts = append(parts, exprToString(el))
		}
		return strings.Join(parts, " ")
	}
	if len(e.Record) > 0 {
		parts := make([]string, 0, len(e.Record))
		for _, k := range sortedKeys(e.Record) {
			parts = append(parts, k+"="+exprToString(e.Record[k]))
		}
		return strings.Join(parts, " ")
	}
	return e.Port
}

func callArgString(e eusocia.Expr) string {
	if len(e.Args) == 0 {
		return ""
	}
	return exprToString(e.Args[0])
}

func isValidGHAIdent(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if i == 0 {
			if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_') {
				return false
			}
		} else if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func callToString(e eusocia.Expr) string {
	switch strings.ToLower(e.Callee) {
	case "secret":
		name := strings.TrimSpace(callArgString(e))
		if !isValidGHAIdent(name) {
			return ""
		}
		return "${{ secrets." + name + " }}"
	case "artifact":
		return strings.TrimSpace(callArgString(e))
	case "env", "getenv":
		name := strings.TrimSpace(callArgString(e))
		if !isValidGHAIdent(name) {
			return ""
		}
		return "${{ env." + name + " }}"
	case "model":
		return strings.TrimSpace(callArgString(e))
	}
	args := make([]string, 0, len(e.Args))
	for _, a := range e.Args {
		args = append(args, exprToString(a))
	}
	return e.Callee + "(" + strings.Join(args, ", ") + ")"
}

// valueToString renders a literal IR value. Secret, env and artifact
// references become GitHub Actions expressions or plain names.
func valueToString(v eusocia.Value) string {
	switch v.Kind {
	case eusocia.ValueBool:
		return strconv.FormatBool(v.Bool)
	case eusocia.ValueInt:
		return strconv.FormatInt(v.Int, 10)
	case eusocia.ValueDecimal:
		return v.Decimal
	case eusocia.ValueString:
		return v.String
	case eusocia.ValueBytes:
		return strconv.FormatInt(v.Bytes, 10)
	case eusocia.ValueDuration:
		return v.Duration.String()
	case eusocia.ValueMoney:
		return v.Money.String()
	case eusocia.ValuePath:
		return v.Path
	case eusocia.ValueCommand:
		return v.Command
	case eusocia.ValueList:
		parts := make([]string, 0, len(v.List))
		for _, el := range v.List {
			parts = append(parts, valueToString(el))
		}
		return strings.Join(parts, " ")
	case eusocia.ValueMap:
		parts := make([]string, 0, len(v.Map))
		for _, k := range sortedKeys(v.Map) {
			parts = append(parts, k+"="+valueToString(v.Map[k]))
		}
		return strings.Join(parts, " ")
	case eusocia.ValueSecretRef:
		if v.SecretRef == "" {
			return ""
		}
		return "${{ secrets." + v.SecretRef + " }}"
	case eusocia.ValueEnvRef:
		if v.EnvRef == "" {
			return ""
		}
		return "${{ env." + v.EnvRef + " }}"
	case eusocia.ValueArtifactRef:
		return v.ArtifactRef
	}
	// Fallback for a value whose Kind was left unset by hand.
	switch {
	case v.SecretRef != "":
		return "${{ secrets." + v.SecretRef + " }}"
	case v.EnvRef != "":
		return "${{ env." + v.EnvRef + " }}"
	case v.ArtifactRef != "":
		return v.ArtifactRef
	case v.String != "":
		return v.String
	case v.Path != "":
		return v.Path
	case v.Command != "":
		return v.Command
	case v.Decimal != "":
		return v.Decimal
	case v.Int != 0:
		return strconv.FormatInt(v.Int, 10)
	case v.Bool:
		return "true"
	case len(v.List) > 0:
		parts := make([]string, 0, len(v.List))
		for _, el := range v.List {
			parts = append(parts, valueToString(el))
		}
		return strings.Join(parts, " ")
	case len(v.Map) > 0:
		parts := make([]string, 0, len(v.Map))
		for _, k := range sortedKeys(v.Map) {
			parts = append(parts, k+"="+valueToString(v.Map[k]))
		}
		return strings.Join(parts, " ")
	}
	return ""
}

// exprElements returns the elements of a list expression, whether it
// is encoded as ExprList or as a literal list value.
func exprElements(e eusocia.Expr) []eusocia.Expr {
	if e.Kind == eusocia.ExprList {
		return e.List
	}
	if e.Literal != nil && e.Literal.Kind == eusocia.ValueList {
		out := make([]eusocia.Expr, 0, len(e.Literal.List))
		for _, el := range e.Literal.List {
			v := el
			out = append(out, eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &v})
		}
		return out
	}
	if len(e.List) > 0 {
		return e.List
	}
	return nil
}

func stringsFromExpr(e eusocia.Expr) []string {
	if els := exprElements(e); els != nil {
		out := make([]string, 0, len(els))
		for _, el := range els {
			out = append(out, exprToString(el))
		}
		return out
	}
	if s := exprToString(e); s != "" {
		return []string{s}
	}
	return nil
}

// namesFromExpr extracts dependency names (for `after`/`needs`) from
// an identifier, port reference, string literal or list of those.
func namesFromExpr(e eusocia.Expr) []string {
	if els := exprElements(e); els != nil {
		var out []string
		for _, el := range els {
			out = append(out, namesFromExpr(el)...)
		}
		return out
	}
	if e.Literal != nil {
		if s := valueToString(*e.Literal); s != "" {
			return []string{s}
		}
		return nil
	}
	switch {
	case e.Ident != "" && e.Port != "":
		return []string{e.Ident + "." + e.Port}
	case e.Ident != "":
		return []string{e.Ident}
	case e.Port != "":
		return []string{e.Port}
	case e.Callee != "":
		if s := callArgString(e); s != "" {
			return []string{s}
		}
	}
	return nil
}

func containsArtifact(e eusocia.Expr) bool {
	if e.Literal != nil && e.Literal.Kind == eusocia.ValueArtifactRef {
		return true
	}
	if e.Kind == eusocia.ExprCall && strings.EqualFold(e.Callee, "artifact") {
		return true
	}
	if e.Left != nil && containsArtifact(*e.Left) {
		return true
	}
	if e.Right != nil && containsArtifact(*e.Right) {
		return true
	}
	for _, a := range e.Args {
		if containsArtifact(a) {
			return true
		}
	}
	for _, a := range e.List {
		if containsArtifact(a) {
			return true
		}
	}
	for _, a := range e.Record {
		if containsArtifact(a) {
			return true
		}
	}
	return false
}

// shellQuote quotes one argv token for a POSIX shell when it is not
// already a plain, safe token.
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("_@%+=:,./-", r):
		default:
			safe = false
		}
		if !safe {
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// argvToShell renders an argv attribute as an escaped shell command
// line: every element is rendered and shell-quoted individually.
func argvToShell(e eusocia.Expr) string {
	tokens := stringsFromExpr(e)
	quoted := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		quoted = append(quoted, shellQuote(tok))
	}
	return strings.Join(quoted, " ")
}

// nodeConfig returns the last config attribute with the given name.
func nodeConfig(n *eusocia.Node, name string) (eusocia.Expr, bool) {
	var out eusocia.Expr
	found := false
	for _, a := range n.Config {
		if a.Name == name {
			out = a.Value
			found = true
		}
	}
	return out, found
}

// nodeRunCommand returns the shell command line for a node: its
// structured argv (shell-escaped) when present, otherwise its raw
// shell command.
func adapterRunCommand(n *eusocia.Node) (string, bool) {
	if n == nil || n.Kind.Dialect == "" || strings.EqualFold(n.Kind.Dialect, "core") {
		return "", false
	}
	parts := []string{"eusocia", "run", "--no-cache", "--target-node", shellQuote(n.ID)}
	if strings.TrimSpace(n.Origin.File) != "" {
		parts = append(parts, shellQuote(n.Origin.File))
	}
	return strings.Join(parts, " "), true
}

func nodeRunCommand(n *eusocia.Node) (string, bool) {
	if e, ok := nodeConfig(n, "argv"); ok {
		if cmd := argvToShell(e); strings.TrimSpace(cmd) != "" {
			return cmd, true
		}
	}
	for _, name := range []string{"command", "run", "cmd"} {
		if e, ok := nodeConfig(n, name); ok {
			if cmd := strings.TrimSpace(exprToString(e)); cmd != "" {
				return cmd, true
			}
		}
	}
	return "", false
}

func nodeCondition(n *eusocia.Node) string {
	if n.Controls.Condition != nil {
		if s := strings.TrimSpace(exprToString(*n.Controls.Condition)); s != "" {
			return s
		}
	}
	for _, name := range []string{"when", "condition", "if"} {
		if e, ok := nodeConfig(n, name); ok {
			if s := strings.TrimSpace(exprToString(e)); s != "" {
				return s
			}
		}
	}
	return ""
}

func regionCondition(r *eusocia.Region) string {
	if r.Controls.Condition != nil {
		return strings.TrimSpace(exprToString(*r.Controls.Condition))
	}
	return ""
}

// nodeEnv extracts an `env = {...}` record attribute into a plain
// string map, rendering secret("KEY") as ${{ secrets.KEY }}.
func nodeEnv(n *eusocia.Node) map[string]string {
	if e, ok := nodeConfig(n, "env"); ok {
		if m := recordToMap(e); len(m) > 0 {
			return m
		}
	}
	return nil
}

func recordToMap(e eusocia.Expr) map[string]string {
	out := make(map[string]string)
	if e.Kind == eusocia.ExprRecord || (e.Kind == "" && len(e.Record) > 0) {
		for k, v := range e.Record {
			if s := exprToString(v); s != "" {
				out[k] = s
			}
		}
		return out
	}
	if e.Literal != nil && e.Literal.Kind == eusocia.ValueMap {
		for k, v := range e.Literal.Map {
			if s := valueToString(v); s != "" {
				out[k] = s
			}
		}
		return out
	}
	return out
}

// nodeContainerImage extracts a container image from a node's
// `image` or `container` attribute.
func nodeContainerImage(n *eusocia.Node) string {
	if e, ok := nodeConfig(n, "image"); ok {
		if s := strings.TrimSpace(exprToString(e)); s != "" {
			return s
		}
	}
	if e, ok := nodeConfig(n, "container"); ok {
		if e.Kind == eusocia.ExprRecord || (e.Literal != nil && e.Literal.Kind == eusocia.ValueMap) {
			m := recordToMap(e)
			if s := m["image"]; s != "" {
				return s
			}
		}
		if s := strings.TrimSpace(exprToString(e)); s != "" {
			return s
		}
	}
	return ""
}

func isContainerDirective(n *eusocia.Node) bool {
	if !strings.EqualFold(n.Kind.Name, "container") {
		return false
	}
	if _, has := nodeRunCommand(n); has {
		return false
	}
	return true
}

func timeoutMinutes(d *time.Duration) int {
	if d == nil || *d <= 0 {
		return 0
	}
	mins := int((*d + time.Minute - 1) / time.Minute)
	if mins < 1 {
		mins = 1
	}
	return mins
}

// --- matrices, caches, artifacts --------------------------------------------

func cloneMatrix(m map[string][]string) map[string][]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string][]string, len(m))
	for k, v := range m {
		cp := make([]string, len(v))
		copy(cp, v)
		out[k] = cp
	}
	return out
}

func mergeMatrix(dst, src map[string][]string) map[string][]string {
	if len(src) == 0 {
		return dst
	}
	out := cloneMatrix(dst)
	if out == nil {
		out = make(map[string][]string, len(src))
	}
	for k, v := range src {
		cp := make([]string, len(v))
		copy(cp, v)
		out[k] = cp
	}
	return out
}

// parseMatrixExpr converts a matrix collection expression into
// strategy.matrix axes. Records become named axes; a bare list
// becomes a single "value" axis.
func parseMatrixExpr(e *eusocia.Expr) map[string][]string {
	if e == nil {
		return nil
	}
	if e.Kind == eusocia.ExprRecord || (e.Kind == "" && len(e.Record) > 0) {
		out := make(map[string][]string, len(e.Record))
		for k, v := range e.Record {
			if vals := stringsFromExpr(v); len(vals) > 0 {
				out[k] = vals
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	if e.Literal != nil && e.Literal.Kind == eusocia.ValueMap {
		out := make(map[string][]string, len(e.Literal.Map))
		for k, v := range e.Literal.Map {
			vv := v
			vals := stringsFromExpr(eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &vv})
			if len(vals) > 0 {
				out[k] = vals
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	if vals := stringsFromExpr(*e); len(vals) > 0 {
		return map[string][]string{"value": vals}
	}
	return nil
}

type cacheSpec struct {
	Key   string
	Paths []string
}

func (c cacheSpec) id() string {
	return c.Key + "\x00" + strings.Join(c.Paths, "\x00")
}

func cacheSpecFromPolicy(p *eusocia.CachePolicy) (cacheSpec, bool) {
	if p == nil {
		return cacheSpec{}, false
	}
	keyParts := make([]string, 0, len(p.Key))
	for _, k := range p.Key {
		if s := strings.TrimSpace(exprToString(k)); s != "" {
			keyParts = append(keyParts, s)
		}
	}
	paths := dedupeStrings(append([]string(nil), p.Paths...))
	if len(keyParts) == 0 && len(paths) == 0 {
		return cacheSpec{}, false
	}
	return cacheSpec{Key: strings.Join(keyParts, "-"), Paths: paths}, true
}

func cacheSpecFromExpr(e eusocia.Expr) (cacheSpec, bool) {
	if e.Kind == eusocia.ExprRecord || (e.Kind == "" && len(e.Record) > 0) {
		rec := e.Record
		var spec cacheSpec
		for _, name := range []string{"key", "keys"} {
			if v, ok := rec[name]; ok {
				spec.Key = strings.Join(stringsFromExpr(v), "-")
			}
		}
		for _, name := range []string{"paths", "path"} {
			if v, ok := rec[name]; ok {
				spec.Paths = dedupeStrings(stringsFromExpr(v))
			}
		}
		if spec.Key == "" && len(spec.Paths) == 0 {
			return cacheSpec{}, false
		}
		return spec, true
	}
	if e.Literal != nil {
		switch e.Literal.Kind {
		case eusocia.ValueMap:
			m := map[string]eusocia.Expr{}
			for k, v := range e.Literal.Map {
				vv := v
				m[k] = eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &vv}
			}
			return cacheSpecFromExpr(eusocia.Expr{Kind: eusocia.ExprRecord, Record: m})
		case eusocia.ValueString:
			if e.Literal.String == "" {
				return cacheSpec{}, false
			}
			return cacheSpec{Key: e.Literal.String}, true
		case eusocia.ValueBool:
			return cacheSpec{}, false
		case eusocia.ValueList:
			paths := stringsFromExpr(e)
			if len(paths) == 0 {
				return cacheSpec{}, false
			}
			return cacheSpec{Paths: paths}, true
		}
	}
	if s := strings.TrimSpace(exprToString(e)); s != "" {
		return cacheSpec{Key: s}, true
	}
	return cacheSpec{}, false
}

func nodeCacheSpecs(n *eusocia.Node) []cacheSpec {
	var out []cacheSpec
	if spec, ok := cacheSpecFromPolicy(n.Controls.Cache); ok {
		out = append(out, spec)
	}
	if e, ok := nodeConfig(n, "cache"); ok {
		if spec, ok := cacheSpecFromExpr(e); ok {
			out = append(out, spec)
		}
	}
	if strings.EqualFold(n.Kind.Name, "cache") {
		var spec cacheSpec
		for _, name := range []string{"key", "keys"} {
			if e, ok := nodeConfig(n, name); ok {
				spec.Key = strings.Join(stringsFromExpr(e), "-")
			}
		}
		for _, name := range []string{"paths", "path"} {
			if e, ok := nodeConfig(n, name); ok {
				spec.Paths = dedupeStrings(stringsFromExpr(e))
			}
		}
		if spec.Key != "" || len(spec.Paths) > 0 {
			out = append(out, spec)
		}
	}
	return out
}

func addCacheSpecs(dst []cacheSpec, specs ...cacheSpec) []cacheSpec {
	seen := make(map[string]bool, len(dst))
	for _, s := range dst {
		seen[s.id()] = true
	}
	for _, s := range specs {
		if (s.Key == "" && len(s.Paths) == 0) || seen[s.id()] {
			continue
		}
		seen[s.id()] = true
		dst = append(dst, s)
	}
	return dst
}

type artifactSpec struct {
	Name string
	Path string
}

// artifactSpecsFromExpr extracts artifact references from a single
// expression, a record of named artifacts, or a list of artifacts.
func artifactSpecsFromExpr(e eusocia.Expr, fallbackName string) []artifactSpec {
	if e.Kind == eusocia.ExprRecord || (e.Kind == "" && len(e.Record) > 0) {
		var out []artifactSpec
		for _, k := range sortedKeys(e.Record) {
			rendered := strings.TrimSpace(exprToString(e.Record[k]))
			if rendered == "" {
				rendered = k
			}
			out = append(out, artifactSpec{Name: k, Path: rendered})
		}
		return out
	}
	if e.Literal != nil && e.Literal.Kind == eusocia.ValueMap {
		var out []artifactSpec
		for _, k := range sortedKeys(e.Literal.Map) {
			rendered := strings.TrimSpace(valueToString(e.Literal.Map[k]))
			if rendered == "" {
				rendered = k
			}
			out = append(out, artifactSpec{Name: k, Path: rendered})
		}
		return out
	}
	if els := exprElements(e); els != nil {
		var out []artifactSpec
		for _, el := range els {
			if sub := artifactSpecsFromExpr(el, fallbackName); len(sub) > 0 {
				out = append(out, sub...)
				continue
			}
			if s := strings.TrimSpace(exprToString(el)); s != "" {
				out = append(out, artifactSpec{Name: s, Path: s})
			}
		}
		return out
	}
	rendered := strings.TrimSpace(exprToString(e))
	if rendered == "" {
		return nil
	}
	name := fallbackName
	if name == "" {
		name = rendered
	}
	return []artifactSpec{{Name: name, Path: rendered}}
}

// --- lowering ---------------------------------------------------------------

type lowerContext struct {
	matrix    map[string][]string
	container string
	caches    []cacheSpec
	runsOn    string
	condition string
	timeout   int
}

func (c lowerContext) clone() lowerContext {
	out := c
	out.matrix = cloneMatrix(c.matrix)
	out.caches = append([]cacheSpec(nil), c.caches...)
	return out
}

type jobBuilder struct {
	job            Job
	caches         []cacheSpec
	cacheSeen      map[string]bool
	downloadSeen   map[string]bool
	uploadSeen     map[string]bool
	explicitRunsOn string
}

func (b *jobBuilder) addCaches(specs ...cacheSpec) {
	if b.cacheSeen == nil {
		b.cacheSeen = make(map[string]bool)
	}
	for _, s := range specs {
		if (s.Key == "" && len(s.Paths) == 0) || b.cacheSeen[s.id()] {
			continue
		}
		b.cacheSeen[s.id()] = true
		b.caches = append(b.caches, s)
	}
}

type pendingNeed struct {
	toEntity string
	dep      string
}

type lowerer struct {
	builders   []*jobBuilder
	usedJobIDs map[string]bool
	fullJobs   map[string][]string
	labelJobs  map[string][]string
	shortJobs  map[string][]string
	fullOrder  []string
	edges      []eusocia.Edge
	pending    []pendingNeed
}

func newLowerer() *lowerer {
	return &lowerer{
		usedJobIDs: make(map[string]bool),
		fullJobs:   make(map[string][]string),
		labelJobs:  make(map[string][]string),
		shortJobs:  make(map[string][]string),
	}
}

func (l *lowerer) uniqueJobID(base string) string {
	id := sanitizeJobID(base)
	if !l.usedJobIDs[id] {
		l.usedJobIDs[id] = true
		return id
	}
	for i := 2; ; i++ {
		candidate := fmt.Sprintf("%s-%d", id, i)
		if !l.usedJobIDs[candidate] {
			l.usedJobIDs[candidate] = true
			return candidate
		}
	}
}

func (l *lowerer) registerEntity(fullID, label, jobID string) {
	if fullID != "" {
		if _, ok := l.fullJobs[fullID]; !ok {
			l.fullOrder = append(l.fullOrder, fullID)
		}
		if !containsString(l.fullJobs[fullID], jobID) {
			l.fullJobs[fullID] = append(l.fullJobs[fullID], jobID)
		}
	}
	if label != "" {
		if _, ok := l.labelJobs[label]; !ok {
			l.labelJobs[label] = []string{jobID}
		}
		if short := sanitizeJobID(label); short != "" {
			if _, ok := l.labelJobs[short]; !ok {
				l.labelJobs[short] = []string{jobID}
			}
		}
	}
	if short := shortSegment(fullID); short != "" {
		if _, ok := l.shortJobs[short]; !ok {
			l.shortJobs[short] = []string{jobID}
		}
	}
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func (l *lowerer) newJob(displayName, idBase string, ctx lowerContext, condition string) int {
	jobID := l.uniqueJobID(idBase)
	cond := firstNonEmpty(condition, ctx.condition)
	b := &jobBuilder{
		cacheSeen:      make(map[string]bool),
		downloadSeen:   make(map[string]bool),
		uploadSeen:     make(map[string]bool),
		explicitRunsOn: ctx.runsOn,
	}
	b.job = Job{
		ID:             jobID,
		Name:           displayName,
		If:             cond,
		Container:      ctx.container,
		Matrix:         cloneMatrix(ctx.matrix),
		TimeoutMinutes: ctx.timeout,
	}
	b.addCaches(ctx.caches...)
	l.builders = append(l.builders, b)
	return len(l.builders) - 1
}

func (l *lowerer) jobIDAt(idx int) string {
	return l.builders[idx].job.ID
}

// applyContextToJob pushes inherited matrix/container/cache/timeout
// settings onto an existing job builder.
func (l *lowerer) applyContextToJob(idx int, ctx lowerContext) {
	b := l.builders[idx]
	if ctx.container != "" {
		b.job.Container = ctx.container
	}
	if len(ctx.matrix) > 0 {
		b.job.Matrix = mergeMatrix(b.job.Matrix, ctx.matrix)
	}
	if ctx.runsOn != "" {
		b.explicitRunsOn = ctx.runsOn
	}
	if ctx.timeout > 0 && b.job.TimeoutMinutes == 0 {
		b.job.TimeoutMinutes = ctx.timeout
	}
	b.addCaches(ctx.caches...)
}

// scanRegionGlobals folds the region's own cache control and the
// directives declared directly in it (a sibling matrix region, a
// container node with only an image, a cache node) into ctx, so they
// apply to every job the region produces.
func scanRegionGlobals(r *eusocia.Region, ctx lowerContext) lowerContext {
	ctx = ctx.clone()
	if spec, ok := cacheSpecFromPolicy(r.Controls.Cache); ok {
		ctx.caches = addCacheSpecs(ctx.caches, spec)
	}
	if cond := regionCondition(r); cond != "" && ctx.condition == "" {
		ctx.condition = cond
	}
	if mins := timeoutMinutes(r.Controls.Timeout); mins > 0 && ctx.timeout == 0 {
		ctx.timeout = mins
	}
	for i := range r.Children {
		child := &r.Children[i]
		if child.Kind == eusocia.RegionMatrix {
			ctx.matrix = mergeMatrix(ctx.matrix, parseMatrixExpr(child.Collection))
		}
		if spec, ok := cacheSpecFromPolicy(child.Controls.Cache); ok {
			ctx.caches = addCacheSpecs(ctx.caches, spec)
		}
	}
	for i := range r.Nodes {
		n := &r.Nodes[i]
		if isContainerDirective(n) {
			if img := nodeContainerImage(n); img != "" {
				ctx.container = img
			}
		}
		if strings.EqualFold(n.Kind.Name, "cache") {
			var spec cacheSpec
			for _, name := range []string{"key", "keys"} {
				if e, ok := nodeConfig(n, name); ok {
					spec.Key = strings.Join(stringsFromExpr(e), "-")
				}
			}
			for _, name := range []string{"paths", "path"} {
				if e, ok := nodeConfig(n, name); ok {
					spec.Paths = dedupeStrings(stringsFromExpr(e))
				}
			}
			if spec.Key != "" || len(spec.Paths) > 0 {
				ctx.caches = addCacheSpecs(ctx.caches, spec)
			}
		}
	}
	return ctx
}

// processRegionAsJobs lowers a region into one job per stage/leaf
// unit and returns the job ids it produced.
func (l *lowerer) processRegionAsJobs(r *eusocia.Region, ctx lowerContext) []string {
	switch r.Kind {
	case eusocia.RegionRace, eusocia.RegionScatter, eusocia.RegionLoop:
		// Unreachable: Validate rejects these. Never downgrade them
		// into regular parallel jobs.
		return nil
	case eusocia.RegionStage:
		ctx2 := scanRegionGlobals(r, ctx)
		display := entityLabel(r.Label, r.ID)
		idx := l.newJob(display, display, ctx2, regionCondition(r))
		jobID := l.jobIDAt(idx)
		l.registerEntity(r.ID, r.Label, jobID)
		for i := range r.Nodes {
			l.appendNodeSteps(idx, &r.Nodes[i])
		}
		for i := range r.Children {
			l.processRegionIntoJob(&r.Children[i], idx, ctx2)
		}
		return []string{jobID}
	case eusocia.RegionMatrix:
		ctx2 := scanRegionGlobals(r, ctx)
		ctx2.matrix = mergeMatrix(ctx2.matrix, parseMatrixExpr(r.Collection))
		ids := l.processNodesAsJobs(r, ctx2)
		for i := range r.Children {
			ids = append(ids, l.processRegionAsJobs(&r.Children[i], ctx2)...)
		}
		for _, id := range ids {
			l.registerEntity(r.ID, r.Label, id)
		}
		return ids
	default: // graph, parallel, group and any other container region
		ctx2 := scanRegionGlobals(r, ctx)
		ids := l.processNodesAsJobs(r, ctx2)
		for i := range r.Children {
			ids = append(ids, l.processRegionAsJobs(&r.Children[i], ctx2)...)
		}
		for _, id := range ids {
			l.registerEntity(r.ID, r.Label, id)
		}
		return ids
	}
}

func (l *lowerer) processNodesAsJobs(r *eusocia.Region, ctx lowerContext) []string {
	var ids []string
	for i := range r.Nodes {
		n := &r.Nodes[i]
		if isContainerDirective(n) || strings.EqualFold(n.Kind.Name, "cache") {
			// Consumed as a directive by scanRegionGlobals.
			continue
		}
		display := entityLabel(n.Label, n.ID)
		if display == "" {
			display = n.Kind.Name
		}
		idx := l.newJob(display, display, ctx, nodeCondition(n))
		jobID := l.jobIDAt(idx)
		l.appendNodeSteps(idx, n)
		ids = append(ids, jobID)
	}
	return ids
}

// processRegionIntoJob flattens a region nested inside a stage into
// steps of the stage's job.
func (l *lowerer) processRegionIntoJob(r *eusocia.Region, idx int, ctx lowerContext) {
	switch r.Kind {
	case eusocia.RegionRace, eusocia.RegionScatter, eusocia.RegionLoop:
		return // unreachable after Validate
	}
	ctx2 := scanRegionGlobals(r, ctx)
	if r.Kind == eusocia.RegionMatrix {
		ctx2.matrix = mergeMatrix(ctx2.matrix, parseMatrixExpr(r.Collection))
	}
	l.applyContextToJob(idx, ctx2)
	if cond := regionCondition(r); cond != "" && l.builders[idx].job.If == "" {
		l.builders[idx].job.If = cond
	}
	l.registerEntity(r.ID, r.Label, l.jobIDAt(idx))
	for i := range r.Nodes {
		l.appendNodeSteps(idx, &r.Nodes[i])
	}
	for i := range r.Children {
		l.processRegionIntoJob(&r.Children[i], idx, ctx2)
	}
}

// appendNodeSteps appends the steps for one leaf node to a job:
// artifact downloads before its run step, artifact uploads after.
func (l *lowerer) appendNodeSteps(idx int, n *eusocia.Node) {
	b := l.builders[idx]
	jobID := b.job.ID

	if isContainerDirective(n) {
		if img := nodeContainerImage(n); img != "" {
			b.job.Container = img
		}
		return
	}
	if strings.EqualFold(n.Kind.Name, "cache") {
		b.addCaches(nodeCacheSpecs(n)...)
		return
	}

	l.registerEntity(n.ID, n.Label, jobID)
	b.addCaches(nodeCacheSpecs(n)...)

	if img := nodeContainerImage(n); img != "" {
		b.job.Container = img
	}
	if e, ok := nodeConfig(n, "matrix"); ok {
		ev := e
		b.job.Matrix = mergeMatrix(b.job.Matrix, parseMatrixExpr(&ev))
	}
	if runsOn := nodeRunsOn(n); runsOn != "" {
		b.explicitRunsOn = runsOn
	}
	if mins := timeoutMinutes(n.Controls.Timeout); mins > 0 && b.job.TimeoutMinutes == 0 {
		b.job.TimeoutMinutes = mins
	}
	env := nodeEnv(n)
	if len(env) > 0 {
		if b.job.Env == nil {
			b.job.Env = make(map[string]string, len(env))
		}
		for k, v := range env {
			b.job.Env[k] = v
		}
	}
	for _, depNameAttr := range []string{"after", "needs"} {
		if e, ok := nodeConfig(n, depNameAttr); ok {
			for _, dep := range namesFromExpr(e) {
				l.pending = append(l.pending, pendingNeed{toEntity: n.ID, dep: dep})
			}
		}
	}

	// Downloads from declared inputs.
	for _, spec := range nodeInputArtifacts(n) {
		if b.downloadSeen[spec.Name] {
			continue
		}
		b.downloadSeen[spec.Name] = true
		b.job.Steps = append(b.job.Steps, Step{
			Name: "Download artifact " + spec.Name,
			Uses: downloadArtifactAction,
			With: map[string]string{"name": spec.Name},
		})
	}

	// The run step.
	display := entityLabel(n.Label, n.ID)
	if display == "" {
		display = n.Kind.Name
	}
	runCmd, hasRun := nodeRunCommand(n)
	if !hasRun {
		if adapterCmd, ok := adapterRunCommand(n); ok {
			runCmd = adapterCmd
			hasRun = true
		}
	}
	if !hasRun {
		runCmd = "echo " + shellQuote(display)
	}
	step := Step{
		Name:             display,
		Run:              runCmd,
		Command:          runCmd,
		Env:              cloneStringMap(env),
		If:               nodeCondition(n),
		WorkingDirectory: workingDirectory(n),
	}
	step.Condition = step.If
	b.job.Steps = append(b.job.Steps, step)

	// Uploads from declared outputs.
	for _, spec := range nodeOutputArtifacts(n, display) {
		if b.uploadSeen[spec.Name] {
			continue
		}
		b.uploadSeen[spec.Name] = true
		b.job.Steps = append(b.job.Steps, Step{
			Name: "Upload artifact " + spec.Name,
			Uses: uploadArtifactAction,
			With: map[string]string{
				"name": spec.Name,
				"path": spec.Path,
			},
		})
	}
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func workingDirectory(n *eusocia.Node) string {
	for _, name := range []string{"working_dir", "working_directory", "workdir"} {
		if e, ok := nodeConfig(n, name); ok {
			if s := strings.TrimSpace(exprToString(e)); s != "" {
				return s
			}
		}
	}
	return ""
}

// nodeRunsOn extracts an explicit runner declaration from a node.
func nodeRunsOn(n *eusocia.Node) string {
	for _, name := range []string{"runs_on", "runs-on", "runner"} {
		if e, ok := nodeConfig(n, name); ok {
			if s := strings.TrimSpace(exprToString(e)); s != "" {
				return s
			}
		}
	}
	if e, ok := nodeConfig(n, "os"); ok {
		if s := strings.TrimSpace(exprToString(e)); s != "" {
			return mapOS(s)
		}
	}
	return ""
}

func mapOS(s string) string {
	switch strings.ToLower(s) {
	case "linux":
		return "ubuntu-latest"
	case "macos", "darwin":
		return "macos-latest"
	case "windows":
		return "windows-latest"
	default:
		return s
	}
}

func nodeInputArtifacts(n *eusocia.Node) []artifactSpec {
	var out []artifactSpec
	seen := make(map[string]bool)
	add := func(specs []artifactSpec) {
		for _, s := range specs {
			if s.Name == "" || seen[s.Name] {
				continue
			}
			seen[s.Name] = true
			out = append(out, s)
		}
	}
	for _, name := range []string{"inputs", "input"} {
		if e, ok := nodeConfig(n, name); ok {
			add(artifactSpecsFromExpr(e, ""))
		}
	}
	for _, in := range n.Inputs {
		name := strings.ToLower(in.Port)
		if name == "input" || name == "inputs" || containsArtifact(in.Value) {
			add(artifactSpecsFromExpr(in.Value, ""))
		}
	}
	return out
}

func nodeOutputArtifacts(n *eusocia.Node, display string) []artifactSpec {
	var out []artifactSpec
	seen := make(map[string]bool)
	add := func(specs []artifactSpec) {
		for _, s := range specs {
			if s.Name == "" || seen[s.Name] {
				continue
			}
			seen[s.Name] = true
			out = append(out, s)
		}
	}
	for _, name := range []string{"outputs", "output"} {
		if e, ok := nodeConfig(n, name); ok {
			add(artifactSpecsFromExpr(e, display))
		}
	}
	for _, o := range n.Outputs {
		if o.Value != nil {
			add(artifactSpecsFromExpr(*o.Value, o.Name))
		}
	}
	return out
}

// --- edges, needs, finalisation ---------------------------------------------

func (l *lowerer) collectEdges(r *eusocia.Region) {
	if r == nil {
		return
	}
	for _, e := range r.Edges {
		if e.Kind != eusocia.EdgeMention {
			l.edges = append(l.edges, e)
		}
	}
	for i := range r.Children {
		l.collectEdges(&r.Children[i])
	}
}

func (l *lowerer) resolveEntity(name string) []string {
	if name == "" {
		return nil
	}
	if l.usedJobIDs[name] {
		return []string{name}
	}
	if ids, ok := l.fullJobs[name]; ok {
		return append([]string(nil), ids...)
	}
	if ids, ok := l.labelJobs[name]; ok {
		return append([]string(nil), ids...)
	}
	if ids, ok := l.shortJobs[name]; ok {
		return append([]string(nil), ids...)
	}
	if sid := sanitizeJobID(name); l.usedJobIDs[sid] {
		return []string{sid}
	}
	if ids, ok := l.labelJobs[sanitizeJobID(name)]; ok {
		return append([]string(nil), ids...)
	}
	// Suffix match against full entity ids, in registration order.
	for _, full := range l.fullOrder {
		if strings.HasSuffix(full, "."+name) {
			return append([]string(nil), l.fullJobs[full]...)
		}
	}
	return nil
}

func (l *lowerer) addNeed(fromJobID, toJobID string) {
	if fromJobID == "" || toJobID == "" || fromJobID == toJobID {
		return
	}
	for i, b := range l.builders {
		if b.job.ID == toJobID {
			if !containsString(b.job.Needs, fromJobID) {
				l.builders[i].job.Needs = append(l.builders[i].job.Needs, fromJobID)
			}
			return
		}
	}
}

func (l *lowerer) resolveNeeds() {
	for _, e := range l.edges {
		fromJobs := l.resolveEntity(e.From.Node)
		toJobs := l.resolveEntity(e.To.Node)
		for _, to := range toJobs {
			for _, from := range fromJobs {
				l.addNeed(from, to)
			}
		}
	}
	for _, p := range l.pending {
		fromJobs := l.resolveEntity(p.dep)
		toJobs := l.resolveEntity(p.toEntity)
		for _, to := range toJobs {
			for _, from := range fromJobs {
				l.addNeed(from, to)
			}
		}
	}
	for _, b := range l.builders {
		needs := make([]string, 0, len(b.job.Needs))
		for _, n := range b.job.Needs {
			if n != b.job.ID && l.usedJobIDs[n] {
				needs = append(needs, n)
			}
		}
		sort.Strings(needs)
		b.job.Needs = dedupeStrings(needs)
	}
}

// finalize inserts cache steps at the head of each job's steps,
// derives runs-on from the matrix when no explicit runner was
// declared, syncs alias fields, and orders jobs topologically
// (stably, by creation order) so dependencies are listed first.
func (l *lowerer) finalize() {
	for _, b := range l.builders {
		// Cache steps precede the job's own steps (the emitter adds
		// the checkout step in front of everything).
		var cacheSteps []Step
		var allPaths []string
		var keys []string
		for _, spec := range b.caches {
			with := make(map[string]string, 2)
			if spec.Key != "" {
				with["key"] = spec.Key
				keys = append(keys, spec.Key)
			}
			if len(spec.Paths) > 0 {
				with["path"] = strings.Join(spec.Paths, "\n")
				allPaths = append(allPaths, spec.Paths...)
			}
			if len(with) == 0 {
				continue
			}
			cacheSteps = append(cacheSteps, Step{
				Name: "Cache",
				Uses: cacheAction,
				With: with,
			})
		}
		if len(cacheSteps) > 0 {
			b.job.Steps = append(cacheSteps, b.job.Steps...)
		}
		if b.job.Steps == nil {
			b.job.Steps = []Step{}
		}
		b.job.CachePaths = dedupeStrings(allPaths)
		if len(keys) == 1 {
			b.job.CacheKey = keys[0]
		} else if len(keys) > 1 {
			b.job.CacheKey = strings.Join(keys, "-")
		}

		if b.explicitRunsOn != "" {
			b.job.RunsOn = b.explicitRunsOn
		} else if axis := firstNonEmpty(matrixAxis(b.job.Matrix, "runner", "runs-on", "runs_on")); axis != "" {
			b.job.RunsOn = "${{ matrix." + axis + " }}"
		} else if axis := firstNonEmpty(matrixAxis(b.job.Matrix, "os")); axis != "" {
			if vals := b.job.Matrix[axis]; len(vals) == 1 {
				b.job.RunsOn = mapOS(vals[0])
			} else {
				b.job.RunsOn = "${{ matrix." + axis + " }}"
			}
		} else {
			b.job.RunsOn = "ubuntu-latest"
		}
		if len(b.job.Matrix) == 0 {
			b.job.Matrix = nil
		}

		// Sync aliases.
		b.job.Runner = b.job.RunsOn
		b.job.Condition = b.job.If
		b.job.ContainerImage = b.job.Container
		b.job.StrategyMatrix = b.job.Matrix
		for i := range b.job.Steps {
			b.job.Steps[i].Condition = b.job.Steps[i].If
			if b.job.Steps[i].Run != "" {
				b.job.Steps[i].Command = b.job.Steps[i].Run
			} else if b.job.Steps[i].Command != "" {
				b.job.Steps[i].Run = b.job.Steps[i].Command
			}
		}
	}

	l.builders = l.topoOrder(l.builders)
}

func matrixAxis(m map[string][]string, names ...string) string {
	for _, name := range names {
		if _, ok := m[name]; ok {
			return name
		}
	}
	return ""
}

func (l *lowerer) topoOrder(builders []*jobBuilder) []*jobBuilder {
	picked := make([]bool, len(builders))
	done := make(map[string]bool)
	ordered := make([]*jobBuilder, 0, len(builders))
	for len(ordered) < len(builders) {
		progressed := false
		for i, b := range builders {
			if picked[i] {
				continue
			}
			ready := true
			for _, need := range b.job.Needs {
				if l.usedJobIDs[need] && !done[need] {
					ready = false
					break
				}
			}
			if ready {
				picked[i] = true
				done[b.job.ID] = true
				ordered = append(ordered, b)
				progressed = true
				break
			}
		}
		if progressed {
			continue
		}
		// Dependency cycle (invalid IR): break it deterministically
		// by creation order rather than looping forever.
		for i, b := range builders {
			if !picked[i] {
				picked[i] = true
				done[b.job.ID] = true
				ordered = append(ordered, b)
				break
			}
		}
	}
	return ordered
}

func (l *lowerer) jobs() []Job {
	out := make([]Job, 0, len(l.builders))
	for _, b := range l.builders {
		out = append(out, b.job)
	}
	return out
}
