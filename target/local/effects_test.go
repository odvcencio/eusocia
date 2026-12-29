package local

import (
	"context"
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
)

func TestEffectRetryPreflight(t *testing.T) {
	for _, tc := range []struct {
		name               string
		effects            []eusocia.Effect
		enclosing, allowed bool
	}{
		{"write", []eusocia.Effect{"external.write"}, false, false},
		{"unknown", []eusocia.Effect{"vendor.post", "idempotent"}, false, false},
		{"write with stable key", []eusocia.Effect{"external.write", "idempotent"}, false, true},
		{"enclosing retry changes key", []eusocia.Effect{"external.write", "idempotent"}, true, false},
		{"clock", []eusocia.Effect{"clock"}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var keys []string
			handler := func(_ context.Context, req NodeRequest) (NodeResponse, error) {
				keys = append(keys, req.IdempotencyKey)
				if len(keys) == 1 {
					return NodeResponse{Status: statusDomain}, nil
				}
				return NodeResponse{Status: statusOK}, nil
			}
			n := eusocia.Node{ID: "task", Kind: eusocia.KindRef{Dialect: "fake", Name: "post"}, Effects: tc.effects}
			r := eusocia.Region{ID: "root", Kind: eusocia.RegionGraph, Nodes: []eusocia.Node{n}}
			retry := &eusocia.RetryPolicy{AdditionalAttempts: 1}
			if tc.enclosing {
				r.Controls.Retry = retry
			} else {
				r.Nodes[0].Controls.Retry = retry
			}
			exec := NewExecutor(LocalOptions{KindHandlers: map[string]NodeHandler{"fake.post": handler}})
			rec, err := exec.Execute(context.Background(), lowerOrFail(t, baseIR(r)), testRuntime(t.TempDir(), t.TempDir(), nil))
			if !tc.allowed {
				if err == nil || !strings.Contains(err.Error(), "EUS1506") || len(keys) != 0 {
					t.Fatalf("rejected retry ran %d calls, err=%v", len(keys), err)
				}
			} else if err != nil || !rec.Succeeded || len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
				t.Fatalf("retry keys=%v, succeeded=%t, err=%v", keys, rec.Succeeded, err)
			}
		})
	}
}

func TestCacheAvoidsUnpinnedHandlersAndSecretInputs(t *testing.T) {
	rt := testRuntime(t.TempDir(), t.TempDir(), map[string]string{"token": "private-token"})
	n := shellNode("step", "printf safe")
	n.Controls.Cache = &eusocia.CachePolicy{Key: []eusocia.Expr{litStr("fixed")}}
	run := func(opts LocalOptions, wantHit bool) {
		t.Helper()
		ir := baseIR(eusocia.Region{ID: "root", Kind: eusocia.RegionGraph, Nodes: []eusocia.Node{n}})
		rec, err := NewExecutor(opts).Execute(context.Background(), lowerOrFail(t, ir), rt)
		if err != nil || !rec.Succeeded || rec.Diagnostic.Steps[0].CacheHit != wantHit {
			t.Fatalf("want cache hit %t: err=%v rec=%+v", wantHit, err, rec)
		}
	}
	run(LocalOptions{}, false)
	run(LocalOptions{}, true)
	called := false
	run(LocalOptions{KindHandlers: map[string]NodeHandler{"core.shell": func(_ context.Context, req NodeRequest) (NodeResponse, error) {
		called = true
		return NodeResponse{}, nil
	}}}, false)
	if !called {
		t.Fatal("cached result skipped the test double")
	}
	nested := eusocia.Value{Kind: eusocia.ValueMap, Map: map[string]eusocia.Value{"token": {Kind: eusocia.ValueSecretRef, SecretRef: "token"}}}
	n.Config = append(n.Config, mkAttr("env", eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &nested}))
	run(LocalOptions{}, false)
	run(LocalOptions{}, false)
}
