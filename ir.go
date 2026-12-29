package eusocia

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

// IRVersion is the version of the canonical eusocia IR.
const IRVersion = "eusocia.ir/v1"

// RegionKind is the kind of a Region.
type RegionKind string

// Region kinds.
const (
	RegionGraph    RegionKind = "graph"
	RegionStage    RegionKind = "stage"
	RegionParallel RegionKind = "parallel"
	RegionGroup    RegionKind = "group"
	RegionMatrix   RegionKind = "matrix"
	RegionScatter  RegionKind = "scatter"
	RegionRace     RegionKind = "race"
	RegionLoop     RegionKind = "loop"
	RegionSeq      RegionKind = "seq"
)

// EdgeKind is the kind of an Edge.
type EdgeKind string

// Edge kinds.
const (
	EdgeRequiresSuccess EdgeKind = "requires_success"
	EdgeData            EdgeKind = "data"
	EdgePipe            EdgeKind = "pipe"
	EdgeConditional     EdgeKind = "conditional"
	// EdgeMention means that To names an output of From in a string, or in
	// what a gate requires. From is done first, but its output is not the
	// input of To. Exports leave these edges out.
	EdgeMention EdgeKind = "mention"
)

// DialectRef identifies a dialect and its version.
type DialectRef struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Origin is a source span. Origins are formatting information only and
// never contribute to SemanticHash.
type Origin struct {
	File      string `json:"file,omitempty"`
	StartLine uint32 `json:"start_line,omitempty"`
	StartCol  uint32 `json:"start_col,omitempty"`
	EndLine   uint32 `json:"end_line,omitempty"`
	EndCol    uint32 `json:"end_col,omitempty"`
}

// Parameter is one typed input parameter of an IR program.
type Parameter struct {
	Name    string `json:"name"`
	Type    Type   `json:"type"`
	Default *Value `json:"default,omitempty"`
	Origin  Origin `json:"origin"`
}

