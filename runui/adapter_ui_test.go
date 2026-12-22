package runui

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/adapter/stdio"
)

func TestSchemaCatalogsForDialects(t *testing.T) {
	fw := stdio.ManifestDialect(eusocia.AdapterManifest{
		Version:        eusocia.AdapterVersion,
		Name:           "ferrous-wheel",
		Dialect:        "fw",
		DialectVersion: "1",
		Kinds: []eusocia.AdapterKindManifest{
			{Name: "verify", RequiresLabel: true, Attributes: map[string]eusocia.AdapterAttrManifest{"path": {Type: "path"}}},
		},
	})
	catalogs := SchemaCatalogsForDialects(fw)
	if len(catalogs) != 2 {
		t.Fatalf("got %d catalogs, want 2 (core + fw)", len(catalogs))
	}
	if catalogs[0].Dialect != "core" || catalogs[1].Dialect != "fw" {
		t.Fatalf("catalog dialects = [%s, %s], want [core, fw]", catalogs[0].Dialect, catalogs[1].Dialect)
	}
}

func TestControlCenterCompilesWorkflowWithAdapterSchema(t *testing.T) {
	dir := t.TempDir()
	schemaPath := filepath.Join(dir, "adapter.schema.json")
	schema := `{
  "version": "eusocia.adapter/v1",
  "name": "fw",
  "dialect": "fw",
  "dialect_version": "1",
  "kinds": [{"name": "verify", "requires_label": true, "attributes": {"path": {"type": "path", "required": true}}}],
  "capabilities": {}
}`
	if err := os.WriteFile(schemaPath, []byte(schema), 0o600); err != nil {
		t.Fatal(err)
	}
	workflowPath := filepath.Join(dir, "workflow.eus")
	workflow := "use fw\npipeline \"test\" {\n  fw.verify \"v\" {\n    path = \"a.fw\"\n  }\n}\n"
	if err := os.WriteFile(workflowPath, []byte(workflow), 0o600); err != nil {
		t.Fatal(err)
	}
	center, err := NewControlCenter(context.Background(), ControlOptions{
		Dir:            dir,
		Files:          []string{workflowPath},
		AdapterSchemas: []string{schemaPath},
	})
	if err != nil {
		t.Fatalf("NewControlCenter: %v", err)
	}
	if len(center.workflows) != 1 || center.workflows[0].compileErr != "" {
		t.Fatalf("workflow compileErr = %+v", center.workflows)
	}
}
