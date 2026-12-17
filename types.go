package eusocia

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// TypeKind identifies the kind of a Type.
type TypeKind string

// Type kinds.
const (
	TypeBool     TypeKind = "bool"
	TypeInt      TypeKind = "int"
	TypeDecimal  TypeKind = "decimal"
	TypeString   TypeKind = "string"
	TypeBytes    TypeKind = "bytes"
	TypeDuration TypeKind = "duration"
	TypeMoney    TypeKind = "money"
	TypePath     TypeKind = "path"
	TypeCommand  TypeKind = "command"
	TypeList     TypeKind = "list"
	TypeMap      TypeKind = "map"
	TypeRecord   TypeKind = "record"
	TypeOption   TypeKind = "option"
	TypeResult   TypeKind = "result"
	TypeArtifact TypeKind = "artifact"
	TypeEvidence TypeKind = "evidence"
	TypeSecret   TypeKind = "secret"
	TypeEnv      TypeKind = "env"
	TypeSnapshot TypeKind = "snapshot"
	TypeNominal  TypeKind = "nominal"
)

// Type is a typed value descriptor in the IR and in dialect schemas.
type Type struct {
	Kind   TypeKind        `json:"kind"`
	Name   string          `json:"name,omitempty"`
	Elem   *Type           `json:"elem,omitempty"`
	Error  *Type           `json:"error,omitempty"`
	Fields map[string]Type `json:"fields,omitempty"`
}

// Money is an exact amount of money in micro-units of its currency.
// For USD, Micros is micro-USD (1 USD = 1_000_000 Micros). No float64 is
// ever used to represent money.
type Money struct {
	Micros   int64  `json:"micros"`
	Currency string `json:"currency,omitempty"`
}

// ParseMoneyUSD parses an exact decimal USD amount, such as "$0.50",
// "12.34" or "-$2.50", into micro-USD. Amounts with more than six
// fractional digits are rejected rather than rounded.
func ParseMoneyUSD(input string) (Money, error) {
	s := strings.TrimSpace(input)
	if s == "" {
		return Money{}, fmt.Errorf("eusocia: parse money USD %q: empty amount", input)
	}

	negative := false
	if strings.HasPrefix(s, "-") {
		negative = true
		s = strings.TrimSpace(strings.TrimPrefix(s, "-"))
	}
	if strings.HasPrefix(s, "+") {
		s = strings.TrimSpace(strings.TrimPrefix(s, "+"))
	}
	if strings.HasPrefix(s, "$") {
		s = strings.TrimSpace(strings.TrimPrefix(s, "$"))
	}
	if strings.HasPrefix(s, "-") {
		if negative {
			return Money{}, fmt.Errorf("eusocia: parse money USD %q: duplicate sign", input)
		}
		negative = true
		s = strings.TrimSpace(strings.TrimPrefix(s, "-"))
	}
	if strings.HasPrefix(s, "+") {
		s = strings.TrimSpace(strings.TrimPrefix(s, "+"))
	}
	// Accept a trailing currency code, e.g. "1.00 USD".
	if len(s) > 3 && strings.EqualFold(s[len(s)-3:], "USD") {
		s = strings.TrimSpace(s[:len(s)-3])
	}
	if s == "" {
		return Money{}, fmt.Errorf("eusocia: parse money USD %q: empty amount", input)
	}
	if strings.Count(s, ".") > 1 {
		return Money{}, fmt.Errorf("eusocia: parse money USD %q: multiple decimal points", input)
	}

	intPart, fracPart, _ := strings.Cut(s, ".")
	if intPart == "" && fracPart == "" {
		return Money{}, fmt.Errorf("eusocia: parse money USD %q: missing digits", input)
	}
	for _, r := range intPart {
		if r < '0' || r > '9' {
			return Money{}, fmt.Errorf("eusocia: parse money USD %q: invalid character %q", input, r)
		}
	}
	for _, r := range fracPart {
		if r < '0' || r > '9' {
			return Money{}, fmt.Errorf("eusocia: parse money USD %q: invalid character %q", input, r)
		}
	}
	if len(fracPart) > 6 {
		return Money{}, fmt.Errorf("eusocia: parse money USD %q: more than six fractional digits cannot be represented exactly in micro-USD", input)
	}
	if intPart == "" {
		intPart = "0"
	}

	dollars, err := strconv.ParseInt(intPart, 10, 64)
	if err != nil {
		return Money{}, fmt.Errorf("eusocia: parse money USD %q: %w", input, err)
	}
	const microsPerDollar = 1_000_000
	if dollars > (int64(^uint64(0)>>1))/microsPerDollar {
		return Money{}, fmt.Errorf("eusocia: parse money USD %q: amount out of range", input)
	}

	micros := dollars * microsPerDollar
	if fracPart != "" {
		padded := fracPart + strings.Repeat("0", 6-len(fracPart))
		frac, err := strconv.ParseInt(padded, 10, 64)
		if err != nil {
			return Money{}, fmt.Errorf("eusocia: parse money USD %q: %w", input, err)
		}
		if frac > (int64(^uint64(0)>>1))-micros {
			return Money{}, fmt.Errorf("eusocia: parse money USD %q: amount out of range", input)
		}
		micros += frac
	}
	if negative {
		micros = -micros
	}
	return Money{Micros: micros, Currency: "USD"}, nil
}

