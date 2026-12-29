package runui

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/target/local"
)

func fixture(t *testing.T) (*Runner, string) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "demo.eus")
	src := []byte(`pipeline "demo" {
  exec "make" { argv = ["echo","CANARY-DO-NOT-EXPOSE"] }
  approve "ship" {
   after make
   message = "CANARY-DO-NOT-EXPOSE"
  }
  exec "publish" {
   after ship
   argv = ["touch","published"]
  }
 }`)
	if err := os.WriteFile(file, src, 0600); err != nil {
		t.Fatal(err)
	}
	ir, ds, err := compile.File(file, compile.Options{TargetName: local.TargetID})
	if err != nil || eusocia.HasErrors(ds) {
		t.Fatal(err, ds)
	}
	w, err := NewRunner(t.Context(), "local", dir, file, ir, local.LocalOptions{HistoryBackend: "json"}, Visibility{})
	if err != nil {
		t.Fatal(err)
	}
	return w, file
}

func wait(t *testing.T, b Backend, status string) Environment {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for {
		envs, err := b.Environments()
		if err != nil {
			t.Fatal(err)
		}
		e := envs[0]
		if !e.Busy && (status == "" || len(e.Runs) > 0 && e.Runs[0].Status == status) {
			return e
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for %s: %+v", status, e)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRunnerActions(t *testing.T) {
	w, path := fixture(t)
	e := wait(t, w, "")
	c := Command{Environment: e.ID, Plan: e.Plan, Action: "drain"}
	if err := w.Dispatch(c); err != nil {
		t.Fatal(err)
	}
	c.Action = "start"
	if w.Dispatch(c) == nil {
		t.Fatal("started on drained environment")
	}
	c.Action = "enable"
	if err := w.Dispatch(c); err != nil {
		t.Fatal(err)
	}
	c.Action = "start"
	if err := w.Dispatch(c); err != nil {
		t.Fatal(err)
	}
	e = wait(t, w, "waiting")
	check := e.Runs[0]
	c = Command{"approve", e.ID, e.Plan, check.ID, check.Revision, check.Node}
	bad := c
	bad.Node = "other"
	if w.Dispatch(bad) == nil {
		t.Fatal("wrong node")
	}
	var count atomic.Int32
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if w.Dispatch(c) == nil {
				count.Add(1)
			}
		})
	}
	wg.Wait()
	if count.Load() != 1 {
		t.Fatal("expected exactly one accepted decision", count.Load())
	}
	c.Action = "resume"
	if w.Dispatch(c) == nil {
		t.Fatal("stale revision allowed")
	}
	c.Revision = wait(t, w, "waiting").Runs[0].Revision
	if err := w.Dispatch(c); err != nil {
		t.Fatal(err)
	}
	final := wait(t, w, "ok")
	if final.Runs[0].Resumes != 1 {
		t.Fatal("not resumed")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "published")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if w.Dispatch(Command{Environment: e.ID, Plan: e.Plan, Action: "start"}) == nil {
		t.Fatal("changed file ran")
	}
}

