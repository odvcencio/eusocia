package runui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func setupControlFixture(t *testing.T) (*ControlCenter, string) {
	t.Helper()
	dir := t.TempDir()
	wf1 := filepath.Join(dir, "alpha.eus")
	wf1Src := `param greeting: string = "hello"

pipeline "alpha" {
  exec "say" {
    argv = ["echo", greeting]
  }
}`
	wf2 := filepath.Join(dir, "beta.eus")
	wf2Src := `pipeline "beta" {
  exec "prep" {
    argv = ["echo", "prep"]
  }
  approve "gate" {
    after prep
    message = "SECRET_CANARY_GATE_MSG"
  }
  exec "finish" {
    after gate
    argv = ["touch", "beta.done"]
  }
}`
	broken := filepath.Join(dir, "broken.eus")
	if err := os.WriteFile(wf1, []byte(wf1Src), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wf2, []byte(wf2Src), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(broken, []byte("pipeline \"broken\" { @@@ }"), 0o600); err != nil {
		t.Fatal(err)
	}

	cc, err := NewControlCenter(t.Context(), ControlOptions{
		Dir:            dir,
		HistoryBackend: "json",
	})
	if err != nil {
		t.Fatal(err)
	}
	return cc, dir
}

func waitControlRun(t *testing.T, cc *ControlCenter, runID, wantStatus string) RunSummary {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for {
		ov, err := cc.Overview()
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range ov.Runs {
			if r.RunID == runID && (wantStatus == "" || r.Status == wantStatus) {
				if wantStatus == "running" {
					return r
				}
				if ov.ActiveRuns == 0 {
					return r
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for run %s status=%s", runID, wantStatus)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestControlCenterDiscoveryAndCheck(t *testing.T) {
	cc, _ := setupControlFixture(t)
	if cc.DefaultTab() != "overview" {
		t.Fatalf("expected default tab overview, got %q", cc.DefaultTab())
	}

	wfs, err := cc.Workflows()
	if err != nil {
		t.Fatal(err)
	}
	if len(wfs) != 3 {
		t.Fatalf("expected 3 discovered workflows (including broken), got %d", len(wfs))
	}
	var alpha, broken *WorkflowEntry
	for i := range wfs {
		switch wfs[i].ID {
		case "alpha.eus":
			alpha = &wfs[i]
		case "broken.eus":
			broken = &wfs[i]
		}
	}
	if alpha == nil || len(alpha.Params) != 1 || alpha.Params[0].Name != "greeting" || alpha.Params[0].Default != "hello" {
		t.Fatalf("unexpected alpha workflow metadata: %+v", alpha)
	}
	if broken == nil || broken.CompileError == "" {
		t.Fatalf("expected broken.eus compile error to be recorded gracefully: %+v", broken)
	}

	bad := cc.CheckSource(DispatchRequest{
		Mode:   "source",
		Source: `pipeline "bad" { exec "x" { nope = 1 } }`,
	})
	if bad.OK || len(bad.Diagnostics) == 0 {
		t.Fatalf("expected diagnostics for invalid .eus source, got %+v", bad)
	}

	good := cc.CheckSource(DispatchRequest{
		Mode:   "source",
		Source: "pipeline \"ok\" {\n  exec \"a\" { argv = [\"echo\", \"1\"] }\n  exec \"b\" { after a\n argv = [\"echo\", \"2\"] }\n}",
	})
	if !good.OK || good.WaveCount != 2 || good.StepCount != 2 || good.PlanHash == "" {
		t.Fatalf("expected valid check response, got %+v", good)
	}
}

func TestControlCenterDispatchOverviewAndEvents(t *testing.T) {
	cc, dir := setupControlFixture(t)

	// Workspace launch with parameter override.
	l1, err := cc.Launch(DispatchRequest{
		Mode:        "workspace",
		Environment: "alpha.eus",
		Params:      map[string]string{"greeting": "world"},
	})
	if err != nil {
		t.Fatal(err)
	}
	r1 := waitControlRun(t, cc, l1.RunID, "ok")
	if r1.StepDone != 1 || r1.StepTotal != 1 {
		t.Fatalf("expected 1/1 done for alpha run, got %+v", r1)
	}

	// Inline source launch + SaveAs workspace persistence + traversal guard.
	if _, err := cc.Launch(DispatchRequest{
		Mode:   "source",
		Source: `pipeline "evil" { exec "e" { argv = ["echo", "1"] } }`,
		SaveAs: "../escape.eus",
	}); err == nil {
		t.Fatal("expected SaveAs path traversal error")
	}

	l2, err := cc.Launch(DispatchRequest{
		Mode:   "source",
		SaveAs: "custom/gamma.eus",
		Source: `pipeline "gamma" {
  exec "one" { argv = ["echo", "one"] }
  exec "two" { after one
    argv = ["touch", "gamma.done"]
  }
}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitControlRun(t, cc, l2.RunID, "ok")
	if _, err := os.Stat(filepath.Join(dir, "custom", "gamma.eus")); err != nil {
		t.Fatalf("expected saved workflow file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "gamma.done")); err != nil {
		t.Fatalf("expected dispatched custom workflow side effect: %v", err)
	}

	// Approval workflow + fleet Overview + RunEvents redaction.
	l3, err := cc.Launch(DispatchRequest{
		Mode:        "workspace",
		Environment: "beta.eus",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitControlRun(t, cc, l3.RunID, "waiting")

	ov, err := cc.Overview()
	if err != nil {
		t.Fatal(err)
	}
	if ov.Metrics.TotalRuns < 3 || ov.Metrics.Passed < 2 || ov.Metrics.Waiting != 1 {
		t.Fatalf("unexpected fleet metrics: %+v", ov.Metrics)
	}
	if len(ov.Attention) == 0 || ov.Attention[0].RunID != l3.RunID {
		t.Fatalf("expected waiting run %s in attention queue, got %+v", l3.RunID, ov.Attention)
	}
	if len(ov.Pipelines) < 3 || len(ov.StepRollups) == 0 || len(ov.Trend) < 3 {
		t.Fatalf("expected pipelines, step rollups, and trend populated: %+v", ov)
	}

	events, err := cc.RunEvents(l3.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) < 3 {
		t.Fatalf("expected >= 3 journal events for waiting run, got %d", len(events))
	}
	rawEvents, _ := json.Marshal(events)
	if strings.Contains(string(rawEvents), "SECRET_CANARY_GATE_MSG") {
		t.Fatalf("sensitive wait message leaked in events: %s", rawEvents)
	}

	// Unsaved inline source launch with approval gate must bind its ad-hoc env ID and inline actions.
	l4, err := cc.Launch(DispatchRequest{
		Mode: "source",
		Source: `pipeline "deploy" {
  exec "t" { argv = ["echo", "ok"] }
  approve "gate" { after t
    message = "Approve?"
  }
}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if l4.Pipeline != "deploy" {
		t.Fatalf("expected inline pipeline name 'deploy', got %q", l4.Pipeline)
	}
	waitControlRun(t, cc, l4.RunID, "waiting")
	ov2, err := cc.Overview()
	if err != nil {
		t.Fatal(err)
	}
	var foundGate bool
	for _, att := range ov2.Attention {
		if att.RunID == l4.RunID {
			foundGate = true
			if att.Pipeline != "deploy" || len(att.Actions) == 0 || att.Actions[0] != "approve" {
				t.Fatalf("unexpected inline attention item: %+v", att)
			}
		}
	}
	if !foundGate {
		t.Fatalf("expected inline waiting run %s in attention queue", l4.RunID)
	}
}

func TestControlCenterHTTPAndStrictCSP(t *testing.T) {
	cc, dir := setupControlFixture(t)
	h := handler(cc, "127.0.0.1:8123", "/cc/")

	req := func(method, path, body, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1:8123/cc/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	for _, tab := range []string{"overview", "workflows", "dispatch"} {
		res := req("GET", "?tab="+tab, "", "")
		if res.Code != http.StatusOK {
			t.Fatalf("GET tab=%s failed: %d", tab, res.Code)
		}
		html := res.Body.String()
		if strings.Contains(html, "style=") {
			t.Fatalf("CSP violation: inline style= found on tab=%s", tab)
		}
		if strings.Contains(html, "SECRET_CANARY_GATE_MSG") {
			t.Fatalf("canary wait message leaked on tab=%s", tab)
		}
	}

	if res := req("POST", "api/check", `{"mode":"source","source":"pipeline \"x\" { exec \"a\" { argv = [\"echo\",\"ok\"] } }"}`, "https://attacker.invalid"); res.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-origin POST, got %d", res.Code)
	}
	res := req("POST", "api/check", `{"mode":"source","source":"pipeline \"x\" { exec \"a\" { argv = [\"echo\",\"ok\"] } }"}`, "")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"ok":true`) {
		t.Fatalf("unexpected api/check response (%d): %s", res.Code, res.Body.String())
	}

	schemaRes := req("GET", "api/schema", "", "")
	if schemaRes.Code != http.StatusOK || !strings.Contains(schemaRes.Body.String(), `"dialect":"core"`) {
		t.Fatalf("unexpected api/schema response (%d): %s", schemaRes.Code, schemaRes.Body.String())
	}

	dispatchRes := req("GET", "?tab=dispatch", "", "")
	if !strings.Contains(dispatchRes.Body.String(), "Kind reference") || !strings.Contains(dispatchRes.Body.String(), "btn-insert-snippet") {
		t.Fatalf("missing kind reference drawer on dispatch tab")
	}

	var streamSrv *httptest.Server
	streamSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler(cc, streamSrv.Listener.Addr().String(), "/cc/").ServeHTTP(w, r)
	}))
	defer func() {
		streamSrv.CloseClientConnections()
		streamSrv.Close()
	}()
	resp, err := http.Get(streamSrv.URL + "/cc/api/stream")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		_ = resp.Body.Close()
		t.Fatalf("unexpected stream status/type: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	buf := make([]byte, 512)
	n, _ := resp.Body.Read(buf)
	_ = resp.Body.Close()
	if !strings.Contains(string(buf[:n]), "event: ready") {
		t.Fatalf("expected SSE ready event, got %q", string(buf[:n]))
	}

	// Verify HideLabels blocks inline source dispatch and redacts events.
	redacted, err := NewControlCenter(t.Context(), ControlOptions{
		Dir:        dir,
		Visibility: Visibility{HideLabels: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	rh := handler(redacted, "127.0.0.1:8123", "/cc/")
	rec := httptest.NewRecorder()
	post := httptest.NewRequest("POST", "http://127.0.0.1:8123/cc/api/dispatch", strings.NewReader(`{"mode":"source","source":"pipeline \"x\" { exec \"a\" { argv = [\"echo\",\"1\"] } }"}`))
	post.Header.Set("Content-Type", "application/json")
	rh.ServeHTTP(rec, post)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for inline dispatch with HideLabels, got %d", rec.Code)
	}
}
