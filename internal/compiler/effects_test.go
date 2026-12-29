package compiler

import (
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/adapter/stdio"
)

func TestDeclaredEffects(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		effects                   []eusocia.Effect
		cache, retry, regionRetry bool
	}{
		{"legacy", nil, true, true, true},
		{"execute", []eusocia.Effect{"execute"}, true, true, true},
		{"pure", []eusocia.Effect{"pure"}, true, true, true},
		{"reads", []eusocia.Effect{"filesystem.read", "network.read"}, false, true, true},
		{"clock", []eusocia.Effect{"clock", "random"}, false, true, true},
		{"network", []eusocia.Effect{"network"}, false, false, false},
		{"writes", []eusocia.Effect{"pure", "filesystem.write"}, false, false, false},
		{"idempotent", []eusocia.Effect{"idempotent", "external.write"}, false, true, false},
		{"unknown", []eusocia.Effect{"vendor.send", "pure", "idempotent"}, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := stdio.ManifestDialect(eusocia.AdapterManifest{Version: eusocia.AdapterVersion, Name: "fake", Dialect: "fk", Kinds: []eusocia.AdapterKindManifest{{Name: "run", Effects: tc.effects}}})
			ir, diags := compileSource(t, `use fk
pipeline "p" {
    fk.run "task" {
        cache = { key = ["constant"] }
        retry 1
    }
}`, Options{Dialects: []eusocia.Dialect{d}})
			if hasCode(diags, "EUS1505") == tc.cache || hasCode(diags, "EUS1506") == tc.retry || eusocia.HasErrors(diags) == tc.retry {
				t.Fatalf("unexpected cache/retry diagnostics: %v", diags)
			}
			n, ok := findNode(&ir.Root, "fk", "run")
			if !ok || n.SchemaDigest == "" {
				t.Fatal("missing compiled adapter identity")
			}
			n.Controls = eusocia.Controls{}
			retry := &eusocia.RetryPolicy{AdditionalAttempts: 1}
			nested := &eusocia.IR{Root: eusocia.Region{Controls: eusocia.Controls{Retry: retry}, Children: []eusocia.Region{{Nodes: []eusocia.Node{n}}}}}
			if got := Validate(nested, Options{}); hasCode(got, "EUS1506") == tc.regionRetry {
				t.Fatalf("unexpected enclosing retry diagnostics: %v", got)
			}
		})
	}
}
