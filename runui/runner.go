package runui

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/internal/compiler"
	"github.com/odvcencio/eusocia/internal/explain"
	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/target/local"
)

// Runner binds one operator-selected workflow and work directory for the
// lifetime of the session. CLI and console share the same durable run store.
type Runner struct {
	mu        sync.Mutex
	ctx       context.Context
	base      Environment
	plan      eusocia.Plan
	opts      local.LocalOptions
	dir, file string
	store     *journal.Store
	active    string
	cancel    context.CancelFunc
	latest    eusocia.Receipt
	aliases   map[string]string
}

// Visibility controls the safe projection at the worker, before transport.
// SealedKind identifies a dedicated in-process handler, never an executable.
type Visibility struct {
	HideLabels bool
	SealedKind string
}

func NewRunner(ctx context.Context, name, dir, file string, ir *eusocia.IR, opts local.LocalOptions, visibility Visibility) (*Runner, error) {
	plan, ds := local.NewTarget().Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(ds) {
		return nil, fmt.Errorf("lower workflow: %v", ds)
	}
	report, err := explain.Explain(ir)
	if err != nil {
		return nil, err
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	file, err = filepath.Abs(file)
	if err != nil {
		return nil, err
	}
	if opts.RunsDir == "" {
		opts.RunsDir = filepath.Join(dir, ".eusocia", "runs")
	}
	db, err := journal.NewStore(opts.RunsDir)
	if err != nil {
		return nil, err
	}
	opts.SourcePath = file
	e, aliases := projectIR(name, ir, report, opts, visibility)
	return &Runner{ctx: ctx, base: e, opts: opts, dir: dir, file: file, store: db, plan: plan, aliases: aliases}, nil
}

func formatParamDefault(v *eusocia.Value) string {
	if v == nil {
		return ""
	}
	switch v.Kind {
	case eusocia.ValueBool:
		if v.Bool {
			return "true"
		}
		return "false"
	case eusocia.ValueInt:
		return fmt.Sprint(v.Int)
	case eusocia.ValueDecimal:
		return v.Decimal
	case eusocia.ValueString:
		return v.String
	case eusocia.ValueDuration:
		return v.Duration.String()
	case eusocia.ValuePath:
		return v.Path
	case eusocia.ValueBytes:
		return fmt.Sprint(v.Bytes)
	default:
		if raw, err := json.Marshal(v); err == nil {
			return string(raw)
		}
		return ""
	}
}

func projectIR(name string, ir *eusocia.IR, report explain.Report, opts local.LocalOptions, visibility Visibility) (Environment, map[string]string) {
	e := Environment{ID: name, Pipeline: report.Pipeline, Plan: report.SemanticHash, Source: ir.Metadata.SourceDigest, Online: true}
	var aliases map[string]string
	if visibility.HideLabels {
		aliases = map[string]string{}
		e.Pipeline = "Private workflow"
		e.LabelsHidden = true
	} else if len(ir.Inputs) > 0 {
		e.Params = make([]ParamSpec, 0, len(ir.Inputs))
		for _, in := range ir.Inputs {
			typ := string(in.Type.Kind)
			if typ == "" {
				typ = "string"
			}
			e.Params = append(e.Params, ParamSpec{
				Name:     in.Name,
				Type:     typ,
				Default:  formatParamDefault(in.Default),
				Required: in.Default == nil,
			})
		}
	}
	declared := map[string]Step{}
	rawDeps := map[string][]string{}
	var collect func(eusocia.Region)
	collect = func(region eusocia.Region) {
		for _, n := range region.Nodes {
			k := n.Kind.Name
			if n.Kind.Dialect != "" && n.Kind.Dialect != "core" {
				k = n.Kind.Dialect + "." + k
			}
			s := Step{ID: n.ID, Kind: k, Line: n.Origin.StartLine, Cacheable: n.Controls.Cache != nil}
			if n.Controls.Timeout != nil && *n.Controls.Timeout > 0 {
				s.TimeoutMS = n.Controls.Timeout.Milliseconds()
			}
			if compiler.NodeContainsSecret(&n) {
				s.Secret = "reference"
			}
			if k == visibility.SealedKind && opts.KindHandlers[k] != nil {
				s.Secret = "sealed"
			}
			for _, a := range n.Config {
				switch a.Name {
				case "env", "secrets":
					s.Environment = true
				case "argv", "run", "script", "command", "cmd":
					s.Command = true
				case "message", "signal":
					s.Message = true
				}
			}
			if n.Controls.Retry != nil {
				s.Retries = n.Controls.Retry.AdditionalAttempts
			}
			declared[n.ID] = s
		}
		for _, edge := range region.Edges {
			if edge.From.Node != "" && edge.To.Node != "" && edge.From.Node != edge.To.Node {
				rawDeps[edge.To.Node] = append(rawDeps[edge.To.Node], edge.From.Node)
			}
		}
		for _, r := range region.Children {
			collect(r)
		}
	}
	collect(ir.Root)
	rawOrder := make([]string, 0, len(declared))
	for _, wave := range report.Waves {
		for _, id := range wave.Nodes {
			s := declared[id]
			s.Wave = wave.Index + 1
			if aliases != nil {
				s.ID = fmt.Sprintf("step-%02d", len(e.Steps)+1)
				aliases[id] = s.ID
			}
			e.Steps = append(e.Steps, s)
			rawOrder = append(rawOrder, id)
		}
	}
	for i, id := range rawOrder {
		deps := rawDeps[id]
		if len(deps) == 0 {
			continue
		}
		seen := make(map[string]struct{}, len(deps))
		out := make([]string, 0, len(deps))
		for _, depID := range deps {
			if _, ok := declared[depID]; !ok {
				continue
			}
			pub := depID
			if aliases != nil {
				pub = aliases[depID]
				if pub == "" {
					pub = "dynamic-step"
				}
			}
			if _, dup := seen[pub]; dup {
				continue
			}
			seen[pub] = struct{}{}
			out = append(out, pub)
		}
		if len(out) > 0 {
			slices.Sort(out)
			e.Steps[i].Deps = out
		}
	}
	return e, aliases
}

func aliasOrPublic(id string, aliases map[string]string) string {
	if id == "" || aliases == nil {
		return id
	}
	if name := aliases[id]; name != "" {
		return name
	}
	return "dynamic-step"
}

func (w *Runner) publicNode(id string) string {
	return aliasOrPublic(id, w.aliases)
}

func (w *Runner) Environments() ([]Environment, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	e, err := w.snapshot()
	return []Environment{e}, err
}

// Read only atomic snapshots. Replaying or repairing the write-ahead log
// while another process is appending events can corrupt an active run.
func (w *Runner) snapshot() (Environment, error) {
	e := w.base
	e.Busy = w.active != ""
	entries, err := os.ReadDir(w.store.Root())
	if err != nil && !os.IsNotExist(err) {
		return e, errors.New("cannot read journal directory")
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "run-") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(w.store.Root(), entry.Name(), "state.json"))
		var st journal.RunState
		if err != nil || json.Unmarshal(raw, &st) != nil || st.RunID != entry.Name() || st.SemanticPlanHash != e.Plan {
			continue
		}
		path := st.SourcePath
		if !filepath.IsAbs(path) {
			path = filepath.Join(w.dir, path)
		}
		if filepath.Clean(path) != w.file {
			continue
		}
		r := runFromState(st, st.RunID == w.active, w.latest, w.aliases, time.Now().UTC())
		e.Runs = append(e.Runs, r)
	}
	slices.SortFunc(e.Runs, func(a, b Run) int { return strings.Compare(b.Started, a.Started) })
	if len(e.Runs) > 40 {
		e.Runs = e.Runs[:40]
	}
	return e, nil
}

