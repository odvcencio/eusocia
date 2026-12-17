package local

import (
	"context"
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
)

type probeCountCellRuntime struct {
	fakeCellRuntime
	probes int
}

func (r *probeCountCellRuntime) Probe(ctx context.Context) (eusocia.CellCapabilities, error) {
	r.probes++
	return r.fakeCellRuntime.Probe(ctx)
}

func TestCellHardening_UnknownIsolationAndDynamicMultiTenantAndProbeCache(t *testing.T) {
	if _, err := parseCellTier("typo_tier"); err == nil {
		t.Fatalf("expected parseCellTier to fail closed on unknown tier")
	}
	if tier, err := parseCellTier(""); err != nil || tier != eusocia.CellTierWorkspace {
		t.Fatalf("empty tier = (%v, %v), want (workspace, nil)", tier, err)
	}

	// Dynamic multi_tenant with MultiTenantSafe=false must fail closed.
	rt := &probeCountCellRuntime{fakeCellRuntime: fakeCellRuntime{
		caps: eusocia.CellCapabilities{
			Backend:         "kvm-untrusted",
			MaxTier:         uint8(eusocia.CellTierDedicatedVM),
			MultiTenantSafe: false,
		},
	}}
	st := newExecState(eusocia.Runtime{Cells: rt, WorkDir: t.TempDir()}, LocalOptions{}, eusocia.AdapterLockfile{}, &eusocia.IR{}, nil, nil)
	defer st.destroyCells()

	ec := evalCtx{st: st, vars: map[string]eusocia.Value{"mt": {Kind: eusocia.ValueBool, Bool: true}}}
	node := &eusocia.Node{
		ID:   "dyn-mt",
		Kind: eusocia.KindRef{Name: "cell"},
		Config: []eusocia.Attribute{
			{Name: "multi_tenant", Value: eusocia.Expr{Kind: eusocia.ExprIdent, Ident: "mt"}},
			mkAttr("command", litStr("echo hi")),
		},
	}
	res := execCellNode(context.Background(), context.Background(), node, ec, nil, nil)
	if res.err == nil || !strings.Contains(res.err.Error(), "multi_tenant_safe=true") {
		t.Fatalf("expected dynamic multi_tenant failure when MultiTenantSafe=false, got status=%s err=%v", res.status, res.err)
	}

	// Empty/invalid explicit command expression on cell node must fail rather than turn into scope-only success.
	safeRT := &probeCountCellRuntime{fakeCellRuntime: fakeCellRuntime{
		caps: eusocia.CellCapabilities{
			Backend:         "linux-ns",
			MaxTier:         uint8(eusocia.CellTierHardened),
			MultiTenantSafe: false,
		},
	}}
	st2 := newExecState(eusocia.Runtime{Cells: safeRT, WorkDir: t.TempDir()}, LocalOptions{}, eusocia.AdapterLockfile{}, &eusocia.IR{}, nil, nil)
	defer st2.destroyCells()
	ec2 := evalCtx{st: st2}
	badCmdNode := &eusocia.Node{
		ID:     "bad-cmd",
		Kind:   eusocia.KindRef{Name: "cell"},
		Config: []eusocia.Attribute{mkAttr("command", litStr(""))},
	}
	res2 := execCellNode(context.Background(), context.Background(), badCmdNode, ec2, nil, nil)
	if res2.err == nil {
		t.Fatalf("expected empty explicit command attr to return error instead of scope-only success")
	}

	// Scope-only cell node (no command/argv) succeeds and reuses cached Probe capabilities.
	scopeNode := &eusocia.Node{ID: "scope-only", Kind: eusocia.KindRef{Name: "cell"}}
	res3 := execCellNode(context.Background(), context.Background(), scopeNode, ec2, nil, nil)
	if res3.status != statusOK || res3.err != nil {
		t.Fatalf("expected pure scope-only cell to succeed, got status=%s err=%v", res3.status, res3.err)
	}
	if safeRT.probes != 1 {
		t.Fatalf("expected Probe to be cached per execState (1 call), got %d", safeRT.probes)
	}
}
