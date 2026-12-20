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