func TestScopedSurface(t *testing.T) {
	w, _ := fixture(t)
	e := wait(t, w, "")
	if err := w.Dispatch(Command{Action: "start", Environment: e.ID, Plan: e.Plan}); err != nil {
		t.Fatal(err)
	}
	e = wait(t, w, "waiting")
	const host = "127.0.0.1:8123"
	s := Surface{Role: "reader", AllowAction: func(string) bool { return false },
		Fingerprints: map[string]string{"input_sha256": e.Source},
		CSS:          "test-style", Render: func(_ []Environment, _, _ string, page bool) string {
			if page {
				return "page"
			}
			return "fragment"
		}}
	h := s.Handler(w, host, "/view-only/")
	call := func(path, body string) string {
		method := "GET"
		if body != "" {
			method = "POST"
		}
		req := httptest.NewRequest(method, "http://"+host+"/view-only/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	if call("", "") != "page" || call("view", "") != "fragment" || call("surface.css", "") != "test-style" {
		t.Fatal("custom surface missing")
	}
	manifest := call("webmcp.json", "")
	var catalog struct {
		Role        string
		MCPEndpoint string
		Tools       []operation
	}
	if err := json.Unmarshal([]byte(manifest), &catalog); err != nil || catalog.Role != "reader" || catalog.MCPEndpoint != "/view-only/mcp" || len(catalog.Tools) != 4 {
		t.Fatalf("manifest: %v %s", err, manifest)
	}
	for _, op := range catalog.Tools {
		if !op.Annotations.ReadOnlyHint || op.OutputSchema["type"] != "object" || len(op.Examples) != 1 || len(op.Requirements) > 0 {
			t.Fatalf("reader operation: %+v", op)
		}
	}
	if strings.Contains(manifest, `"name":"approve"`) || !strings.Contains(manifest, "get_run") {
		t.Fatal("wrong manifest scope")
	}
	r := e.Runs[0]
	rpc := func(name string, args map[string]string) string {
		payload, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
		return call("mcp", string(payload))
	}
	args := map[string]string{"environment": e.ID, "run_id": r.ID}
	got := rpc("get_run", args)
	if !strings.Contains(got, r.ID) || !strings.Contains(got, e.Source) || !strings.Contains(got, `"actions":[]`) {
		t.Fatal("wrong read-only report")
	}
	args["revision"], args["plan"], args["node"] = r.Revision, e.Plan, r.Node
	if strings.Contains(rpc("approve", args), "accepted") || wait(t, w, "waiting").Runs[0].Decision != "" {
		t.Fatal("denied tool was executed")
	}
}

func TestPrivateConsole(t *testing.T) {
	w, _ := fixture(t)
	e := wait(t, w, "")
	if err := w.Dispatch(Command{Action: "start", Environment: e.ID, Plan: e.Plan}); err != nil {
		t.Fatal(err)
	}
	e = wait(t, w, "waiting")
	h := handler(w, "127.0.0.1:8123", "/private/")
	request := func(method, path, body, host, origin string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(context.Background(), method, "http://"+host+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if strings.Contains(res.Body.String(), "CANARY") || strings.Contains(res.Body.String(), w.dir) {
			t.Fatal("private field in browser response")
		}
		return res
	}
	host := "127.0.0.1:8123"
	rpc := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"inspect_workflow","arguments":{"environment":"local"}}}`
	if request("GET", "/", "", host, "").Code != 404 || request("GET", "/private/", "", "attacker.invalid", "").Code != 404 || request("POST", "/private/mcp", rpc, host, "https://attacker.invalid").Code != 403 {
		t.Fatal("session or origin not enforced")
	}
	body := request("GET", "/private/", "", host, "").Body.String()
	if !strings.Contains(body, "Waiting at ship") {
		t.Fatal("missing waiting view")
	}
	tools := request("GET", "/private/webmcp.json", "", host, "").Body.String()
	for name := range labels {
		if !strings.Contains(tools, `"name":"`+name+`"`) {
			t.Errorf("missing tool for button %s", name)
		}
	}
	res := request("POST", "/private/mcp", rpc, host, "").Body.String()
	if !json.Valid([]byte(res)) || !strings.Contains(res, e.Runs[0].ID) {
		t.Fatal("missing run from MCP")
	}
	invalid := strings.Replace(rpc, `"local"`, `"local","secret":"forbidden"`, 1)
	if !strings.Contains(request("POST", "/private/mcp", invalid, host, "").Body.String(), `"isError":true`) {
		t.Fatal("unexpected input accepted")
	}
}

func TestRedactionBeforeTransport(t *testing.T) {
	dir := t.TempDir()
	src := []byte(`pipeline "CANARY_PIPELINE" {
  exec "CANARY_TASK" {
   argv = ["echo", "CANARY_COMMAND"]
   env = { CANARY_ENV = secret("CANARY_KEY") }
  }
 }`)
	file := filepath.Join(dir, "CANARY_FILE.eus")
	ir, ds, err := compile.Source(file, src, compile.Options{TargetName: local.TargetID})
	if err != nil || eusocia.HasErrors(ds) {
		t.Fatal(err, ds)
	}
	w, err := NewRunner(t.Context(), "local", dir, file, ir, local.LocalOptions{}, Visibility{HideLabels: true})
	if err != nil {
		t.Fatal(err)
	}
	e := wait(t, w, "")
	if s := e.Steps[0]; s.Secret != "reference" || !s.Environment || !s.Command || s.ID != "step-01" {
		t.Fatalf("missing protection metadata %+v", s)
	}
	raw, _ := json.Marshal(e)
	if strings.Contains(string(raw), "CANARY") {
		t.Fatal("canary in worker report")
	}
	h := handler(w, "127.0.0.1:8123", "/private/")
	for _, path := range []string{"", "view", "webmcp.json", "mcp"} {
		method := "GET"
		if path == "mcp" {
			method = "POST"
		}
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"inspect_step","arguments":{"environment":"local","node":"step-01"}}}`
		req := httptest.NewRequest(method, "http://127.0.0.1:8123/private/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		got := rec.Body.String()
		if rec.Code != 200 || strings.Contains(got, "CANARY") {
			t.Fatalf("unsafe response on %s", path)
		}
		if path == "mcp" && !strings.Contains(got, `"secret_handling":"reference"`) {
			t.Fatal("missing MCP redaction metadata")
		}
		if path == "" && !strings.Contains(got, "Secret name and value") {
			t.Fatal("missing redaction explanation")
		}
	}
}

