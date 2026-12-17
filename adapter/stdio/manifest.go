// Package stdio implements the BYO out-of-process language runtime
// adapter ABI v1 (eusocia.adapter/v1): static manifest/lockfile handling
// and the NDJSON stdin/stdout protocol spoken with a pinned adapter
// binary.
//
// Installing or loading an adapter manifest never executes adapter code:
// ManifestDialect converts the static JSON description into an
// eusocia.Schema purely in memory. Code only runs when a Runner invokes
// a SHA-256-pinned binary from the lockfile.
package stdio

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
)

// LoadManifest reads and validates an adapter manifest JSON file.
func LoadManifest(path string) (eusocia.AdapterManifest, error) {
	f, err := os.Open(path)
	if err != nil {
		return eusocia.AdapterManifest{}, fmt.Errorf("eusocia stdio: load manifest %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	m, err := DecodeManifest(f)
	if err != nil {
		return eusocia.AdapterManifest{}, fmt.Errorf("eusocia stdio: load manifest %q: %w", path, err)
	}
	return m, nil
}

// DecodeManifest reads and validates one adapter manifest from r. It
// requires Version == eusocia.AdapterVersion and non-empty Name and
// Dialect, and rejects trailing data after the JSON document.
func DecodeManifest(r io.Reader) (eusocia.AdapterManifest, error) {
	if r == nil {
		return eusocia.AdapterManifest{}, fmt.Errorf("eusocia stdio: decode manifest: nil reader")
	}
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var m eusocia.AdapterManifest
	if err := dec.Decode(&m); err != nil {
		return eusocia.AdapterManifest{}, fmt.Errorf("eusocia stdio: decode manifest: %w", err)
	}
	if err := ensureNoTrailing(dec, "manifest"); err != nil {
		return eusocia.AdapterManifest{}, err
	}
	if err := ValidateManifest(m); err != nil {
		return eusocia.AdapterManifest{}, err
	}
	return m, nil
}

// ValidateManifest checks the ABI version and required identity fields
// of an adapter manifest. It also rejects empty or duplicate kind
// names, empty or duplicate attribute names, and empty or duplicate
// port names (within a kind's inputs and within its outputs).
// Names are compared after trimming surrounding whitespace.
func ValidateManifest(m eusocia.AdapterManifest) error {
	if strings.TrimSpace(m.Version) != eusocia.AdapterVersion {
		return fmt.Errorf("eusocia stdio: validate manifest: unsupported version %q, want %q", m.Version, eusocia.AdapterVersion)
	}
	if strings.TrimSpace(m.Name) == "" {
		return fmt.Errorf("eusocia stdio: validate manifest: empty name")
	}
	if strings.TrimSpace(m.Dialect) == "" {
		return fmt.Errorf("eusocia stdio: validate manifest: empty dialect")
	}
	seenKinds := make(map[string]struct{}, len(m.Kinds))
	for _, k := range m.Kinds {
		kindName := strings.TrimSpace(k.Name)
		if kindName == "" {
			return fmt.Errorf("eusocia stdio: validate manifest: empty kind name")
		}
		if _, dup := seenKinds[kindName]; dup {
			return fmt.Errorf("eusocia stdio: validate manifest: duplicate kind name %q", kindName)
		}
		seenKinds[kindName] = struct{}{}

		seenAttrs := make(map[string]struct{}, len(k.Attributes))
		for attrName := range k.Attributes {
			name := strings.TrimSpace(attrName)
			if name == "" {
				return fmt.Errorf("eusocia stdio: validate manifest: empty attribute name for kind %q", kindName)
			}
			if _, dup := seenAttrs[name]; dup {
				return fmt.Errorf("eusocia stdio: validate manifest: duplicate attribute name %q for kind %q", name, kindName)
			}
			seenAttrs[name] = struct{}{}
		}

		for _, ports := range []struct {
			direction string
			ports     []eusocia.AdapterPortManifest
		}{
			{"input", k.Inputs},
			{"output", k.Outputs},
		} {
			seenPorts := make(map[string]struct{}, len(ports.ports))
			for _, p := range ports.ports {
				name := strings.TrimSpace(p.Name)
				if name == "" {
					return fmt.Errorf("eusocia stdio: validate manifest: empty %s port name for kind %q", ports.direction, kindName)
				}
				if _, dup := seenPorts[name]; dup {
					return fmt.Errorf("eusocia stdio: validate manifest: duplicate %s port name %q for kind %q", ports.direction, name, kindName)
				}
				seenPorts[name] = struct{}{}
			}
		}
	}
	return nil
}

func ensureNoTrailing(dec *json.Decoder, what string) error {
	var extra any
	if err := dec.Decode(&extra); err != nil {
		if err == io.EOF {
			return nil
		}
		return fmt.Errorf("eusocia stdio: decode %s: trailing data: %w", what, err)
	}
	return fmt.Errorf("eusocia stdio: decode %s: trailing data after JSON document", what)
}

// manifestDialect is an eusocia.Dialect backed solely by a static
// AdapterManifest. It holds no reference to any executable.
type manifestDialect struct {
	id     eusocia.DialectRef
	schema eusocia.Schema
}

// ID returns the dialect identity from the manifest.
func (d *manifestDialect) ID() eusocia.DialectRef { return d.id }

func (d *manifestDialect) Schema() eusocia.Schema { return cloneSchema(d.schema) }

// ManifestDialect converts a static adapter manifest into an
// eusocia.Dialect whose Schema() is built purely from the manifest's
// JSON kinds, attributes, ports, and effects. No adapter code is run.
//
// Attribute and port type strings are parsed with ParseType. An
// unparsable type string degrades to a nominal type preserving the raw
// text (never to executable behaviour); LoadManifest/DecodeManifest
// remain the validation gate for version/name/dialect.
func ManifestDialect(m eusocia.AdapterManifest) eusocia.Dialect {
	schema := eusocia.Schema{Kinds: make(map[string]eusocia.KindSpec, len(m.Kinds))}
	for _, k := range m.Kinds {
		name := strings.TrimSpace(k.Name)
		if name == "" {
			continue
		}
		spec := eusocia.KindSpec{
			Description:   k.Description,
			RequiresLabel: k.RequiresLabel,
		}
		if len(k.Attributes) > 0 {
			spec.Attributes = make(map[string]eusocia.AttrSpec, len(k.Attributes))
			for attrName, a := range k.Attributes {
				spec.Attributes[strings.TrimSpace(attrName)] = eusocia.AttrSpec{
					Type:        manifestType(a.Type),
					Required:    a.Required,
					Description: a.Description,
					Deprecated:  a.Deprecated,
				}
			}
		}
		for _, p := range k.Inputs {
			spec.Inputs = append(spec.Inputs, eusocia.PortSpec{
				Name: strings.TrimSpace(p.Name), Type: manifestType(p.Type), Required: p.Required,
			})
		}
		for _, p := range k.Outputs {
			spec.Outputs = append(spec.Outputs, eusocia.PortSpec{
				Name: strings.TrimSpace(p.Name), Type: manifestType(p.Type), Required: p.Required,
			})
		}
		if len(k.Effects) > 0 {
			spec.Effects = append(spec.Effects, k.Effects...)
		}
		schema.Kinds[name] = spec
	}
	return &manifestDialect{
		id: eusocia.DialectRef{
			Name:    strings.TrimSpace(m.Dialect),
			Version: strings.TrimSpace(m.DialectVersion),
		},
		schema: schema,
	}
}

func manifestType(text string) eusocia.Type {
	t, err := ParseType(text)
	if err != nil {
		raw := strings.TrimSpace(text)
		if raw == "" {
			return eusocia.Type{Kind: eusocia.TypeString}
		}
		// Preserve unknown text as a nominal type rather than failing
		// the (error-free) ManifestDialect conversion or guessing a
		// structural kind for it.
		return eusocia.Type{Kind: eusocia.TypeNominal, Name: raw}
	}
	return t
}

func cloneSchema(s eusocia.Schema) eusocia.Schema {
	out := eusocia.Schema{}
	if s.Types != nil {
		out.Types = make(map[string]eusocia.TypeSpec, len(s.Types))
		for name, ts := range s.Types {
			cp := ts
			if ts.Fields != nil {
				cp.Fields = make(map[string]eusocia.Type, len(ts.Fields))
				for fn, ft := range ts.Fields {
					cp.Fields[fn] = cloneType(ft)
				}
			}
			out.Types[name] = cp
		}
	}
	if s.Kinds != nil {
		out.Kinds = make(map[string]eusocia.KindSpec, len(s.Kinds))
		for name, ks := range s.Kinds {
			out.Kinds[name] = cloneKindSpec(ks)
		}
	}
	return out
}

func cloneKindSpec(ks eusocia.KindSpec) eusocia.KindSpec {
	out := ks
	if ks.Attributes != nil {
		out.Attributes = make(map[string]eusocia.AttrSpec, len(ks.Attributes))
		for name, a := range ks.Attributes {
			cp := a
			cp.Type = cloneType(a.Type)
			if a.Default != nil {
				d := *a.Default
				cp.Default = &d
			}
			out.Attributes[name] = cp
		}
	}
	if ks.Children != nil {
		out.Children = make(map[string]eusocia.ChildSpec, len(ks.Children))
		for name, c := range ks.Children {
			out.Children[name] = c
		}
	}
	if ks.Inputs != nil {
		out.Inputs = make([]eusocia.PortSpec, len(ks.Inputs))
		for i, p := range ks.Inputs {
			out.Inputs[i] = eusocia.PortSpec{Name: p.Name, Type: cloneType(p.Type), Required: p.Required}
		}
	}
	if ks.Outputs != nil {
		out.Outputs = make([]eusocia.PortSpec, len(ks.Outputs))
		for i, p := range ks.Outputs {
			out.Outputs[i] = eusocia.PortSpec{Name: p.Name, Type: cloneType(p.Type), Required: p.Required}
		}
	}
	if ks.Effects != nil {
		out.Effects = append([]eusocia.Effect(nil), ks.Effects...)
	}
	return out
}

func cloneType(t eusocia.Type) eusocia.Type {
	out := t
	if t.Elem != nil {
		e := cloneType(*t.Elem)
		out.Elem = &e
	}
	if t.Error != nil {
		e := cloneType(*t.Error)
		out.Error = &e
	}
	if t.Fields != nil {
		out.Fields = make(map[string]eusocia.Type, len(t.Fields))
		for name, ft := range t.Fields {
			out.Fields[name] = cloneType(ft)
		}
	}
	return out
}

// ParseTypeString is an alias for ParseType.
func ParseTypeString(s string) (eusocia.Type, error) { return ParseType(s) }

// ParseType parses a textual adapter-schema type such as "bool", "int",
// "string", "duration", "bytes", "money", "path", "command",
// "list<string>", "map<string,int>", "option<string>",
// "result<string,string>", "artifact<path>", "evidence<sha256>", or
// "secret<string>". A bare unrecognised identifier (possibly dotted)
// becomes a nominal type preserving its name. Empty or malformed
// generic/record forms are errors.
func ParseType(input string) (eusocia.Type, error) {
	s := strings.TrimSpace(input)
	if s == "" {
		return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type: empty type string")
	}

	// Nullable suffix: T? is option<T> (idempotent for option<T>?).
	if strings.HasSuffix(s, "?") {
		inner, err := ParseType(strings.TrimSpace(s[:len(s)-1]))
		if err != nil {
			return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: %w", input, err)
		}
		if inner.Kind == eusocia.TypeOption {
			return inner, nil
		}
		return eusocia.Type{Kind: eusocia.TypeOption, Elem: &inner}, nil
	}

	// Slice notations: T[] and []T.
	if strings.HasSuffix(s, "[]") {
		inner, err := ParseType(s[:len(s)-2])
		if err != nil {
			return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: %w", input, err)
		}
		return eusocia.Type{Kind: eusocia.TypeList, Elem: &inner}, nil
	}
	if strings.HasPrefix(s, "[]") {
		inner, err := ParseType(s[2:])
		if err != nil {
			return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: %w", input, err)
		}
		return eusocia.Type{Kind: eusocia.TypeList, Elem: &inner}, nil
	}

	lower := strings.ToLower(s)

	// record{field:type, ...} form (checked before generic '<' handling).
	if strings.HasPrefix(lower, "record{") {
		if !strings.HasSuffix(s, "}") {
			return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: malformed record type, missing closing '}'", input)
		}
		return parseRecordFields(input, s[len("record{"):len(s)-1])
	}

	// Generic form head<args...>.
	if idx := strings.Index(s, "<"); idx >= 0 {
		if !strings.HasSuffix(s, ">") {
			return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: malformed generic type, missing closing '>'", input)
		}
		headOriginal := strings.TrimSpace(s[:idx])
		head := strings.ToLower(headOriginal)
		inside := strings.TrimSpace(s[idx+1 : len(s)-1])
		if headOriginal == "" || inside == "" {
			return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: malformed generic type", input)
		}
		if head == "nominal" || head == "named" {
			// nominal<SomeName>: the argument is a name, not a type.
			return eusocia.Type{Kind: eusocia.TypeNominal, Name: inside}, nil
		}
		if head == "record" {
			return parseRecordFields(input, inside)
		}
		argTexts := splitTopLevel(inside, ',')
		args := make([]eusocia.Type, 0, len(argTexts))
		for _, at := range argTexts {
			if strings.TrimSpace(at) == "" {
				return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: empty generic argument", input)
			}
			arg, err := ParseType(at)
			if err != nil {
				return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: %w", input, err)
			}
			args = append(args, arg)
		}
		return genericType(input, head, headOriginal, args)
	}
	if strings.ContainsAny(s, "<>") {
		return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: malformed generic type", input)
	}

	switch lower {
	case "bool", "boolean":
		return eusocia.Type{Kind: eusocia.TypeBool}, nil
	case "int", "integer", "int64", "long":
		return eusocia.Type{Kind: eusocia.TypeInt}, nil
	case "decimal", "float", "float64", "double", "number":
		return eusocia.Type{Kind: eusocia.TypeDecimal}, nil
	case "string", "str", "text":
		return eusocia.Type{Kind: eusocia.TypeString}, nil
	case "bytes", "byte", "binary":
		return eusocia.Type{Kind: eusocia.TypeBytes}, nil
	case "duration":
		return eusocia.Type{Kind: eusocia.TypeDuration}, nil
	case "money":
		return eusocia.Type{Kind: eusocia.TypeMoney}, nil
	case "path", "file", "filepath":
		return eusocia.Type{Kind: eusocia.TypePath}, nil
	case "command":
		return eusocia.Type{Kind: eusocia.TypeCommand}, nil
	case "list", "array", "slice":
		return eusocia.Type{Kind: eusocia.TypeList}, nil
	case "map", "dict":
		return eusocia.Type{Kind: eusocia.TypeMap}, nil
	case "record":
		return eusocia.Type{Kind: eusocia.TypeRecord}, nil
	case "option", "optional":
		return eusocia.Type{Kind: eusocia.TypeOption}, nil
	case "result":
		return eusocia.Type{Kind: eusocia.TypeResult}, nil
	case "artifact", "artifact_ref":
		return eusocia.Type{Kind: eusocia.TypeArtifact}, nil
	case "evidence", "evidence_ref":
		return eusocia.Type{Kind: eusocia.TypeEvidence}, nil
	case "secret", "secret_ref":
		return eusocia.Type{Kind: eusocia.TypeSecret}, nil
	case "env", "env_ref":
		return eusocia.Type{Kind: eusocia.TypeEnv}, nil
	case "snapshot":
		return eusocia.Type{Kind: eusocia.TypeSnapshot}, nil
	case "nominal":
		return eusocia.Type{Kind: eusocia.TypeNominal}, nil
	}

	if !isNominalName(s) {
		return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: malformed type name", input)
	}
	return eusocia.Type{Kind: eusocia.TypeNominal, Name: s}, nil
}

func genericType(input, head, headOriginal string, args []eusocia.Type) (eusocia.Type, error) {
	one := func(kind eusocia.TypeKind) (eusocia.Type, error) {
		if len(args) != 1 {
			return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: %s takes exactly one type argument", input, head)
		}
		elem := args[0]
		return eusocia.Type{Kind: kind, Elem: &elem}, nil
	}
	switch head {
	case "list", "array", "slice":
		return one(eusocia.TypeList)
	case "map", "dict":
		if len(args) == 1 {
			elem := args[0]
			return eusocia.Type{Kind: eusocia.TypeMap, Elem: &elem}, nil
		}
		if len(args) == 2 {
			// Type has no key-type field; Elem is the value type.
			elem := args[1]
			return eusocia.Type{Kind: eusocia.TypeMap, Elem: &elem}, nil
		}
		return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: map takes one or two type arguments", input)
	case "option", "optional":
		return one(eusocia.TypeOption)
	case "result":
		if len(args) == 1 {
			elem := args[0]
			return eusocia.Type{Kind: eusocia.TypeResult, Elem: &elem}, nil
		}
		if len(args) == 2 {
			elem, errT := args[0], args[1]
			return eusocia.Type{Kind: eusocia.TypeResult, Elem: &elem, Error: &errT}, nil
		}
		return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: result takes one or two type arguments", input)
	case "artifact", "artifact_ref":
		return one(eusocia.TypeArtifact)
	case "evidence", "evidence_ref":
		return one(eusocia.TypeEvidence)
	case "secret", "secret_ref":
		return one(eusocia.TypeSecret)
	case "env", "env_ref":
		return one(eusocia.TypeEnv)
	case "snapshot":
		return one(eusocia.TypeSnapshot)
	default:
		if !isNominalName(headOriginal) {
			return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: malformed generic type", input)
		}
		out := eusocia.Type{Kind: eusocia.TypeNominal, Name: headOriginal}
		if len(args) == 1 {
			elem := args[0]
			out.Elem = &elem
		}
		return out, nil
	}
}

func parseRecordFields(input, inside string) (eusocia.Type, error) {
	inside = strings.TrimSpace(inside)
	if inside == "" {
		return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: empty record type", input)
	}
	fields := make(map[string]eusocia.Type)
	for _, part := range splitTopLevel(inside, ',') {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		// A ':' (or '=') at nesting depth zero separates name and type.
		sep := topLevelSep(part)
		if sep < 0 {
			return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: record field %q has no ':' separator", input, part)
		}
		name := strings.TrimSpace(part[:sep])
		if name == "" {
			return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: empty record field name", input)
		}
		if _, exists := fields[name]; exists {
			return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: duplicate record field name %q", input, name)
		}
		ft, err := ParseType(strings.TrimSpace(part[sep+1:]))
		if err != nil {
			return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: %w", input, err)
		}
		fields[name] = ft
	}
	if len(fields) == 0 {
		return eusocia.Type{}, fmt.Errorf("eusocia stdio: parse type %q: empty record type", input)
	}
	return eusocia.Type{Kind: eusocia.TypeRecord, Fields: fields}, nil
}

// topLevelSep returns the index of the first ':' or '=' at nesting depth
// zero, or -1.
func topLevelSep(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '<', '{', '[', '(':
			depth++
		case '>', '}', ']', ')':
			if depth > 0 {
				depth--
			}
		case ':', '=':
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// splitTopLevel splits s on sep occurring at nesting depth zero.
func splitTopLevel(s string, sep byte) []string {
	var parts []string
	depth := 0
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '<', '{', '[', '(':
			depth++
		case '>', '}', ']', ')':
			if depth > 0 {
				depth--
			}
		default:
			if s[i] == sep && depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, s[start:])
}

func isNominalName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '_' || r == '.' || r == '-' || r == '/':
		default:
			return false
		}
	}
	return true
}
