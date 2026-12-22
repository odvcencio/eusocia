package runui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/dialect/core"
)

type SchemaAttr struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Required    bool     `json:"required"`
	Enum        []string `json:"enum,omitempty"`
	Description string   `json:"description,omitempty"`
}

type SchemaKind struct {
	Name          string       `json:"name"`
	Description   string       `json:"description,omitempty"`
	RequiresLabel bool         `json:"requires_label"`
	Snippet       string       `json:"snippet"`
	Attributes    []SchemaAttr `json:"attributes,omitempty"`
}

type SchemaCatalog struct {
	Dialect string       `json:"dialect"`
	Version string       `json:"version"`
	Kinds   []SchemaKind `json:"kinds"`
}

var coreKindPriority = []string{
	"pipeline", "exec", "shell", "approve", "pause", "verify", "gate",
	"cell", "stage", "parallel", "matrix", "scatter", "race", "loop", "subscribe",
}

// CoreSchemaCatalog builds a deterministic catalog of core Eusocia dialect
// kinds, attributes, and starter snippets for editor tooling and UI discovery.
func CoreSchemaCatalog() SchemaCatalog {
	return SchemaCatalogForDialect(core.Dialect())
}

// SchemaCatalogsForDialects returns the core catalog followed by a catalog for
// each non-nil additional dialect.
func SchemaCatalogsForDialects(dialects ...eusocia.Dialect) []SchemaCatalog {
	out := make([]SchemaCatalog, 0, len(dialects)+1)
	out = append(out, CoreSchemaCatalog())
	for _, d := range dialects {
		if d == nil {
			continue
		}
		if strings.EqualFold(d.ID().Name, "core") {
			continue
		}
		out = append(out, SchemaCatalogForDialect(d))
	}
	return out
}

// SchemaCatalogForDialect builds a deterministic catalog for any dialect.
func SchemaCatalogForDialect(d eusocia.Dialect) SchemaCatalog {
	ref := d.ID()
	schema := d.Schema()

	rank := make(map[string]int, len(coreKindPriority))
	for i, name := range coreKindPriority {
		rank[name] = i
	}

	names := make([]string, 0, len(schema.Kinds))
	for name := range schema.Kinds {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		ri, oki := rank[names[i]]
		rj, okj := rank[names[j]]
		switch {
		case oki && okj:
			return ri < rj
		case oki:
			return true
		case okj:
			return false
		default:
			return names[i] < names[j]
		}
	})

	kinds := make([]SchemaKind, 0, len(names))
	for _, name := range names {
		spec := schema.Kinds[name]
		attrs := make([]SchemaAttr, 0, len(spec.Attributes))
		for attrName, attrSpec := range spec.Attributes {
			var enumVals []string
			if len(attrSpec.Enum) > 0 {
				enumVals = append([]string(nil), attrSpec.Enum...)
				sort.Strings(enumVals)
			}
			attrs = append(attrs, SchemaAttr{
				Name:        attrName,
				Type:        formatSchemaType(attrSpec.Type),
				Required:    attrSpec.Required,
				Enum:        enumVals,
				Description: attrSpec.Description,
			})
		}
		sort.Slice(attrs, func(i, j int) bool {
			if attrs[i].Required != attrs[j].Required {
				return attrs[i].Required
			}
			return attrs[i].Name < attrs[j].Name
		})
		kinds = append(kinds, SchemaKind{
			Name:          name,
			Description:   spec.Description,
			RequiresLabel: spec.RequiresLabel,
			Snippet:       kindSnippet(name, spec.RequiresLabel),
			Attributes:    attrs,
		})
	}
	return SchemaCatalog{
		Dialect: ref.Name,
		Version: ref.Version,
		Kinds:   kinds,
	}
}

func formatSchemaType(t eusocia.Type) string {
	switch t.Kind {
	case eusocia.TypeList:
		if t.Elem != nil {
			return fmt.Sprintf("list<%s>", formatSchemaType(*t.Elem))
		}
		return "list<any>"
	case eusocia.TypeMap:
		if t.Elem != nil {
			return fmt.Sprintf("map<string, %s>", formatSchemaType(*t.Elem))
		}
		return "map<string, any>"
	case eusocia.TypeOption:
		if t.Elem != nil {
			return fmt.Sprintf("option<%s>", formatSchemaType(*t.Elem))
		}
		return "option"
	case eusocia.TypeResult:
		if t.Elem != nil {
			return fmt.Sprintf("result<%s>", formatSchemaType(*t.Elem))
		}
		return "result"
	case eusocia.TypeNominal:
		if strings.TrimSpace(t.Name) != "" {
			return t.Name
		}
		return "nominal"
	case "":
		return "any"
	default:
		return string(t.Kind)
	}
}

var coreSnippets = map[string]string{
	"pipeline":  "pipeline \"workflow\" {\n  exec \"step\" {\n    argv = [\"echo\", \"ready\"]\n  }\n}\n",
	"exec":      "exec \"step\" {\n  argv = [\"echo\", \"ready\"]\n}\n",
	"shell":     "shell \"script\" {\n  command = \"echo ready\"\n}\n",
	"approve":   "approve \"review\" {\n  message = \"Approve next step?\"\n}\n",
	"pause":     "pause \"wait\" {\n  delay = 5m\n  message = \"Waiting to continue\"\n}\n",
	"verify":    "verify \"check\" {\n  argv = [\"go\", \"test\", \"./...\"]\n}\n",
	"gate":      "gate \"guard\" {\n  argv = [\"true\"]\n}\n",
	"cell":      "cell \"isolated\" {\n  image = \"ubuntu:24.04\"\n  argv = [\"echo\", \"isolated\"]\n}\n",
	"stage":     "stage \"build\" {\n  exec \"compile\" {\n    argv = [\"echo\", \"compile\"]\n  }\n}\n",
	"parallel":  "parallel {\n  exec \"left\" { argv = [\"echo\", \"left\"] }\n  exec \"right\" { argv = [\"echo\", \"right\"] }\n}\n",
	"matrix":    "matrix {\n  collection = [\"linux\", \"darwin\"]\n  exec \"build\" { argv = [\"echo\", \"matrix\"] }\n}\n",
	"scatter":   "scatter {\n  max = 4\n  stage \"item\" {\n    exec \"work\" { argv = [\"echo\", \"item\"] }\n  }\n}\n",
	"race":      "race {\n  exec \"fast\" { argv = [\"echo\", \"fast\"] }\n  exec \"backup\" { argv = [\"echo\", \"backup\"] }\n}\n",
	"loop":      "loop {\n  max = 3\n  stage \"iter\" {\n    exec \"tick\" { argv = [\"echo\", \"tick\"] }\n  }\n}\n",
	"subscribe": "subscribe \"events\" {\n  run = \"upstream-run-id\"\n}\n",
}

func kindSnippet(name string, requiresLabel bool) string {
	if s, ok := coreSnippets[name]; ok {
		return s
	}
	if requiresLabel {
		return fmt.Sprintf("%s \"step\" {\n}\n", name)
	}
	return fmt.Sprintf("%s {\n}\n", name)
}
