// Package runui serves the single-operator Eusocia console. The browser and
// MCP clients use the same commands. No command accepts source, argv or paths.
package runui

import (
	"errors"
	"slices"
)

// Environment contains the allowlisted fields that may leave a worker.
// In particular this is not a serialised IR, receipt, or journal.
type Environment struct {
	ID           string `json:"environment"`
	Pipeline     string `json:"pipeline"`
	Plan         string `json:"plan"`
	Source       string `json:"source_sha256"`
	Online       bool   `json:"online"`
	Drained      bool   `json:"drained"`
	Busy         bool   `json:"busy"`
	Pending      string `json:"pending,omitempty"`
	Notice       string `json:"notice,omitempty"`
	Remote       bool   `json:"remote"`
	CPUs         int    `json:"vcpus,omitempty"`
	LabelsHidden bool   `json:"labels_hidden"`
	Steps        []Step `json:"steps"`
	Runs         []Run  `json:"runs"`
}

type Step struct {
	ID          string   `json:"node"`
	Kind        string   `json:"kind"`
	Wave        int      `json:"wave"`
	Line        uint32   `json:"line,omitempty"`
	Deps        []string `json:"deps,omitempty"`
	TimeoutMS   int64    `json:"timeout_ms,omitempty"`
	Cacheable   bool     `json:"cacheable,omitempty"`
	Secret      string   `json:"secret_handling,omitempty"`
	Command     bool     `json:"command_redacted,omitempty"`
	Environment bool     `json:"environment_redacted,omitempty"`
	Message     bool     `json:"message_redacted,omitempty"`
	Retries     uint32   `json:"retry_limit"`
}

type Run struct {
	ID          string            `json:"run_id"`
	Status      string            `json:"status"`
	Started     string            `json:"started"`
	Finished    string            `json:"finished,omitempty"`
	Revision    string            `json:"revision"`
	Resumes     int               `json:"resumes"`
	Node        string            `json:"node"`
	Wait        string            `json:"wait,omitempty"`
	WaitUntil   string            `json:"wait_until,omitempty"`
	Decision    string            `json:"decision,omitempty"`
	Recoverable string            `json:"recoverable,omitempty"`
	Cost        int64             `json:"cost_micros_usd"`
	Estimate    *int64            `json:"estimate_micros_usd,omitempty"`
	Steps       map[string]Result `json:"steps"`
}

type Result struct {
	Status   string `json:"status"`
	Duration int64  `json:"duration_ms"`
	Cached   bool   `json:"cache_hit"`
	Started  string `json:"started_at,omitempty"`
	Finished string `json:"finished_at,omitempty"`
	Attempt  int    `json:"attempt"`
	Queue    int64  `json:"queue_ms"`
	Cost     int64  `json:"cost_micros_usd"`
}

type Command struct {
	Action      string `json:"action"`
	Environment string `json:"environment"`
	Plan        string `json:"plan"`
	RunID       string `json:"run_id,omitempty"`
	Revision    string `json:"revision,omitempty"`
	Node        string `json:"node,omitempty"`
}

type Backend interface {
	Environments() ([]Environment, error)
	Dispatch(Command) error
}

func (e Environment) Find(id string) (Run, bool) {
	for _, r := range e.Runs {
		if id == r.ID {
			return r, true
		}
	}
	return Run{}, false
}

func (e Environment) CanStart() bool {
	return e.Online && !e.Busy && !e.Drained && e.Pending == "" && e.Plan != ""
}

func (e Environment) Actions(r Run) []string {
	if !e.Online || e.Pending != "" {
		return nil
	}
	if r.Status == "running" && e.Busy {
		return []string{"cancel"}
	}
	if e.Busy {
		return nil
	}
	switch r.Status {
	case "running":
		if r.Recoverable == "crashed_pid" {
			return []string{"resume"}
		}
		return nil
	case "waiting":
		if r.Wait == "approve" && r.Decision == "" {
			return []string{"approve", "reject"}
		}
		if r.Wait == "signal" && r.Decision == "" {
			return []string{"signal"}
		}
	case "domain_failed", "infra_error":
		if r.Decision == "rejected" {
			return nil
		}
	default:
		return nil
	}
	return []string{"resume"}
}

// Validate checks the exact plan and journal revision the caller saw. A
// delayed decision must never apply to the next approval in the same run.
func (e Environment) Validate(c Command) error {
	if c.Environment != e.ID || e.Plan == "" || c.Plan != e.Plan || e.Pending != "" {
		return errors.New("environment or plan changed")
	}
	if c.RunID == "" && c.Revision == "" && c.Node == "" {
		if c.Action == "start" && e.CanStart() {
			return nil
		}
		if c.Action == "drain" && !e.Drained || c.Action == "enable" && e.Drained {
			return nil
		}
	} else if r, ok := e.Find(c.RunID); ok && c.Revision == r.Revision && c.Node == r.Node && slices.Contains(e.Actions(r), c.Action) {
		return nil
	}
	return errors.New("action unavailable for this revision")
}