func TestStepDepsAndRedaction(t *testing.T) {
	w, _ := fixture(t)
	e := wait(t, w, "")
	depsByID := map[string][]string{}
	for _, s := range e.Steps {
		depsByID[nodeName(s.ID)] = s.Deps
	}
	if !strings.Contains(strings.Join(depsByID["ship"], ","), "make") {
		t.Fatalf("expected ship deps to contain make, got %v", depsByID["ship"])
	}
	if !strings.Contains(strings.Join(depsByID["publish"], ","), "ship") {
		t.Fatalf("expected publish deps to contain ship, got %v", depsByID["publish"])
	}

	dir := t.TempDir()
	src := []byte(`pipeline "CANARY_PIPELINE" {
  exec "CANARY_FIRST" {
   argv = ["echo", "CANARY_CMD_1"]
  }
  exec "CANARY_SECOND" {
   after CANARY_FIRST
   argv = ["echo", "CANARY_CMD_2"]
   env = { CANARY_ENV = secret("CANARY_KEY") }
  }
 }`)
	file := filepath.Join(dir, "CANARY_FILE.eus")
	ir, ds, err := compile.Source(file, src, compile.Options{TargetName: local.TargetID})
	if err != nil || eusocia.HasErrors(ds) {
		t.Fatal(err, ds)
	}
	redacted, err := NewRunner(t.Context(), "local", dir, file, ir, local.LocalOptions{}, Visibility{HideLabels: true})
	if err != nil {
		t.Fatal(err)
	}
	re := wait(t, redacted, "")
	if len(re.Steps) != 2 || len(re.Steps[1].Deps) != 1 || re.Steps[1].Deps[0] != "step-01" {
		t.Fatalf("expected redacted deps [step-01], got %+v", re.Steps)
	}
	raw, _ := json.Marshal(re)
	if strings.Contains(string(raw), "CANARY") {
		t.Fatalf("canary leaked in Environment JSON: %s", raw)
	}
	h := handler(redacted, "127.0.0.1:8123", "/private/")
	for _, path := range []string{"", "view", "webmcp.json", "mcp"} {
		method := "GET"
		if path == "mcp" {
			method = "POST"
		}
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"inspect_workflow","arguments":{"environment":"local"}}}`
		req := httptest.NewRequest(method, "http://127.0.0.1:8123/private/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 200 || strings.Contains(rec.Body.String(), "CANARY") {
			t.Fatalf("canary leaked on %s (code %d)", path, rec.Code)
		}
	}
}

func TestRecoverableCrashedRun(t *testing.T) {
	w, path := fixture(t)
	e := wait(t, w, "")
	runID := "run-crashed-1"
	runDir := filepath.Join(w.store.Root(), runID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	state, err := json.Marshal(map[string]any{
		"run_id":             runID,
		"pipeline_id":        e.Pipeline,
		"source_path":        path,
		"semantic_plan_hash": e.Plan,
		"status":             "running",
		"started_at":         now,
		"updated_at":         now,
		"active_pid":         999999,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}
	envs, err := w.Environments()
	if err != nil {
		t.Fatal(err)
	}
	r, ok := envs[0].Find(runID)
	if !ok {
		t.Fatalf("missing synthetic crashed run %s", runID)
	}
	if r.Recoverable != "crashed_pid" {
		t.Fatalf("expected recoverable=crashed_pid, got %q", r.Recoverable)
	}
	actions := envs[0].Actions(r)
	if len(actions) != 1 || actions[0] != "resume" {
		t.Fatalf("expected [resume] action for crashed run, got %v", actions)
	}
	h := handler(w, "127.0.0.1:8123", "/private/")
	req := httptest.NewRequest("GET", "http://127.0.0.1:8123/private/?run="+runID, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	html := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(html, "Worker exited") || !strings.Contains(html, "recoverable") {
		t.Fatalf("expected recovery UI in response (code %d)", rec.Code)
	}
}

func TestStrictCSPNoInlineStyles(t *testing.T) {
	w, _ := fixture(t)
	e := wait(t, w, "")
	if err := w.Dispatch(Command{Action: "start", Environment: e.ID, Plan: e.Plan}); err != nil {
		t.Fatal(err)
	}
	wait(t, w, "waiting")
	h := handler(w, "127.0.0.1:8123", "/private/")
	for _, p := range []string{"/private/", "/private/view"} {
		req := httptest.NewRequest("GET", "http://127.0.0.1:8123"+p, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		html := rec.Body.String()
		if rec.Code != 200 {
			t.Fatalf("unexpected status %d for %s", rec.Code, p)
		}
		if strings.Contains(html, "style=") {
			t.Fatalf("CSP violation: inline style= found in %s", p)
		}
		for _, want := range []string{"progress-svg", "dag-edges", "wf-svg", "run-filter", "data-deps"} {
			if !strings.Contains(html, want) {
				t.Fatalf("missing %q in %s", want, p)
			}
		}
		if p == "/private/" {
			for _, want := range []string{"confirm-dialog", "theme-toggle", "sync-toggle"} {
				if !strings.Contains(html, want) {
					t.Fatalf("missing %q in full page %s", want, p)
				}
			}
		}
	}
	jsBytes, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(jsBytes), ".style.") {
		t.Fatal("CSP violation: .style. assignment found in static/app.js")
	}
}
