package runui

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/odvcencio/eusocia"
	"m31labs.dev/gosx/webmcp"
	"m31labs.dev/gosx/webmcp/wire"
)

//go:embed static
var files embed.FS

type tool struct {
	name, description string
	fields            []string
	read              bool
}

// Surface lets a private controller reuse the console's GoSX assets, MCP
// protocol and live refresh with its own view. Scope is assigned by the host,
// never by an RPC argument. Backends must authorize commands independently.
// A zero Surface selects the single-operator console.
type Surface struct {
	Role        string
	AllowAction func(string) bool
	Render      func(envs []Environment, environment, run string, page bool) string
	CSS         string
	// Fingerprints names immutable inputs bound by the host to this session.
	// Only publish non-sensitive digests, never paths or raw input values.
	Fingerprints map[string]string
}

func (s Surface) catalog(b Backend) []webmcp.Tool[struct{}] {
	env := []string{"environment", "plan"}
	run := []string{"environment", "plan", "run_id", "revision", "node"}
	var tools []webmcp.Tool[struct{}]
	for _, t := range []tool{
		{"list_environments", "List connected environments and their pinned plans.", []string{}, true},
		{"inspect_workflow", "Read the execution waves and available runs for one environment.", []string{"environment"}, true},
		{"inspect_step", "Read safe step metadata and redaction flags. No secret, command or output values.", []string{"environment", "node"}, true},
		{"get_run", "Inspect one run, including the current revision, decision and allowed actions.", []string{"environment", "run_id"}, true},
		{"start", "Start the selected trusted workflow. It may execute commands.", env, false},
		{"drain", "Stop accepting new runs. Existing runs can finish.", env, false},
		{"enable", "Accept new runs again.", env, false},
		{"approve", "Approve this exact waiting node. Inspect the run for a pending resume.", run, false},
		{"reject", "Reject this exact waiting node. Inspect the run for a pending resume.", run, false},
		{"resume", "Resume this revision, retrying failed work.", run, false},
		{"signal", "Send the pending signal with no payload.", run, false},
		{"cancel", "Cancel a running workflow owned by this runner.", run, false},
	} {
		if !t.read && s.AllowAction != nil && !s.AllowAction(t.name) {
			continue
		}
		props := map[string]any{}
		for _, key := range t.fields {
			props[key] = map[string]string{"type": "string"}
		}
		tools = append(tools, webmcp.Tool[struct{}]{
			Name: t.name, Description: t.description,
			Annotations: wire.Annotations{ReadOnlyHint: t.read, IdempotentHint: t.read, DestructiveHint: !t.read, OpenWorldHint: !t.read},
			InputSchema: map[string]any{"type": "object", "properties": props, "required": t.fields, "additionalProperties": false},
			Execute: func(_ context.Context, _ struct{}, raw json.RawMessage) (any, error) {
				var args map[string]*string
				if json.Unmarshal(raw, &args) != nil || len(args) != len(t.fields) {
					return nil, errors.New("unexpected tool arguments")
				}
				for _, k := range t.fields {
					if args[k] == nil || k != "node" && *args[k] == "" {
						return nil, errors.New("missing argument: " + k)
					}
				}
				var c Command
				if json.Unmarshal(raw, &c) != nil {
					return nil, errors.New("invalid command")
				}
				c.Action = t.name
				if !t.read {
					if err := b.Dispatch(c); err != nil {
						return nil, err
					}
					return map[string]string{"accepted": t.name, "environment": c.Environment}, nil
				}
				envs, err := b.Environments()
				if err != nil {
					return nil, err
				}
				if t.name == "list_environments" {
					items := make([]Environment, 0, len(envs))
					for _, e := range envs {
						e.Runs = nil
						e.Steps = nil
						items = append(items, e)
					}
					return map[string]any{"environments": items}, nil
				}
				for _, e := range envs {
					if e.ID != c.Environment {
						continue
					}
					if t.name == "inspect_workflow" {
						return e, nil
					}
					if t.name == "inspect_step" {
						for _, s := range e.Steps {
							if s.ID == c.Node {
								return s, nil
							}
						}
						return nil, errors.New("unknown step")
					}
					if r, ok := e.Find(c.RunID); ok {
						actions := e.Actions(r)
						if s.AllowAction != nil {
							actions = slices.DeleteFunc(actions, func(action string) bool { return !s.AllowAction(action) })
						}
						report := map[string]any{"environment": e.ID, "plan": e.Plan, "run": r, "actions": actions, "steps": e.Steps, "labels_hidden": e.LabelsHidden}
						if len(s.Fingerprints) > 0 {
							report["fingerprints"] = s.Fingerprints
						}
						return report, nil
					}
				}
				return nil, errors.New("unknown environment or run")
			},
		})
	}
	if cb, ok := b.(ControlBackend); ok {
		tools = append(tools,
			webmcp.Tool[struct{}]{
				Name:        "get_overview",
				Description: "Read fleet-wide run metrics, active attention items, pipeline summaries, and recent runs across all workflows.",
				Annotations: wire.Annotations{ReadOnlyHint: true, IdempotentHint: true},
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
				Execute: func(_ context.Context, _ struct{}, raw json.RawMessage) (any, error) {
					return cb.Overview()
				},
			},
			webmcp.Tool[struct{}]{
				Name:        "list_workflows",
				Description: "List discovered workspace workflows, parameters, and compilation health.",
				Annotations: wire.Annotations{ReadOnlyHint: true, IdempotentHint: true},
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
				Execute: func(_ context.Context, _ struct{}, raw json.RawMessage) (any, error) {
					wfs, err := cb.Workflows()
					if err != nil {
						return nil, err
					}
					return map[string]any{"workflows": wfs}, nil
				},
			},
			webmcp.Tool[struct{}]{
				Name:        "get_run_events",
				Description: "Read the allowlisted durable execution journal timeline for one run.",
				Annotations: wire.Annotations{ReadOnlyHint: true, IdempotentHint: true},
				InputSchema: map[string]any{
					"type":                 "object",
					"properties":           map[string]any{"run_id": map[string]string{"type": "string"}},
					"required":             []string{"run_id"},
					"additionalProperties": false,
				},
				Execute: func(_ context.Context, _ struct{}, raw json.RawMessage) (any, error) {
					var args struct {
						RunID string `json:"run_id"`
					}
					if err := json.Unmarshal(raw, &args); err != nil || strings.TrimSpace(args.RunID) == "" {
						return nil, errors.New("run_id is required")
					}
					events, err := cb.RunEvents(args.RunID)
					if err != nil {
						return nil, err
					}
					return map[string]any{"run_id": args.RunID, "events": events}, nil
				},
			},
			webmcp.Tool[struct{}]{
				Name:        "get_schema",
				Description: "Read the core Eusocia dialect schema catalog (kinds, attribute types, and starter snippets).",
				Annotations: wire.Annotations{ReadOnlyHint: true, IdempotentHint: true},
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
				Execute: func(_ context.Context, _ struct{}, raw json.RawMessage) (any, error) {
					return cb.Schema(), nil
				},
			},
		)
	}
	return tools
}

