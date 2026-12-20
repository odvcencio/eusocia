package ax

import (
	"bytes"
	"strings"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
)

func TestAXTarget_LowerAndEmitMultiDocYAML(t *testing.T) {
	timeout := 2 * time.Minute
	ir := &eusocia.IR{
		Metadata: eusocia.Metadata{Name: "ci-build"},
		Root: eusocia.Region{
			ID:   "root",
			Kind: eusocia.RegionSeq,
			Nodes: []eusocia.Node{
				{
					ID:    "n_test",
					Label: "test",
					Kind:  eusocia.KindRef{Dialect: "core", Name: "cell"},
					Controls: eusocia.Controls{
						Timeout: &timeout,
						Retry:   &eusocia.RetryPolicy{AdditionalAttempts: 2},
					},
					Config: []eusocia.Attribute{
						{Name: "image", Value: eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "golang:1.26"}}},
						{Name: "network", Value: eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "gateway"}}},
						{Name: "network_allowlist", Value: eusocia.Expr{Kind: eusocia.ExprList, List: []eusocia.Expr{
							{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "api.github.com"}},
						}}},
						{Name: "secrets", Value: eusocia.Expr{Kind: eusocia.ExprList, List: []eusocia.Expr{
							{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "GITHUB_TOKEN"}},
						}}},
						{Name: "argv", Value: eusocia.Expr{Kind: eusocia.ExprList, List: []eusocia.Expr{
							{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "go"}},
							{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "test"}},
						}}},
					},
				},
			},
		},
	}

	plan, diags := NewTarget().Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(diags) {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	var buf bytes.Buffer
	if err := NewEmitter().Emit(plan, &buf); err != nil {
		t.Fatalf("Emit failed: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"apiVersion: ax.io/v1alpha1",
		"kind: Gateway",
		"kind: SandboxTemplate",
		"kind: Workflow",
		`"api.github.com"`,
		`"GITHUB_TOKEN"`,
		`"golang:1.26"`,
		"retries: 2",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("emitted YAML missing %q:\n%s", want, out)
		}
	}
}

func TestAXTarget_RejectsUnsupportedConstructs(t *testing.T) {
	ir := &eusocia.IR{
		Root: eusocia.Region{
			ID:   "root",
			Kind: eusocia.RegionRace,
		},
	}
	diags := NewTarget().Validate(ir, eusocia.CheckOptions{})
	if !eusocia.HasErrors(diags) || diags[0].Code != "EUS4201" {
		t.Fatalf("expected EUS4201 for race region, got %+v", diags)
	}
}

