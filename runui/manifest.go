package runui

import (
	"encoding/json"

	"m31labs.dev/gosx/webmcp/wire"
)

// Keep the pinned GoSX server responsible for scope, RPC and authorization.
// Its browser manifest predates the optional operation metadata. Enrich only
// the tools that the server already selected for this session.
type operation struct {
	wire.ManifestTool
	OutputSchema map[string]any   `json:"outputSchema,omitempty"`
	Examples     []map[string]any `json:"examples,omitempty"`
	Requirements []string         `json:"requirements,omitempty"`
}

func operationManifest(endpoint, role string, tools []wire.ManifestTool) any {
	ops := make([]operation, 0, len(tools))
	for _, t := range tools {
		op := operation{ManifestTool: t}
		var input struct {
			Required []string `json:"required"`
		}
		if json.Unmarshal(t.InputSchema, &input) == nil {
			args := make(map[string]string, len(input.Required))
			for _, name := range input.Required {
				args[name] = "<" + name + ">"
			}
			op.Examples = []map[string]any{{"arguments": args}}
		}
		var fields []string
		switch t.Name {
		case "list_environments":
			fields = []string{"environments"}
		case "inspect_workflow":
			fields = []string{"environment", "pipeline", "plan", "steps", "runs"}
		case "inspect_step":
			fields = []string{"node", "kind", "wave", "retry_limit"}
		case "get_run":
			fields = []string{"environment", "plan", "run", "actions", "steps", "labels_hidden"}
		case "get_overview":
			fields = []string{"workspace", "metrics", "workflow_count", "active_runs"}
		case "list_workflows":
			fields = []string{"workflows"}
		case "get_run_events":
			fields = []string{"run_id", "events"}
		case "get_schema":
			fields = []string{"dialect", "version", "kinds"}
		case "start", "enable", "drain":
			fields = []string{"environment", "accepted"}
			op.Requirements = []string{"Use the current plan from inspect_workflow."}
		case "approve", "reject", "resume", "signal", "cancel":
			fields = []string{"environment", "accepted"}
			op.Requirements = []string{"Use the current plan, revision and node from get_run. Check the run's allowed actions before calling."}
		}
		if len(fields) > 0 {
			op.OutputSchema = map[string]any{"type": "object", "required": fields}
		}
		ops = append(ops, op)
	}
	return struct {
		Protocol string      `json:"protocol"`
		Endpoint string      `json:"mcpEndpoint"`
		Role     string      `json:"role"`
		Tools    []operation `json:"tools"`
	}{"webmcp-v1", endpoint, role, ops}
}