// Listen serves a private loopback capability. The role is tied to the
// session. There is no global session cookie or cross-origin CORS access.
func Listen(ctx context.Context, b Backend, port int, out io.Writer) error {
	ln, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return err
	}
	defer ln.Close()
	host := ln.Addr().String()
	prefix := "/" + rand.Text() + "/"
	srv := &http.Server{Handler: handler(b, host, prefix), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 45 * time.Second}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer stop()
	if _, err = fmt.Fprintf(out, "Eusocia console (private)  http://%s%s\n", host, prefix); err != nil {
		return err
	}
	if err = srv.Serve(ln); errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func handler(b Backend, host, prefix string) http.Handler {
	return (Surface{}).Handler(b, host, prefix)
}

// Handler mounts one session at a private, slash-terminated capability path.
// The caller must bind the server to loopback, as Listen does.
func (s Surface) Handler(b Backend, host, prefix string) http.Handler {
	if host == "" || len(prefix) < 3 || !strings.HasPrefix(prefix, "/") || !strings.HasSuffix(prefix, "/") {
		return http.NotFoundHandler()
	}
	if s.Role == "" {
		s.Role = "operator"
	}
	customRender := s.Render != nil
	if s.Render == nil {
		s.Render = render
	}
	cb, isControl := b.(ControlBackend)
	agent := webmcp.NewServer(webmcp.Config[struct{}]{ServerName: "eusocia", ServerVersion: eusocia.Version, EndpointPath: prefix + "mcp", MaxBodyBytes: 16384, Tools: s.catalog(b)})
	assets := http.StripPrefix(strings.TrimSuffix(prefix, "/"), http.FileServerFS(files))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; form-action 'none'; base-uri 'none'; object-src 'none'")
		if r.Host != host || !strings.HasPrefix(r.URL.Path, prefix) {
			http.NotFound(w, r)
			return
		}
		path := strings.TrimPrefix(r.URL.Path, prefix)
		if strings.Contains(path, "..") {
			http.NotFound(w, r)
			return
		}
		if isControl && strings.HasPrefix(path, "api/") {
			serveControlAPI(w, r, host, path, s, cb)
			return
		}
		switch {
		case path == "mcp" && r.Method == "POST":
			agent.ServeRPC(w, r, struct{}{})
		case r.Method != "GET":
			http.Error(w, "Method not allowed", 405)
		case path == "webmcp.json":
			writeJSON(w, http.StatusOK, operationManifest(prefix+"mcp", s.Role, agent.ToolsFor(struct{}{})))
		case path == "surface.css" && s.CSS != "":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			io.WriteString(w, s.CSS)
		case strings.HasPrefix(path, "static/"):
			assets.ServeHTTP(w, r)
		case path == "" || path == "view":
			envs, err := b.Environments()
			if err != nil {
				http.Error(w, "Cannot read the run store.", 503)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			envParam := r.URL.Query().Get("env")
			runParam := r.URL.Query().Get("run")
			if isControl && !customRender {
				tab := r.URL.Query().Get("tab")
				io.WriteString(w, renderControl(cb, envs, tab, envParam, runParam, r.URL.Query().Get("workflow"), path == ""))
				return
			}
			io.WriteString(w, s.Render(envs, envParam, runParam, path == ""))
		default:
			http.NotFound(w, r)
		}
	})
}