func TestAXTarget_CoreCellRunAndGatewayRef(t *testing.T) {
	ir := &eusocia.IR{
		Metadata: eusocia.Metadata{Name: "dogfood_core_ax"},
		Root: eusocia.Region{
			ID:   "root",
			Kind: eusocia.RegionSeq,
			Nodes: []eusocia.Node{
				{
					ID:    "root.dogfood_core_ax.sandbox",
					Label: "sandbox",
					Kind:  eusocia.KindRef{Dialect: "core", Name: "cell", Version: "1"},
					Config: []eusocia.Attribute{
						{Name: "image", Value: eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "alpine:3.20"}}},
						{Name: "egress", Value: eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "gateway"}}},
						{Name: "network_allowlist", Value: eusocia.Expr{Kind: eusocia.ExprList, List: []eusocia.Expr{
							{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "api.openai.com"}},
						}}},
						{Name: "run", Value: eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "echo ok"}}},
					},
				},
			},
		},
	}
	plan, diags := NewTarget().Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(diags) {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	var buf bytes.Buffer
	if err := NewEmitter().Emit(plan, &buf); err != nil {
		t.Fatalf("Emit failed: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		`name: "dogfood-core-ax-gateway"`,
		`gateway: "dogfood-core-ax-gateway"`,
		`command: "echo ok"`,
		`"api.openai.com"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("emitted YAML missing %q:\n%s", want, out)
		}
	}
}

func TestAXTarget_BuckleySwarmAndWorkerLowering(t *testing.T) {
	ir := &eusocia.IR{
		Metadata: eusocia.Metadata{Name: "dogfood_ax"},
		Root: eusocia.Region{
			ID:   "root",
			Kind: eusocia.RegionSeq,
			Nodes: []eusocia.Node{
				{
					ID:    "root.dogfood_ax",
					Label: "dogfood_ax",
					Kind:  eusocia.KindRef{Dialect: "buckley", Name: "swarm", Version: "1"},
					Config: []eusocia.Attribute{
						{Name: "model", Value: eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "openai/gpt-6-luna"}}},
						{Name: "isolation", Value: eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "cell"}}},
						{Name: "egress", Value: eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "gateway"}}},
						{Name: "gateway_rules", Value: eusocia.Expr{Kind: eusocia.ExprList, List: []eusocia.Expr{
							{Kind: eusocia.ExprRecord, Record: map[string]eusocia.Expr{
								"host":   {Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "api.openai.com"}},
								"secret": {Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "OPENAI_API_KEY"}},
							}},
						}}},
					},
				},
				{
					ID:    "root.dogfood_ax.lint",
					Label: "lint",
					Kind:  eusocia.KindRef{Dialect: "buckley", Name: "worker", Version: "1"},
					Config: []eusocia.Attribute{
						{Name: "resources", Value: eusocia.Expr{Kind: eusocia.ExprList, List: []eusocia.Expr{
							{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "pkg/example"}},
						}}},
						{Name: "verification_command", Value: eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "go vet ./pkg/example"}}},
						{Name: "initial_task", Value: eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "Check pkg/example"}}},
					},
				},
				{
					ID:    "root.dogfood_ax.fix",
					Label: "fix",
					Kind:  eusocia.KindRef{Dialect: "buckley", Name: "worker", Version: "1"},
					Config: []eusocia.Attribute{
						{Name: "depends_on", Value: eusocia.Expr{Kind: eusocia.ExprList, List: []eusocia.Expr{
							{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "lint"}},
						}}},
						{Name: "resources", Value: eusocia.Expr{Kind: eusocia.ExprList, List: []eusocia.Expr{
							{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "pkg/example/fix.go"}},
						}}},
						{Name: "initial_task", Value: eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "Fix pkg/example"}}},
					},
				},
			},
		},
	}
	planIface, diags := NewTarget().Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(diags) {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	p := planIface.(*Plan)
	if len(p.Steps) != 2 {
		t.Fatalf("got %d steps, want 2 (swarm must not emit a step): %+v", len(p.Steps), p.Steps)
	}
	var buf bytes.Buffer
	if err := NewEmitter().Emit(p, &buf); err != nil {
		t.Fatalf("Emit failed: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"kind: Gateway",
		`name: "dogfood-ax-gateway"`,
		`"api.openai.com"`,
		`"OPENAI_API_KEY"`,
		`isolation: "cell"`,
		`gateway: "dogfood-ax-gateway"`,
		`kind: "buckley.worker"`,
		`model: "openai/gpt-6-luna"`,
		`task: "Check pkg/example"`,
		`verifyCommand: "go vet ./pkg/example"`,
		`- "pkg/example"`,
		`dependsOn:`,
		`- "root.dogfood_ax.lint"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("emitted YAML missing %q:\n%s", want, out)
		}
	}
}

func TestAXTarget_ExplicitGatewayDenyAll(t *testing.T) {
	ir := &eusocia.IR{
		Metadata: eusocia.Metadata{Name: "deny_all"},
		Root: eusocia.Region{
			ID:   "root",
			Kind: eusocia.RegionSeq,
			Nodes: []eusocia.Node{
				{
					ID:    "root.deny_all.worker",
					Label: "worker",
					Kind:  eusocia.KindRef{Dialect: "buckley", Name: "worker", Version: "1"},
					Config: []eusocia.Attribute{
						{Name: "egress", Value: eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "gateway"}}},
						{Name: "initial_task", Value: eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "Isolated work"}}},
					},
				},
			},
		},
	}
	plan, diags := NewTarget().Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(diags) {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	var buf bytes.Buffer
	if err := NewEmitter().Emit(plan, &buf); err != nil {
		t.Fatalf("Emit failed: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"kind: Gateway",
		`name: "deny-all-gateway"`,
		"allowlist: []",
		`gateway: "deny-all-gateway"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("emitted YAML missing %q:\n%s", want, out)
		}
	}
}