// String renders Money in exact decimal form, e.g. "$0.50". The fractional
// part uses the minimum digits needed (at least two) to represent the
// micro-unit amount exactly.
func (m Money) String() string {
	sign := ""
	var abs uint64
	if m.Micros < 0 {
		sign = "-"
		abs = uint64(-(m.Micros + 1)) + 1
	} else {
		abs = uint64(m.Micros)
	}
	dollars := abs / 1_000_000
	frac := fmt.Sprintf("%06d", abs%1_000_000)
	frac = strings.TrimRight(frac, "0")
	for len(frac) < 2 {
		frac += "0"
	}
	amount := fmt.Sprintf("%d.%s", dollars, frac)
	if m.Currency == "" || m.Currency == "USD" {
		return sign + "$" + amount
	}
	return fmt.Sprintf("%s%s %s", sign, amount, m.Currency)
}

// ValueKind identifies which field of a Value is populated.
type ValueKind string

// Value kinds.
const (
	ValueNull        ValueKind = "null"
	ValueBool        ValueKind = "bool"
	ValueInt         ValueKind = "int"
	ValueDecimal     ValueKind = "decimal"
	ValueString      ValueKind = "string"
	ValueBytes       ValueKind = "bytes"
	ValueDuration    ValueKind = "duration"
	ValueMoney       ValueKind = "money"
	ValuePath        ValueKind = "path"
	ValueCommand     ValueKind = "command"
	ValueList        ValueKind = "list"
	ValueMap         ValueKind = "map"
	ValueSecretRef   ValueKind = "secret_ref"
	ValueEnvRef      ValueKind = "env_ref"
	ValueArtifactRef ValueKind = "artifact_ref"
)

// Short aliases for reference value kinds.
const (
	ValueSecret   = ValueSecretRef
	ValueEnv      = ValueEnvRef
	ValueArtifact = ValueArtifactRef
)

// Value is a tagged union of literal values. Only the field corresponding
// to Kind is meaningful. Decimal is an exact decimal string; money is
// exact micro-units; durations are time.Duration values. No float64 is
// used for money or decimal values.
type Value struct {
	Kind        ValueKind        `json:"kind"`
	Bool        bool             `json:"bool,omitempty"`
	Int         int64            `json:"int,omitempty"`
	Decimal     string           `json:"decimal,omitempty"`
	String      string           `json:"string,omitempty"`
	Bytes       int64            `json:"bytes,omitempty"`
	Duration    time.Duration    `json:"duration,omitempty"`
	Money       Money            `json:"money,omitempty"`
	Path        string           `json:"path,omitempty"`
	Command     string           `json:"command,omitempty"`
	List        []Value          `json:"list,omitempty"`
	Map         map[string]Value `json:"map,omitempty"`
	SecretRef   string           `json:"secret_ref,omitempty"`
	EnvRef      string           `json:"env_ref,omitempty"`
	ArtifactRef string           `json:"artifact_ref,omitempty"`
}