func sameOrigin(r *http.Request, host string) bool {
	if r.Method != "GET" && r.Method != "HEAD" && r.Method != "OPTIONS" {
		if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
			return false
		}
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	return origin == "http://"+host || origin == "https://"+host
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func serveControlAPI(w http.ResponseWriter, r *http.Request, host, path string, s Surface, cb ControlBackend) {
	if !sameOrigin(r, host) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	switch {
	case path == "api/overview" && r.Method == "GET":
		ov, err := cb.Overview()
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, ov)
	case path == "api/workflows" && r.Method == "GET":
		wfs, err := cb.Workflows()
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"workflows": wfs})
	case path == "api/schema" && r.Method == "GET":
		writeJSON(w, http.StatusOK, cb.Schema())
	case path == "api/stream" && r.Method == "GET":
		serveStream(w, r, cb.EventsHub())
	case path == "api/events" && r.Method == "GET":
		events, err := cb.RunEvents(r.URL.Query().Get("run"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"events": events})
	case path == "api/rescan" && r.Method == "POST":
		if s.AllowAction != nil && !s.AllowAction("start") {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "action denied"})
			return
		}
		if err := cb.Rescan(); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		wfs, err := cb.Workflows()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"workflows": wfs})
	case (path == "api/check" || path == "api/dispatch") && r.Method == "POST":
		r.Body = http.MaxBytesReader(w, r.Body, 131072)
		var req DispatchRequest
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
			return
		}
		var extra any
		if err := dec.Decode(&extra); err != io.EOF {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
			return
		}
		if path == "api/check" {
			writeJSON(w, http.StatusOK, cb.CheckSource(req))
			return
		}
		if s.AllowAction != nil && !s.AllowAction("start") {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "dispatch denied for this surface"})
			return
		}
		if cb.LabelsHidden() && req.Mode == "source" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "inline source dispatch is disabled when labels are redacted"})
			return
		}
		res, err := cb.Launch(req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusAccepted, res)
	case strings.HasPrefix(path, "api/"):
		http.NotFound(w, r)
	}
}

func serveStream(w http.ResponseWriter, r *http.Request, hub *EventHub) {
	if hub == nil {
		http.Error(w, "stream unavailable", http.StatusServiceUnavailable)
		return
	}
	ch, seq, unsubscribe, err := hub.subscribe()
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	defer unsubscribe()

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	// Request a fresh view on every attachment, including a reconnect with
	// Last-Event-ID from a previous server process.
	if _, err := fmt.Fprintf(w, "id: %d\nevent: ready\ndata: {\"status\":\"ok\",\"seq\":%d}\n\n", seq, seq); err != nil || rc.Flush() != nil {
		return
	}

	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			raw, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "id: %d\nevent: update\ndata: %s\n\n", ev.Seq, raw); err != nil || rc.Flush() != nil {
				return
			}
		case <-keepalive.C:
			if _, err := io.WriteString(w, ": heartbeat\n\n"); err != nil || rc.Flush() != nil {
				return
			}
		}
	}
}
