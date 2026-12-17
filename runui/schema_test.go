package runui

import (
	"reflect"
	"testing"

	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/target/local"
)

func TestCoreSchemaCatalogDeterministicAndValid(t *testing.T) {
	cat := CoreSchemaCatalog()
	if cat.Dialect != "core" || cat.Version != "1" {
		t.Fatalf("unexpected dialect identity: %+v", cat)
	}
	if len(cat.Kinds) < 10 {
		t.Fatalf("expected core kinds, got %d", len(cat.Kinds))
	}
	if !reflect.DeepEqual(cat, CoreSchemaCatalog()) {
		t.Fatal("CoreSchemaCatalog output is not deterministic")
	}

	byName := map[string]SchemaKind{}
	for _, k := range cat.Kinds {
		byName[k.Name] = k
	}
	for _, want := range []string{"pipeline", "exec", "shell", "approve", "cell"} {
		k, ok := byName[want]
		if !ok || k.Description == "" || k.Snippet == "" || len(k.Attributes) == 0 {
			t.Fatalf("incomplete schema entry for %q: %+v", want, k)
		}
	}

	for _, kind := range []string{"pipeline", "exec", "shell", "approve", "pause", "verify", "gate", "cell"} {
		k := byName[kind]
		src := k.Snippet
		if kind != "pipeline" {
			src = "pipeline \"demo\" {\n" + src + "\n}\n"
		}
		ir, diags, err := compile.Source("snippet.eus", []byte(src), compile.Options{TargetName: local.TargetID})
		if err != nil || eusocia.HasErrors(diags) || ir == nil {
			t.Fatalf("snippet for %q failed to compile: err=%v diags=%v\nsrc:\n%s", kind, err, diags, src)
		}
	}
}