// MarshalJSON emits only the field selected by Kind, keeping the tagged
// union compact and canonical while preserving zero values such as
// Bool=false.
func (v Value) MarshalJSON() ([]byte, error) {
	type valueJSON struct {
		Kind        ValueKind        `json:"kind"`
		Bool        *bool            `json:"bool,omitempty"`
		Int         *int64           `json:"int,omitempty"`
		Decimal     *string          `json:"decimal,omitempty"`
		String      *string          `json:"string,omitempty"`
		Bytes       *int64           `json:"bytes,omitempty"`
		Duration    *time.Duration   `json:"duration,omitempty"`
		Money       *Money           `json:"money,omitempty"`
		Path        *string          `json:"path,omitempty"`
		Command     *string          `json:"command,omitempty"`
		List        []Value          `json:"list,omitempty"`
		Map         map[string]Value `json:"map,omitempty"`
		SecretRef   *string          `json:"secret_ref,omitempty"`
		EnvRef      *string          `json:"env_ref,omitempty"`
		ArtifactRef *string          `json:"artifact_ref,omitempty"`
	}

	aux := valueJSON{Kind: v.Kind}
	switch v.Kind {
	case ValueBool:
		aux.Bool = &v.Bool
	case ValueInt:
		aux.Int = &v.Int
	case ValueDecimal:
		aux.Decimal = &v.Decimal
	case ValueString:
		aux.String = &v.String
	case ValueBytes:
		aux.Bytes = &v.Bytes
	case ValueDuration:
		aux.Duration = &v.Duration
	case ValueMoney:
		aux.Money = &v.Money
	case ValuePath:
		aux.Path = &v.Path
	case ValueCommand:
		aux.Command = &v.Command
	case ValueList:
		aux.List = v.List
	case ValueMap:
		aux.Map = v.Map
	case ValueSecretRef:
		aux.SecretRef = &v.SecretRef
	case ValueEnvRef:
		aux.EnvRef = &v.EnvRef
	case ValueArtifactRef:
		aux.ArtifactRef = &v.ArtifactRef
	case ValueNull, "":
		// No payload.
	default:
		// Unknown kind: emit any populated field so data is not lost.
		if v.Bool {
			aux.Bool = &v.Bool
		}
		if v.Int != 0 {
			aux.Int = &v.Int
		}
		if v.Decimal != "" {
			aux.Decimal = &v.Decimal
		}
		if v.String != "" {
			aux.String = &v.String
		}
		if v.Bytes != 0 {
			aux.Bytes = &v.Bytes
		}
		if v.Duration != 0 {
			aux.Duration = &v.Duration
		}
		if v.Money != (Money{}) {
			aux.Money = &v.Money
		}
		if v.Path != "" {
			aux.Path = &v.Path
		}
		if v.Command != "" {
			aux.Command = &v.Command
		}
		aux.List = v.List
		aux.Map = v.Map
		if v.SecretRef != "" {
			aux.SecretRef = &v.SecretRef
		}
		if v.EnvRef != "" {
			aux.EnvRef = &v.EnvRef
		}
		if v.ArtifactRef != "" {
			aux.ArtifactRef = &v.ArtifactRef
		}
	}
	return json.Marshal(aux)
}

