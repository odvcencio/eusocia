package stdio_test

import (
	"context"
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	stdio "github.com/odvcencio/eusocia/adapter/stdio"
)

func TestManifestRejectsDuplicateRecordFields(t *testing.T) {
	if _, err := stdio.ParseType("record{value:string, value:int}"); err == nil || !strings.Contains(err.Error(), "duplicate record field") {
		t.Fatalf("ParseType duplicate fields error = %v", err)
	}
}

func TestManifestDialectTrimsAttributeKeys(t *testing.T) {
	manifest := eusocia.AdapterManifest{
		Version: eusocia.AdapterVersion,
		Name: "test",
		Dialect: "test",
		Kinds: []eusocia.AdapterKindManifest{{
			Name: "test.kind",
			Attributes: map[string]eusocia.AdapterAttrManifest{"  value  ": {Type: "string"}},
		}},
	}
	schema := stdio.ManifestDialect(manifest).Schema()
	attrs := schema.Kinds["test.kind"].Attributes
	if _, ok := attrs["value"]; !ok {
		t.Fatalf("trimmed attribute missing from schema: %v", attrs)
	}
	if _, ok := attrs["  value  "]; ok {
		t.Fatalf("padded attribute key survived in schema: %v", attrs)
	}
}

func TestRunnerRejectsMalformedPrepareEvent(t *testing.T) {
	// Emit a valid prepare reply followed by an event without a payload.
	script := `printf '%s\n' '{"type":"prepare","payload":{"ready":true}}' '{"type":"event"}'; sleep 1`
	entry := eusocia.AdapterLockEntry{Name: "test", Command: "sh", Args: []string{"-c", script}}
	result, diag, err := stdio.NewRunner(entry, stdio.WithSkipVerify()).Run(context.Background(), eusocia.AdapterInvokeRequest{})
	if err == nil || !strings.Contains(err.Error(), "malformed event message") {
		t.Fatalf("Run error = %v, want malformed event error", err)
	}
	if result.Status != eusocia.AdapterStatusInfraError || diag.Status != eusocia.AdapterStatusInfraError {
		t.Fatalf("status result=%q diagnostic=%q, want infra_error", result.Status, diag.Status)
	}
}