func runFromState(st journal.RunState, isActive bool, latest eusocia.Receipt, aliases map[string]string, now time.Time) Run {
	r := Run{ID: st.RunID, Status: st.Status, Started: st.StartedAt, Finished: st.FinishedAt, Revision: st.UpdatedAt, Resumes: st.ResumeCount, Wait: st.WaitKind, WaitUntil: st.WaitUntil, Node: st.WaitingNodeID, Cost: st.TotalCostMicros, Steps: map[string]Result{}}
	if st.WaitSignal != "" {
		r.Wait = "signal"
		if _, ok := st.Signals[st.WaitSignal]; ok {
			r.Decision = "signaled"
		}
	}
	if d, ok := st.Approvals[r.Node]; ok {
		r.Decision = "rejected"
		if d.Approved {
			r.Decision = "approved"
		}
	}
	if st.Status == journal.StatusDomainFailed {
		for _, d := range st.Approvals {
			if !d.Approved {
				r.Decision = "rejected"
			}
		}
	}
	if !st.CancelRequested {
		switch st.Status {
		case journal.StatusRunning:
			if st.ActivePID > 0 && !isActive && !journal.ProcessAlive(st.ActivePID) {
				r.Recoverable = string(journal.ReasonCrashedPID)
			}
		case journal.StatusWaiting:
			if !st.PauseRequested && st.WaitKind != "manual_pause" {
				if st.WaitUntil != "" {
					if wakeAt, perr := time.Parse(time.RFC3339Nano, st.WaitUntil); perr == nil && !wakeAt.After(now) {
						r.Recoverable = string(journal.ReasonTimerDue)
					}
				}
				if r.Recoverable == "" && st.WaitKind == "approve" && r.Decision != "" {
					r.Recoverable = string(journal.ReasonApprovalDecide)
				}
				if r.Recoverable == "" && st.WaitSignal != "" && r.Decision == "signaled" {
					r.Recoverable = string(journal.ReasonSignalReceived)
				}
			}
		}
	}
	for id, node := range st.Completed {
		r.Steps[aliasOrPublic(id, aliases)] = result(node.Step, node.Status)
	}
	if latest.RunID == r.ID && latest.Status == r.Status && latest.Diagnostic != nil {
		for _, s := range latest.Diagnostic.Steps {
			id := aliasOrPublic(s.NodeID, aliases)
			if _, ok := r.Steps[id]; !ok {
				r.Steps[id] = result(s, s.Status)
			}
		}
	}
	r.Node = aliasOrPublic(r.Node, aliases)
	return r
}