// UnmarshalJSON decodes a Value produced by MarshalJSON.
func (v *Value) UnmarshalJSON(data []byte) error {
	type valueJSON struct {
		Kind        ValueKind        `json:"kind"`
		Bool        *bool            `json:"bool,omitempty"`
		Int         *int64           `json:"int,omitempty"`
		Decimal     *string          `json:"decimal,omitempty"`
		String      *string          `json:"string,omitempty"`
		Bytes       *int64           `json:"bytes,omitempty"`
		Duration    *time.Duration   `json:"duration,omitempty"`
		Money       *Money           `json:"money,omitempty"`
		Path        *string          `json:"path,omitempty"`
		Command     *string          `json:"command,omitempty"`
		List        []Value          `json:"list,omitempty"`
		Map         map[string]Value `json:"map,omitempty"`
		SecretRef   *string          `json:"secret_ref,omitempty"`
		EnvRef      *string          `json:"env_ref,omitempty"`
		ArtifactRef *string          `json:"artifact_ref,omitempty"`
	}

	var aux valueJSON
	if err := json.Unmarshal(data, &aux); err != nil {
		return fmt.Errorf("eusocia: decode value: %w", err)
	}
	*v = Value{Kind: aux.Kind, List: aux.List, Map: aux.Map}
	if aux.Bool != nil {
		v.Bool = *aux.Bool
	}
	if aux.Int != nil {
		v.Int = *aux.Int
	}
	if aux.Decimal != nil {
		v.Decimal = *aux.Decimal
	}
	if aux.String != nil {
		v.String = *aux.String
	}
	if aux.Bytes != nil {
		v.Bytes = *aux.Bytes
	}
	if aux.Duration != nil {
		v.Duration = *aux.Duration
	}
	if aux.Money != nil {
		v.Money = *aux.Money
	}
	if aux.Path != nil {
		v.Path = *aux.Path
	}
	if aux.Command != nil {
		v.Command = *aux.Command
	}
	if aux.SecretRef != nil {
		v.SecretRef = *aux.SecretRef
	}
	if aux.EnvRef != nil {
		v.EnvRef = *aux.EnvRef
	}
	if aux.ArtifactRef != nil {
		v.ArtifactRef = *aux.ArtifactRef
	}
	if v.Kind == "" {
		switch {
		case aux.Bool != nil:
			v.Kind = ValueBool
		case aux.Int != nil:
			v.Kind = ValueInt
		case aux.Decimal != nil:
			v.Kind = ValueDecimal
		case aux.String != nil:
			v.Kind = ValueString
		case aux.Bytes != nil:
			v.Kind = ValueBytes
		case aux.Duration != nil:
			v.Kind = ValueDuration
		case aux.Money != nil:
			v.Kind = ValueMoney
		case aux.Path != nil:
			v.Kind = ValuePath
		case aux.Command != nil:
			v.Kind = ValueCommand
		case aux.List != nil:
			v.Kind = ValueList
		case aux.Map != nil:
			v.Kind = ValueMap
		case aux.SecretRef != nil:
			v.Kind = ValueSecretRef
		case aux.EnvRef != nil:
			v.Kind = ValueEnvRef
		case aux.ArtifactRef != nil:
			v.Kind = ValueArtifactRef
		default:
			v.Kind = ValueNull
		}
	}
	return nil
}

// Expression kinds used in Expr.Kind. Callers may also use literal strings.
const (
	ExprLiteral = "literal"
	ExprIdent   = "ident"
	ExprPort    = "port"
	ExprCall    = "call"
	ExprBinary  = "binary"
	ExprList    = "list"
	ExprRecord  = "record"
)

// Expr is an IR expression: a literal, identifier or port reference, a
// call, a binary (or unary, via Left only) operation, a list, or a record.
type Expr struct {
	Kind      string          `json:"kind"`
	Literal   *Value          `json:"literal,omitempty"`
	Ident     string          `json:"ident,omitempty"`
	Port      string          `json:"port,omitempty"`
	Callee    string          `json:"callee,omitempty"`
	Args      []Expr          `json:"args,omitempty"`
	NamedArgs map[string]Expr `json:"named_args,omitempty"`
	Op        string          `json:"op,omitempty"`
	Left      *Expr           `json:"left,omitempty"`
	Right     *Expr           `json:"right,omitempty"`
	List      []Expr          `json:"list,omitempty"`
	Record    map[string]Expr `json:"record,omitempty"`
}
