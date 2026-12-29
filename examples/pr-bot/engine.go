package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// job is one model call. The user text goes in on stdin, because it holds
// diffs and tickets that are too long for an argument.
type job struct {
	step   string
	agent  Agent
	user   string
	schema string
	write  bool // may edit files and run agent.Bash commands
	out    any
}

// ask runs a job on the configured engine and decodes its JSON answer.
func (r *Run) ask(ctx context.Context, j job) error {
	engine, model, err := r.team.model(j.agent)
	if err != nil {
		return err
	}
	system, err := r.team.prompt(j.agent)
	if err != nil {
		return err
	}
	// Reserve the allowance before the call, so passes that run side by side
	// cannot overspend together.
	r.mu.Lock()
	budget := math.Min(j.agent.BudgetUSD, r.team.Engine.RunBudgetUSD-r.spent()-r.reserved)
	r.reserved += max(budget, 0)
	r.mu.Unlock()
	if budget <= 0 {
		return fmt.Errorf("run budget of $%.2f is spent", r.team.Engine.RunBudgetUSD)
	}
	start := time.Now()
	call := map[string]func(context.Context, job, string, string, float64) (Usage, error){
		"claude": r.claude, "buckley": r.buckley,
	}[engine]
	attempt := func() (Usage, bool, error) {
		ctx, cancel := context.WithTimeout(ctx, time.Duration(j.agent.Timeout))
		defer cancel()
		use, err := call(ctx, j, model, system, budget)
		return use, err != nil && ctx.Err() == context.DeadlineExceeded, err
	}
	use, late, err := attempt()
	// One stuck process should not cost the whole run. A step that writes is
	// not repeated, because it may have left half an edit behind.
	if late && !j.write && ctx.Err() == nil {
		use, late, err = attempt()
	}
	use.Step, use.Engine, use.Model, use.Millis = j.step, engine, model, time.Since(start).Milliseconds()
	r.mu.Lock()
	r.reserved -= budget
	r.Usage = append(r.Usage, use)
	r.mu.Unlock()
	if late {
		return fmt.Errorf("%s took longer than %s", j.step, time.Duration(j.agent.Timeout))
	}
	if err != nil {
		return fmt.Errorf("%s on %s: %w", j.step, engine, err)
	}
	return nil
}

// decode reads an answer into j.out. A missing field is an error, because an
// empty review would otherwise pass for a clean one.
func (j job) decode(raw []byte) error {
	var want struct {
		Required []string `json:"required"`
	}
	var got map[string]json.RawMessage
	if err := errors.Join(json.Unmarshal([]byte(j.schema), &want), json.Unmarshal(raw, &got)); err != nil {
		return err
	}
	for _, k := range want.Required {
		if _, ok := got[k]; !ok {
			return fmt.Errorf("the answer has no %q field", k)
		}
	}
	return json.Unmarshal(raw, j.out)
}

// claude runs `claude -p`. Every flag narrows what the model can do:
//
//	--restricted        file tools stay inside the checkout, settings files are ignored
//	--tools             the only built-in tools that exist for this step
//	--allowedTools      the only shell commands that run
//	--permission-prompts none   anything else is denied, not asked about
//	--strict-mcp-config         no MCP servers
//	--safe-mode         CLAUDE.md from the branch is ignored, so a PR cannot
//	                    instruct its own reviewer
func (r *Run) claude(ctx context.Context, j job, model, system string, budget float64) (Usage, error) {
	// Without the attribution setting, a summary can end in a "Generated with" line,
	// which then lands in commits and pull requests.
	args := []string{"-p", "--output-format", "json", "--json-schema", j.schema,
		"--settings", `{"attribution":{"commit":"","pr":""}}`,
		"--model", model, "--effort", j.agent.Effort,
		"--max-budget-usd", strconv.FormatFloat(budget, 'f', 2, 64),
		"--append-system-prompt", system,
		"--restricted", "--strict-mcp-config", "--permission-prompts", "none", "--no-session-persistence"}
	if j.write {
		args = append(args, "--permission-mode", "acceptEdits", "--tools", "Read,Grep,Glob,Edit,Write,Bash")
		for _, c := range j.agent.Bash {
			args = append(args, "--allowedTools", "Bash("+c+")")
		}
	} else {
		args = append(args, "--permission-mode", "dontAsk", "--tools", "Read,Grep,Glob")
	}
	if !j.agent.RepoInstructions {
		args = append(args, "--safe-mode")
	}
	stdout, runErr := r.exec(ctx, j.user, "claude", args...)
	var res struct {
		IsError bool            `json:"is_error"`
		Subtype string          `json:"subtype"`
		Result  string          `json:"result"`
		Output  json.RawMessage `json:"structured_output"`
		Cost    float64         `json:"total_cost_usd"`
		Turns   int             `json:"num_turns"`
	}
	if err := json.Unmarshal(stdout, &res); err != nil {
		return Usage{}, errors.Join(runErr, fmt.Errorf("unreadable result: %w", err))
	}
	use := Usage{CostUSD: res.Cost, Turns: res.Turns}
	if res.IsError || len(res.Output) == 0 {
		return use, fmt.Errorf("%s: %s", res.Subtype, clip(res.Result, 400))
	}
	return use, j.decode(res.Output)
}

