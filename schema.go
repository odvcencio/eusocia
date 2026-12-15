package eusocia

// Schema is the static schema of a dialect: its named types and kinds.
type Schema struct {
	Types map[string]TypeSpec `json:"types,omitempty"`
	Kinds map[string]KindSpec `json:"kinds,omitempty"`
}

// TypeSpec describes a named type in a dialect schema.
type TypeSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Fields      map[string]Type `json:"fields,omitempty"`
}

// KindSpec describes one node kind: its attributes, children, ports,
// effects, and which generic controls it supports.
type KindSpec struct {
	Description   string               `json:"description,omitempty"`
	RequiresLabel bool                 `json:"requires_label"`
	Attributes    map[string]AttrSpec  `json:"attributes,omitempty"`
	Children      map[string]ChildSpec `json:"children,omitempty"`
	Inputs        []PortSpec           `json:"inputs,omitempty"`
	Outputs       []PortSpec           `json:"outputs,omitempty"`
	Effects       []Effect             `json:"effects,omitempty"`
	Controls      ControlSet           `json:"controls"`
}

// AttrSpec describes one node attribute.
type AttrSpec struct {
	Type        Type     `json:"type"`
	Required    bool     `json:"required"`
	Default     *Value   `json:"default,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Description string   `json:"description,omitempty"`
	Deprecated  string   `json:"deprecated,omitempty"`
}

// ChildSpec constrains how many child nodes of a kind may appear.
type ChildSpec struct {
	Kind KindRef `json:"kind"`
	Min  int     `json:"min"`
	Max  int     `json:"max"`
}

// PortSpec describes one input or output port of a kind.
type PortSpec struct {
	Name     string `json:"name"`
	Type     Type   `json:"type"`
	Required bool   `json:"required"`
}

// ControlSet records which generic IR controls a kind supports.
type ControlSet struct {
	Timeout   bool `json:"timeout"`
	Retry     bool `json:"retry"`
	Budget    bool `json:"budget"`
	Cache     bool `json:"cache"`
	Condition bool `json:"condition"`
}

// KindBuilder is a fluent builder for a KindSpec. The kind name passed to
// NewKind is the key under which the built spec is registered in a Schema.
type KindBuilder struct {
	name string
	spec KindSpec
}

// NewKind starts building a node kind with the given name.
func NewKind(name string) *KindBuilder {
	return &KindBuilder{
		name: name,
		spec: KindSpec{
			Attributes: make(map[string]AttrSpec),
			Children:   make(map[string]ChildSpec),
		},
	}
}

// Name returns the kind name passed to NewKind.
func (b *KindBuilder) Name() string {
	if b == nil {
		return ""
	}
	return b.name
}

func (b *KindBuilder) ensureMaps() {
	if b.spec.Attributes == nil {
		b.spec.Attributes = make(map[string]AttrSpec)
	}
	if b.spec.Children == nil {
		b.spec.Children = make(map[string]ChildSpec)
	}
}

// Describe sets the kind description.
func (b *KindBuilder) Describe(description string) *KindBuilder {
	b.spec.Description = description
	return b
}

// Label sets whether the kind requires a label.
func (b *KindBuilder) Label(required bool) *KindBuilder {
	b.spec.RequiresLabel = required
	return b
}

// Require adds a required attribute.
func (b *KindBuilder) Require(name string, t Type, description string) *KindBuilder {
	b.ensureMaps()
	b.spec.Attributes[name] = AttrSpec{Type: t, Required: true, Description: description}
	return b
}

// Optional adds an optional attribute with the given default.
func (b *KindBuilder) Optional(name string, t Type, def *Value, description string) *KindBuilder {
	b.ensureMaps()
	b.spec.Attributes[name] = AttrSpec{Type: t, Required: false, Default: def, Description: description}
	return b
}

// Child allows min..max children of the given kind. Children are keyed by
// the child kind name (or dialect when the name is empty).
func (b *KindBuilder) Child(kind KindRef, min, max int) *KindBuilder {
	b.ensureMaps()
	key := kind.Name
	if key == "" {
		key = kind.Dialect
	}
	if key == "" {
		key = "child"
	}
	b.spec.Children[key] = ChildSpec{Kind: kind, Min: min, Max: max}
	return b
}

// Input adds an input port.
func (b *KindBuilder) Input(name string, t Type) *KindBuilder {
	b.spec.Inputs = append(b.spec.Inputs, PortSpec{Name: name, Type: t})
	return b
}

// Output adds an output port.
func (b *KindBuilder) Output(name string, t Type) *KindBuilder {
	b.spec.Outputs = append(b.spec.Outputs, PortSpec{Name: name, Type: t})
	return b
}

// Effects adds effects emitted by the kind.
func (b *KindBuilder) Effects(effects ...Effect) *KindBuilder {
	b.spec.Effects = append(b.spec.Effects, effects...)
	return b
}

// AllControls enables every generic control for the kind.
func (b *KindBuilder) AllControls() *KindBuilder {
	b.spec.Controls = ControlSet{Timeout: true, Retry: true, Budget: true, Cache: true, Condition: true}
	return b
}

// Build returns the built KindSpec.
func (b *KindBuilder) Build() KindSpec {
	if b == nil {
		return KindSpec{
			Attributes: make(map[string]AttrSpec),
			Children:   make(map[string]ChildSpec),
		}
	}
	b.ensureMaps()
	return b.spec
}
