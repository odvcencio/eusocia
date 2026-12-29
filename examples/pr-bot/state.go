package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// Severity orders findings. Only what ranks above converge.stop_at has to be
// fixed or declined before a change counts as clean.
type Severity string

var severityRank = map[Severity]int{"nit": 0, "P2": 1, "P1": 2, "P0": 3}

func (s Severity) rank() int { return severityRank[s] }

func (s *Severity) UnmarshalText(b []byte) error {
	if _, ok := severityRank[Severity(b)]; !ok {
		return fmt.Errorf("unknown severity %q (want nit, P2, P1 or P0)", b)
	}
	*s = Severity(b)
	return nil
}

// Event is a trigger from any door, reduced to what the routes need.
type Event struct {
	Source  string `json:"source"`
	Route   string `json:"route"` // build, review, fix or ignore
	Reason  string `json:"reason"`
	Actor   string `json:"actor,omitempty"`
	Repo    string `json:"repo,omitempty"`
	PR      int    `json:"pr,omitempty"`
	Ticket  Ticket `json:"ticket,omitzero"`
	Request string `json:"request,omitempty"`
	Channel string `json:"channel,omitempty"`
	Thread  string `json:"thread,omitempty"`

	// What a person decided about the bot's findings.
	Fix     []string          `json:"fix,omitempty"`     // finding IDs or severities to fix
	FixAll  bool              `json:"fix_all,omitempty"` // every open finding and review thread
	Threads bool              `json:"threads,omitempty"` // only the review threads
	Notes   map[string]string `json:"notes,omitempty"`   // finding ID or severity to how to fix it
	Decline map[string]string `json:"decline,omitempty"` // finding ID to reason
}

type Ticket struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	Body  string `json:"body"`
}

// PullRequest is the part of a PR the bot reads.
type PullRequest struct {
	Number    int      `json:"number"`
	Title     string   `json:"title"`
	Body      string   `json:"body"`
	Author    string   `json:"author"`
	Base      string   `json:"base"`
	Head      string   `json:"head"`
	Fork      bool     `json:"fork"`
	Threads   []Thread `json:"threads"`
	StickyID  int64    `json:"sticky_id,omitempty"`
	StickyRaw string   `json:"sticky_raw,omitempty"`
}

// Thread is one unresolved review conversation.
type Thread struct {
	ID       int64    `json:"id"` // the comment a reply attaches to
	Path     string   `json:"path"`
	Line     int      `json:"line"`
	Comments []string `json:"comments"`
}

// Plan is what implement works from, whether a ticket or review threads
// produced it.
type Plan struct {
	Summary   string     `json:"summary"`
	Ready     bool       `json:"ready"`
	Steps     []PlanStep `json:"steps"`
	Questions []string   `json:"questions"`
	Risks     []string   `json:"risks"`
}

type PlanStep struct {
	ID    string   `json:"id"`
	What  string   `json:"what"`
	Files []string `json:"files"`
}

// Triage decides what each review thread needs.
type Triage struct {
	Threads []Verdict `json:"threads"`
}

type Verdict struct {
	ID     int64  `json:"id"`
	Action string `json:"action"` // fix, answer or decline
	Change string `json:"change"`
	Reply  string `json:"reply"`
}

type WorkReport struct {
	Summary string     `json:"summary"`
	Items   []WorkItem `json:"items"`
}

type WorkItem struct {
	ID   string `json:"id"`
	Done bool   `json:"done"`
	Note string `json:"note"`
}

type VerifyResult struct {
	Ran    bool   `json:"ran"`
	OK     bool   `json:"ok"`
	Output string `json:"output,omitempty"`
}

// ReviewReport is what the models claim. Judge decides what survives.
type ReviewReport struct {
	Findings []Finding `json:"findings"` // from every review pass
	Checked  []string  `json:"checked"`
	Passes   int       `json:"passes"`
	Rulings  []Ruling  `json:"rulings"` // from confirm
	Prior    []Prior   `json:"prior"`
}

// Ruling is a second reader's verdict on one claim.
type Ruling struct {
	ID       string   `json:"id"`
	Verdict  string   `json:"verdict"` // real, remote, duplicate or wrong
	Of       string   `json:"of"`      // what a duplicate repeats
	Severity Severity `json:"severity"`
	Reason   string   `json:"reason"`
}