// buckley runs `buckley -p` with the same contract. It has no schema flag, so
// the schema goes in the prompt and a bad answer gets two more tries.
func (r *Run) buckley(ctx context.Context, j job, model, system string, budget float64) (Usage, error) {
	tools, intent := "read_file,search_text,find_files", "read_only"
	if j.write {
		tools, intent = tools+",edit_file,write_file,run_tests", "mutation"
	}
	// Without this, Buckley also reads the operator's config and the one in the
	// pull request, and either can open folders outside the checkout.
	config, err := r.team.file("buckley.yaml")
	if err != nil {
		return Usage{}, fmt.Errorf("buckley.yaml: %w", err)
	}
	shape, err := example([]byte(j.schema))
	if err != nil {
		return Usage{}, err
	}
	prompt := system + "\n\n" + j.user + "\n\nFinish with one JSON object of this shape, and nothing after it. " +
		"Include every field, and use [] for a list with nothing in it. Where the shape says a|b, answer with one of them.\n" + shape
	use := Usage{}
	for try := 0; ; try++ {
		left := budget - use.CostUSD
		args := []string{"--config", config, "--plain", "--no-color", "--model", model, "--effort", j.agent.Effort,
			"--task-intent", intent, "--tools", tools, "--budget", strconv.FormatFloat(left, 'f', 2, 64)}
		var stderr bytes.Buffer
		stdout, err := r.execTo(ctx, &stderr, prompt, "buckley", args...)
		use.CostUSD += buckleyCost(stderr.String(), left)
		if err != nil {
			return use, err
		}
		if err = j.pick(string(stdout)); err == nil {
			return use, nil
		}
		if r.dir != "" { // the only trace of what the model really said
			name := fmt.Sprintf("rejected-%s-%d.txt", strings.ReplaceAll(j.step, ":", "-"), time.Now().UnixMilli())
			if err := os.WriteFile(filepath.Join(r.dir, name), stdout, 0o600); err != nil {
				return use, err
			}
		}
		if try == 2 {
			return use, fmt.Errorf("the answer could not be used: %w", err)
		}
		prompt += "\n\nYour last answer could not be used: " + err.Error() + ". Answer again."
	}
}

// buckleyCost reads the cost from the "Usage detail:" line on stderr. When
// Buckley cannot tell, the whole allowance counts as spent, so the run budget
// stays a real limit.
func buckleyCost(stderr string, allowance float64) float64 {
	tokens, cost, known := false, 0.0, false
	for f := range strings.FieldsSeq(stderr) {
		k, v, _ := strings.Cut(f, "=")
		n, err := strconv.ParseFloat(v, 64)
		if err != nil {
			continue
		}
		switch k {
		case "output_tokens":
			tokens = n > 0
		case "estimated_cost_usd", "provider_cost_usd":
			cost, known = max(cost, n), true
		}
	}
	if !known || !tokens {
		return allowance
	}
	return cost
}

// example turns a JSON schema into a sample answer. Models that are shown the
// schema itself tend to copy parts of it into what they return.
func example(schema []byte) (string, error) {
	var s struct {
		Type       string                     `json:"type"`
		Enum       []string                   `json:"enum"`
		Items      json.RawMessage            `json:"items"`
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if err := json.Unmarshal(schema, &s); err != nil {
		return "", fmt.Errorf("schema: %w", err)
	}
	switch {
	case len(s.Enum) > 0:
		return strconv.Quote(strings.Join(s.Enum, "|")), nil
	case s.Type == "array":
		item, err := example(s.Items)
		return "[" + item + "]", err
	case s.Type == "object":
		var fields []string
		for _, name := range s.Required {
			v, err := example(s.Properties[name])
			if err != nil {
				return "", fmt.Errorf("%s: %w", name, err)
			}
			fields = append(fields, strconv.Quote(name)+": "+v)
		}
		return "{" + strings.Join(fields, ", ") + "}", nil
	case s.Type == "integer":
		return "0", nil
	case s.Type == "boolean":
		return "true", nil
	}
	return `"text"`, nil
}

// pick finds the answer in a reply that may hold prose around it: the last
// object that has every field the schema asks for.
func (j job) pick(reply string) error {
	err := errors.New("it has no JSON object")
	for i := len(reply); ; {
		if i = strings.LastIndexByte(reply[:i], '{'); i < 0 {
			return err
		}
		var obj json.RawMessage
		bad := json.NewDecoder(strings.NewReader(reply[i:])).Decode(&obj)
		if bad == nil {
			if bad = j.decode(obj); bad == nil {
				return nil
			}
		}
		err = bad // the one furthest out says best what is wrong
	}
}

func (r *Run) exec(ctx context.Context, stdin, name string, args ...string) ([]byte, error) {
	return r.execTo(ctx, &bytes.Buffer{}, stdin, name, args...)
}

func (r *Run) execTo(ctx context.Context, stderr *bytes.Buffer, stdin, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env, cmd.Stdin, cmd.Stderr = r.RepoDir, r.scrubbedEnv(), strings.NewReader(stdin), stderr
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.Output()
	if err != nil {
		err = fmt.Errorf("%s: %w: %s", name, err, clip(strings.TrimSpace(stderr.String()), 600))
	}
	return out, err
}

// scrubbedEnv drops everything that looks like a credential, except the keys
// the engine itself needs. Only publish sees the GitHub, Jira and Slack tokens.
func (r *Run) scrubbedEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		up := strings.ToUpper(k)
		return !slices.Contains(r.team.Engine.KeepEnv, k) && slices.ContainsFunc(
			[]string{"TOKEN", "SECRET", "PASSWORD", "API_KEY", "CREDENTIAL", "SSH_AUTH_SOCK"},
			func(s string) bool { return strings.Contains(up, s) })
	})
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}
