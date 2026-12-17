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
	if s.Render == nil {
		s.Render = render
	}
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
		switch {
		case path == "mcp" && r.Method == "POST":
			agent.ServeRPC(w, r, struct{}{})
		case r.Method != "GET":
			http.Error(w, "Method not allowed", 405)
		case path == "webmcp.json":
			agent.ServeManifest(w, r, struct{}{}, s.Role)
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
			io.WriteString(w, s.Render(envs, r.URL.Query().Get("env"), r.URL.Query().Get("run"), path == ""))
		default:
			http.NotFound(w, r)
		}
	})
}