func result(s eusocia.StepDiagnostic, status string) Result {
	return Result{Status: status, Duration: s.DurationMS, Cached: s.CacheHit, Started: s.StartedAt, Finished: s.FinishedAt, Attempt: s.Attempt, Queue: s.QueueMS, Cost: s.CostMicrosUSD}
}

func (w *Runner) Dispatch(c Command) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	e, err := w.snapshot()
	if err != nil {
		return err
	}
	if err = e.Validate(c); err != nil {
		return err
	}
	switch c.Action {
	case "drain", "enable":
		w.base.Drained = c.Action == "drain"
		return nil
	case "cancel":
		if w.active != c.RunID || w.cancel == nil {
			return errors.New("run not owned by this session")
		}
		w.cancel()
		return nil
	}
	data, err := os.ReadFile(w.file)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != e.Source {
		return errors.New("workflow changed on disk, reopen it")
	}
	switch c.Action {
	case "approve", "reject", "signal":
		// Never take an approval target or signal name from a model prompt.
		_, state, err := w.store.OpenRun(c.RunID)
		if err != nil || state.ActivePID != 0 || state.Status != journal.StatusWaiting || state.UpdatedAt != c.Revision || w.publicNode(state.WaitingNodeID) != c.Node {
			return errors.New("waiting node changed")
		}
		if c.Action == "signal" {
			_, err = w.store.RecordSignal(c.RunID, state.WaitSignal, "")
		} else {
			_, err = w.store.RecordApproval(c.RunID, "", c.Action == "approve", "", "console")
		}
		if err != nil {
			return errors.New("could not record decision")
		}
		return nil
	case "start", "resume":
		id := c.RunID
		if id == "" {
			id = "run-" + time.Now().UTC().Format("20060102T150405Z") + "-" + rand.Text()[:10]
		}
		ctx, cancel := context.WithCancel(w.ctx)
		w.active, w.cancel, w.base.Notice = id, cancel, ""
		go w.execute(ctx, id, c.Action == "resume")
		return nil
	}
	return errors.New("unknown action")
}

func (w *Runner) execute(ctx context.Context, id string, resume bool) {
	opts := w.opts
	opts.RunID = id
	ex := local.NewExecutor(opts)
	runtime := eusocia.Runtime{WorkDir: w.dir, Env: os.Getenv}
	var rec eusocia.Receipt
	var err error
	if resume {
		rec, err = ex.Resume(ctx, id, w.plan, runtime)
	} else {
		rec, err = ex.Execute(ctx, w.plan, runtime)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.cancel()
	w.active, w.cancel = "", nil
	// Keep diagnostics for blocked nodes. They are intentionally not persisted
	// as completed steps. Don't retain the receipt's workflow outputs.
	rec.Outputs = nil
	w.latest = rec
	if err != nil && !errors.Is(err, context.Canceled) {
		w.base.Notice = "Execution stopped. Check the runner locally."
	}
}