// Metadata describes an IR program. SourceDigest is a digest of the
// source text and never contributes to SemanticHash.
type Metadata struct {
	Name         string            `json:"name"`
	SourceDigest string            `json:"source_digest,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
}

// IR is the one typed eusocia intermediate representation that every
// dialect and target compiles to and from.
type IR struct {
	Version   string           `json:"version"`
	Dialects  []DialectRef     `json:"dialects,omitempty"`
	Inputs    []Parameter      `json:"inputs,omitempty"`
	Root      Region           `json:"root"`
	Lifecycle *LifecycleConfig `json:"lifecycle,omitempty"`
	Telemetry *TelemetryConfig `json:"telemetry,omitempty"`
	Metadata  Metadata         `json:"metadata"`
}

// Region is a graph, stage, parallel, group, matrix, scatter, race, or
// loop region. Collection is set for matrix/scatter/for regions, MaxBound
// bounds scatter/loop cardinality, and Seed/Yield/ExitCond carry loop and
// reduction expressions.
type Region struct {
	ID      string     `json:"id"`
	Kind    RegionKind `json:"kind"`
	Label   string     `json:"label,omitempty"`
	BindVar string     `json:"bind_var,omitempty"`
	Nodes   []Node     `json:"nodes,omitempty"`
	Edges   []Edge     `json:"edges,omitempty"`
	// Reads say which step a value comes from where Edges do not, because
	// nothing waits for it: a value from the round before in a loop, one that
	// is never there in time, or one that decides whether a loop ends.
	Reads      []Edge      `json:"reads,omitempty"`
	Children   []Region    `json:"children,omitempty"`
	Controls   Controls    `json:"controls"`
	Config     []Attribute `json:"config,omitempty"`
	Exports    []Output    `json:"exports,omitempty"`
	Collection *Expr       `json:"collection,omitempty"`
	MaxBound   int         `json:"max_bound,omitempty"`
	Seed       *Expr       `json:"seed,omitempty"`
	Yield      *Expr       `json:"yield,omitempty"`
	ExitCond   *Expr       `json:"exit_cond,omitempty"`
}

// Node is one typed invocation in a Region.
type Node struct {
	ID       string      `json:"id"`
	Kind     KindRef     `json:"kind"`
	Label    string      `json:"label,omitempty"`
	RegionID string      `json:"region_id,omitempty"`
	Inputs   []Binding   `json:"inputs,omitempty"`
	Outputs  []Output    `json:"outputs,omitempty"`
	Config   []Attribute `json:"config,omitempty"`
	Controls Controls    `json:"controls"`
	Claims   []Claim     `json:"claims,omitempty"`
	Effects  []Effect    `json:"effects,omitempty"`
	Origin   Origin      `json:"origin"`
	// SchemaDigest binds action cache entries to a non-core kind's static
	// schema. Like source location, this does not change the plan hash.
	SchemaDigest string `json:"schema_digest,omitempty"`
}

// KindRef identifies a node kind within a dialect.
type KindRef struct {
	Dialect string `json:"dialect"`
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// Binding binds an input port to an expression.
type Binding struct {
	Port  string `json:"port"`
	Value Expr   `json:"value"`
}

// Output is a named, typed node or region output.
type Output struct {
	Name  string `json:"name"`
	Type  Type   `json:"type"`
	Value *Expr  `json:"value,omitempty"`
}

// Attribute is a named configuration expression on a node.
type Attribute struct {
	Name  string `json:"name"`
	Value Expr   `json:"value"`
}

// Endpoint addresses one port of one node.
type Endpoint struct {
	Node string `json:"node"`
	Port string `json:"port"`
}

// Edge connects two endpoints with an EdgeKind and an optional guard.
type Edge struct {
	From   Endpoint `json:"from"`
	To     Endpoint `json:"to"`
	Kind   EdgeKind `json:"kind"`
	Guard  *Expr    `json:"guard,omitempty"`
	Origin Origin   `json:"origin"`
}

// Controls are the generic controls attachable to nodes and regions.
type Controls struct {
	Timeout     *time.Duration `json:"timeout,omitempty"`
	Retry       *RetryPolicy   `json:"retry,omitempty"`
	Cache       *CachePolicy   `json:"cache,omitempty"`
	Budget      *Money         `json:"budget,omitempty"`
	Concurrency *int           `json:"concurrency,omitempty"`
	Condition   *Expr          `json:"condition,omitempty"`
}

// RetryPolicy bounds retries: AdditionalAttempts is the number of retries
// after the first attempt, InitialBackoff is the first delay, and
// Fallback optionally invokes another kind instead.
type RetryPolicy struct {
	AdditionalAttempts uint32        `json:"additional_attempts"`
	InitialBackoff     time.Duration `json:"initial_backoff"`
	Fallback           *Invocation   `json:"fallback,omitempty"`
}

// CachePolicy describes cache key expressions and cached paths.
type CachePolicy struct {
	Key   []Expr   `json:"key,omitempty"`
	Paths []string `json:"paths,omitempty"`
}

// Invocation is a fallback invocation of a kind with configuration.
type Invocation struct {
	Callee KindRef     `json:"callee"`
	Config []Attribute `json:"config,omitempty"`
}

// Claim is an entity claim: a path/symbol accessed in a given mode (for
// example "read" or "write").
type Claim struct {
	Path   string `json:"path"`
	Symbol string `json:"symbol,omitempty"`
	Mode   string `json:"mode"`
}

// Effect is a named side effect of a node kind.
type Effect string

// SemanticHash returns a deterministic SHA-256 hex digest over the
// canonical JSON of the semantic fields of ir only. Origin spans and
// Metadata.SourceDigest are excluded, so formatting, comments, and
// whitespace never change the hash, and unordered collections (dialects,
// inputs, nodes, edges, config attributes, claims, effects, maps, ...) are
// sorted deterministically before hashing. The exception is RegionSeq
// regions, whose node and child order is sequential and therefore
// semantic and preserved. The receiver is not mutated.
func (ir *IR) SemanticHash() (string, error) {
	if ir == nil {
		return "", fmt.Errorf("eusocia: semantic hash: nil IR")
	}
	sem := cloneSemanticIR(ir)
	canonical, err := json.Marshal(sem)
	if err != nil {
		return "", fmt.Errorf("eusocia: semantic hash: marshal canonical IR: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

func cloneSemanticIR(ir *IR) IR {
	out := IR{
		Version:   ir.Version,
		Root:      cloneSemanticRegion(ir.Root),
		Metadata:  Metadata{Name: ir.Metadata.Name},
		Lifecycle: cloneSemanticLifecycle(ir.Lifecycle),
		Telemetry: cloneSemanticTelemetry(ir.Telemetry),
	}
	if len(ir.Dialects) > 0 {
		out.Dialects = sortSemanticByJSON(cloneDialects(ir.Dialects))
	}
	if len(ir.Inputs) > 0 {
		params := make([]Parameter, 0, len(ir.Inputs))
		for _, p := range ir.Inputs {
			params = append(params, cloneSemanticParameter(p))
		}
		out.Inputs = sortSemanticByJSON(params)
	}
	if len(ir.Metadata.Labels) > 0 {
		out.Metadata.Labels = make(map[string]string, len(ir.Metadata.Labels))
		for k, v := range ir.Metadata.Labels {
			out.Metadata.Labels[k] = v
		}
	}
	// SourceDigest is intentionally dropped.
	return out
}

func cloneDialects(in []DialectRef) []DialectRef {
	out := make([]DialectRef, len(in))
	copy(out, in)
	return out
}

func cloneSemanticParameter(p Parameter) Parameter {
	out := Parameter{
		Name: p.Name,
		Type: cloneSemanticType(p.Type),
		// Origin intentionally dropped.
	}
	if p.Default != nil {
		def := cloneSemanticValue(*p.Default)
		out.Default = &def
	}
	return out
}

func cloneSemanticLifecycle(l *LifecycleConfig) *LifecycleConfig {
	if l == nil {
		return nil
	}
	out := *l
	if l.SunsetAfter != nil {
		v := *l.SunsetAfter
		out.SunsetAfter = &v
	}
	if l.Retention != nil {
		r := *l.Retention
		out.Retention = &r
	}
	return &out
}

func cloneSemanticTelemetry(c *TelemetryConfig) *TelemetryConfig {
	if c == nil {
		return nil
	}
	out := *c
	if c.SlowStepWarn != nil {
		v := *c.SlowStepWarn
		out.SlowStepWarn = &v
	}
	if len(c.Tags) > 0 {
		out.Tags = make(map[string]string, len(c.Tags))
		for k, v := range c.Tags {
			out.Tags[k] = v
		}
	} else {
		out.Tags = nil
	}
	return &out
}

func cloneSemanticRegion(r Region) Region {
	out := Region{
		ID:         r.ID,
		Kind:       r.Kind,
		Label:      r.Label,
		BindVar:    r.BindVar,
		Controls:   cloneSemanticControls(r.Controls),
		Collection: cloneSemanticExprPtr(r.Collection),
		MaxBound:   r.MaxBound,
		Seed:       cloneSemanticExprPtr(r.Seed),
		Yield:      cloneSemanticExprPtr(r.Yield),
		ExitCond:   cloneSemanticExprPtr(r.ExitCond),
	}
	if len(r.Nodes) > 0 {
		nodes := make([]Node, 0, len(r.Nodes))
		for _, n := range r.Nodes {
			nodes = append(nodes, cloneSemanticNode(n))
		}
		if r.Kind == RegionSeq {
			// Sequential order is semantic: preserve node order.
			out.Nodes = nodes
		} else {
			out.Nodes = sortSemanticByJSON(nodes)
		}
	}
	if len(r.Edges) > 0 {
		edges := make([]Edge, 0, len(r.Edges))
		for _, e := range r.Edges {
			edges = append(edges, cloneSemanticEdge(e))
		}
		out.Edges = sortSemanticByJSON(edges)
	}
	for _, e := range r.Reads {
		out.Reads = append(out.Reads, cloneSemanticEdge(e)) // in order of preference
	}
	if len(r.Children) > 0 {
		children := make([]Region, 0, len(r.Children))
		for _, ch := range r.Children {
			children = append(children, cloneSemanticRegion(ch))
		}
		if r.Kind == RegionSeq {
			// Sequential order is semantic: preserve child order.
			out.Children = children
		} else {
			out.Children = sortSemanticByJSON(children)
		}
	}
	if len(r.Exports) > 0 {
		exports := make([]Output, 0, len(r.Exports))
		for _, o := range r.Exports {
			exports = append(exports, cloneSemanticOutput(o))
		}
		out.Exports = sortSemanticByJSON(exports)
	}
	if len(r.Config) > 0 {
		config := make([]Attribute, 0, len(r.Config))
		for _, a := range r.Config {
			config = append(config, cloneSemanticAttribute(a))
		}
		out.Config = sortSemanticByJSON(config)
	}
	return out
}

func cloneSemanticNode(n Node) Node {
	out := Node{
		ID:       n.ID,
		Kind:     n.Kind,
		Label:    n.Label,
		RegionID: n.RegionID,
		Controls: cloneSemanticControls(n.Controls),
		// Origin and SchemaDigest intentionally dropped.
	}
	if len(n.Inputs) > 0 {
		inputs := make([]Binding, 0, len(n.Inputs))
		for _, b := range n.Inputs {
			inputs = append(inputs, cloneSemanticBinding(b))
		}
		out.Inputs = sortSemanticByJSON(inputs)
	}
	if len(n.Outputs) > 0 {
		outputs := make([]Output, 0, len(n.Outputs))
		for _, o := range n.Outputs {
			outputs = append(outputs, cloneSemanticOutput(o))
		}
		out.Outputs = sortSemanticByJSON(outputs)
	}
	if len(n.Config) > 0 {
		config := make([]Attribute, 0, len(n.Config))
		for _, a := range n.Config {
			config = append(config, cloneSemanticAttribute(a))
		}
		out.Config = sortSemanticByJSON(config)
	}
	if len(n.Claims) > 0 {
		claims := make([]Claim, len(n.Claims))
		copy(claims, n.Claims)
		out.Claims = sortSemanticByJSON(claims)
	}
	if len(n.Effects) > 0 {
		effects := make([]Effect, len(n.Effects))
		copy(effects, n.Effects)
		out.Effects = sortSemanticByJSON(effects)
	}
	return out
}

func cloneSemanticAttribute(a Attribute) Attribute {
	return Attribute{Name: a.Name, Value: cloneSemanticExpr(a.Value)}
}

func cloneSemanticBinding(b Binding) Binding {
	return Binding{Port: b.Port, Value: cloneSemanticExpr(b.Value)}
}

func cloneSemanticOutput(o Output) Output {
	out := Output{Name: o.Name, Type: cloneSemanticType(o.Type)}
	if o.Value != nil {
		out.Value = cloneSemanticExprPtr(o.Value)
	}
	return out
}

func cloneSemanticEdge(e Edge) Edge {
	return Edge{
		From:  e.From,
		To:    e.To,
		Kind:  e.Kind,
		Guard: cloneSemanticExprPtr(e.Guard),
		// Origin intentionally dropped.
	}
}

func cloneSemanticControls(c Controls) Controls {
	out := Controls{
		Condition: cloneSemanticExprPtr(c.Condition),
	}
	if c.Timeout != nil {
		v := *c.Timeout
		out.Timeout = &v
	}
	if c.Budget != nil {
		v := *c.Budget
		out.Budget = &v
	}
	if c.Concurrency != nil {
		v := *c.Concurrency
		out.Concurrency = &v
	}
	if c.Retry != nil {
		out.Retry = cloneSemanticRetry(c.Retry)
	}
	if c.Cache != nil {
		out.Cache = cloneSemanticCache(c.Cache)
	}
	return out
}

func cloneSemanticRetry(r *RetryPolicy) *RetryPolicy {
	out := &RetryPolicy{
		AdditionalAttempts: r.AdditionalAttempts,
		InitialBackoff:     r.InitialBackoff,
	}
	if r.Fallback != nil {
		out.Fallback = cloneSemanticInvocation(r.Fallback)
	}
	return out
}

func cloneSemanticCache(c *CachePolicy) *CachePolicy {
	out := &CachePolicy{}
	if len(c.Key) > 0 {
		// Key expression order is significant and preserved.
		out.Key = make([]Expr, 0, len(c.Key))
		for _, e := range c.Key {
			out.Key = append(out.Key, cloneSemanticExpr(e))
		}
	}
	if len(c.Paths) > 0 {
		out.Paths = make([]string, len(c.Paths))
		copy(out.Paths, c.Paths)
		sort.Strings(out.Paths)
	}
	return out
}

func cloneSemanticInvocation(inv *Invocation) *Invocation {
	out := &Invocation{Callee: inv.Callee}
	if len(inv.Config) > 0 {
		config := make([]Attribute, 0, len(inv.Config))
		for _, a := range inv.Config {
			config = append(config, cloneSemanticAttribute(a))
		}
		out.Config = sortSemanticByJSON(config)
	}
	return out
}

func cloneSemanticType(t Type) Type {
	out := Type{Kind: t.Kind, Name: t.Name}
	if t.Elem != nil {
		e := cloneSemanticType(*t.Elem)
		out.Elem = &e
	}
	if t.Error != nil {
		e := cloneSemanticType(*t.Error)
		out.Error = &e
	}
	if len(t.Fields) > 0 {
		out.Fields = make(map[string]Type, len(t.Fields))
		for k, v := range t.Fields {
			out.Fields[k] = cloneSemanticType(v)
		}
	}
	return out
}

func cloneSemanticValue(v Value) Value {
	out := v
	out.Money = v.Money
	if len(v.List) > 0 {
		out.List = make([]Value, 0, len(v.List))
		for _, item := range v.List {
			out.List = append(out.List, cloneSemanticValue(item))
		}
	} else {
		out.List = nil
	}
	if len(v.Map) > 0 {
		out.Map = make(map[string]Value, len(v.Map))
		for k, item := range v.Map {
			out.Map[k] = cloneSemanticValue(item)
		}
	} else {
		out.Map = nil
	}
	return out
}

func cloneSemanticExpr(e Expr) Expr {
	out := e
	if e.Literal != nil {
		lit := cloneSemanticValue(*e.Literal)
		out.Literal = &lit
	}
	if e.Left != nil {
		left := cloneSemanticExpr(*e.Left)
		out.Left = &left
	}
	if e.Right != nil {
		right := cloneSemanticExpr(*e.Right)
		out.Right = &right
	}
	if len(e.Args) > 0 {
		// Argument order is significant and preserved.
		out.Args = make([]Expr, 0, len(e.Args))
		for _, a := range e.Args {
			out.Args = append(out.Args, cloneSemanticExpr(a))
		}
	} else {
		out.Args = nil
	}
	if len(e.NamedArgs) > 0 {
		out.NamedArgs = make(map[string]Expr, len(e.NamedArgs))
		for k, v := range e.NamedArgs {
			out.NamedArgs[k] = cloneSemanticExpr(v)
		}
	} else {
		out.NamedArgs = nil
	}
	if len(e.List) > 0 {
		// List order is significant and preserved.
		out.List = make([]Expr, 0, len(e.List))
		for _, item := range e.List {
			out.List = append(out.List, cloneSemanticExpr(item))
		}
	} else {
		out.List = nil
	}
	if len(e.Record) > 0 {
		out.Record = make(map[string]Expr, len(e.Record))
		for k, v := range e.Record {
			out.Record[k] = cloneSemanticExpr(v)
		}
	} else {
		out.Record = nil
	}
	return out
}

func cloneSemanticExprPtr(e *Expr) *Expr {
	if e == nil {
		return nil
	}
	v := cloneSemanticExpr(*e)
	return &v
}

// sortSemanticByJSON sorts a freshly cloned slice by the canonical JSON
// of each element, giving unordered semantic collections a deterministic
// order regardless of their source order.
func sortSemanticByJSON[T any](items []T) []T {
	if len(items) < 2 {
		return items
	}
	type keyed struct {
		key  string
		item T
	}
	wrapped := make([]keyed, len(items))
	for i, item := range items {
		data, err := json.Marshal(item)
		var key string
		if err != nil {
			key = fmt.Sprintf("%#v", item)
		} else {
			key = string(data)
		}
		wrapped[i] = keyed{key: key, item: item}
	}
	sort.SliceStable(wrapped, func(i, j int) bool {
		return wrapped[i].key < wrapped[j].key
	})
	for i := range wrapped {
		items[i] = wrapped[i].item
	}
	return items
}