type Prior struct {
	ID     string `json:"id"`
	Reason string `json:"reason"` // the line that settles it
	Status string `json:"status"` // resolved or open
}

type Finding struct {
	ID         string   `json:"id,omitempty"`
	Severity   Severity `json:"severity"`
	File       string   `json:"file"`
	Line       int      `json:"line"`
	Quote      string   `json:"quote,omitempty"`
	Title      string   `json:"title"`
	Detail     string   `json:"detail,omitempty"`
	Suggestion string   `json:"suggestion,omitempty"`
	RuleFile   string   `json:"rule_file,omitempty"` // the guidance a nit rests on
	Rule       string   `json:"rule,omitempty"`
	Status     string   `json:"status,omitempty"` // open, resolved, declined, noted or dropped
	Accepted   bool     `json:"accepted,omitempty"`
	Late       bool     `json:"late,omitempty"`   // in code that an earlier review had covered
	Own        bool     `json:"own,omitempty"`    // in code this run wrote
	Remote     bool     `json:"remote,omitempty"` // true, but nothing in the code gets there today
	Why        string   `json:"why,omitempty"`
	Still      string   `json:"still,omitempty"` // how it still goes wrong, as confirm last saw it
	Round      int      `json:"round,omitempty"`
	Attempts   int      `json:"attempts,omitempty"`
}

// Ledger is the memory of a review. It lives in the run while the bot owns
// the change, and in a hidden marker on the PR between runs.
type Ledger struct {
	Round    int       `json:"round"`
	NextID   int       `json:"next_id"`
	SHA      string    `json:"sha"` // the last commit reviewed
	Findings []Finding `json:"findings"`
	Checked  []string  `json:"checked,omitempty"`
	Dropped  []Finding `json:"-"`
}

type Usage struct {
	Step    string  `json:"step"`
	Engine  string  `json:"engine"`
	Model   string  `json:"model"`
	CostUSD float64 `json:"cost_usd"`
	Millis  int64   `json:"ms"`
	Turns   int     `json:"turns,omitempty"`
}

// Run is everything a step needs, kept as readable JSON in the work directory.
type Run struct {
	TeamDir  string            `json:"team_dir"`
	RepoDir  string            `json:"repo_dir"`
	Fixtures string            `json:"fixtures,omitempty"`
	Live     bool              `json:"live"`
	Event    Event             `json:"event"`
	PR       *PullRequest      `json:"pr,omitempty"`
	BaseSHA  string            `json:"base_sha,omitempty"`
	StartSHA string            `json:"start_sha,omitempty"`
	Branch   string            `json:"branch,omitempty"`
	Guidance map[string]string `json:"guidance,omitempty"`
	Plan     *Plan             `json:"plan,omitempty"`
	Triage   *Triage           `json:"triage,omitempty"`
	Work     []WorkReport      `json:"work,omitempty"`
	Verify   VerifyResult      `json:"verify"`
	Review   *ReviewReport     `json:"review,omitempty"`
	Ledger   Ledger            `json:"ledger"`
	Reviewed string            `json:"reviewed,omitempty"` // the last commit reviewed before this run
	Held     string            `json:"held,omitempty"`     // why the fix was not pushed
	Settled  []string          `json:"settled,omitempty"`  // findings that were fixed before this run
	Outcome  string            `json:"outcome,omitempty"`  // converged, escalate or reported
	Failure  string            `json:"failure,omitempty"`
	Usage    []Usage           `json:"usage"`

	dir      string
	team     *Team
	mu       sync.Mutex // guards Usage and reserved, since review passes run side by side
	reserved float64
}

func openRun(dir string) (*Run, error) {
	r := &Run{}
	if err := readJSON(filepath.Join(dir, "run.json"), r); err != nil {
		return nil, fmt.Errorf("open run: %w", err)
	}
	team, err := LoadTeam(r.TeamDir)
	r.dir, r.team = dir, team
	return r, err
}

func (r *Run) save() error { return writeJSON(filepath.Join(r.dir, "run.json"), r) }

func (r *Run) spent() (total float64) {
	for _, u := range r.Usage {
		total += u.CostUSD
	}
	return total
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}
