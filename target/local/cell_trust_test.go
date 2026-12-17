package local_test

import (
	"context"
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	_ "github.com/odvcencio/eusocia/dialect/core"
	"github.com/odvcencio/eusocia/target/local"
)

type trustMockRuntime struct {
	caps eusocia.CellCapabilities
}

func (r trustMockRuntime) Probe(context.Context) (eusocia.CellCapabilities, error) {
	return r.caps, nil
}
func (r trustMockRuntime) Resolve(context.Context, eusocia.CellSpec) (eusocia.CellResolved, error) {
	return eusocia.CellResolved{}, nil
}
func (r trustMockRuntime) Instantiate(context.Context, eusocia.CellResolved, string) (eusocia.CellInstance, error) {
	return nil, nil
}

func TestPreflightCellMultiTenantTrustBoundaryFailClosed(t *testing.T) {
	src := `
pipeline "mt_cell" {
  cell "untrusted" {
    multi_tenant = true
    command = "true"
  }
}
`
	ir, diags, err := compile.Source("mt.eus", []byte(src), compile.Options{TargetName: local.TargetID})
	if err != nil || eusocia.HasErrors(diags) {
		t.Fatalf("compile failed: %v %+v", err, diags)
	}
	plan, ldiags := local.NewTarget().Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(ldiags) {
		t.Fatalf("lower failed: %+v", ldiags)
	}

	ws := t.TempDir()
	exec := local.NewExecutor(local.LocalOptions{PipelineID: "mt_cell"})

	// Shared-kernel runtime with MaxTier=1 must fail closed.
	_, err = exec.Execute(context.Background(), plan, eusocia.Runtime{
		WorkDir: ws,
		Cells: trustMockRuntime{caps: eusocia.CellCapabilities{
			Backend:           "linux-ns",
			MaxTier:           uint8(eusocia.CellTierHardened),
			TrustBoundary:     "shared-kernel",
			MultiTenantSafe:   false,
			UnavailableReason: "no hypervisor binary found",
		}},
	})
	if err == nil || !strings.Contains(err.Error(), "no hypervisor binary found") {
		t.Fatalf("expected fail-closed error mentioning UnavailableReason, got %v", err)
	}

	// Even if MaxTier=2, MultiTenantSafe=false must fail closed when multi_tenant = true.
	_, err = exec.Execute(context.Background(), plan, eusocia.Runtime{
		WorkDir: ws,
		Cells: trustMockRuntime{caps: eusocia.CellCapabilities{
			Backend:         "linux-kvm",
			MaxTier:         uint8(eusocia.CellTierDedicatedVM),
			TrustBoundary:   "shared-kernel",
			MultiTenantSafe: false,
		}},
	})
	if err == nil || !strings.Contains(err.Error(), "multi_tenant_safe=true") {
		t.Fatalf("expected fail-closed error requiring multi_tenant_safe=true, got %v", err)
	}
}
