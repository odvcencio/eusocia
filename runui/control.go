package runui

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/history"
	"github.com/odvcencio/eusocia/internal/explain"
	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/target/local"
)

// ControlOptions configures a multi-workflow ControlCenter bound to a workspace.
type ControlOptions struct {
	Dir             string
	Files           []string
	RunsDir         string
	HistoryDir      string
	HistoryBackend  string
	AdapterSchemas  []string
	LocalOpts       local.LocalOptions
	Visibility      Visibility
	DefaultWorkflow string
}

type managedWorkflow struct {
	id         string
	file       string
	base       Environment
	plan       eusocia.Plan
	report     explain.Report
	aliases    map[string]string
	compileErr string
	adHoc      bool
}

// ControlCenter manages workspace workflow discovery, pure check/explain,
// dispatch, fleet telemetry rollups, and durable run execution.
type ControlCenter struct {
	mu             sync.Mutex
	ctx            context.Context
	dir            string
	explicitFiles  []string
	defaultTab     string
	historyDir     string
	historyBackend string
	adapterSchemas []string
	opts           local.LocalOptions
	visibility     Visibility
	store          *journal.Store

	workflows []*managedWorkflow
	byID      map[string]*managedWorkflow
	drained   map[string]bool
	notices   map[string]string

	active    map[string]context.CancelFunc
	activeEnv map[string]string
	latest    map[string]eusocia.Receipt

	histMu     sync.Mutex
	histCached time.Time
	histResult *history.QueryResult
	hub        *EventHub

	stateCacheMu sync.Mutex
	stateCache   map[string]cachedRunState
}

type cachedRunState struct {
	modTime int64
	size    int64
	state   journal.RunState
}

var _ ControlBackend = (*ControlCenter)(nil)

// NewControlCenter builds a ControlCenter over opts.Dir and compiles any
// discovered or explicitly supplied `.eus` files without executing user code.
func NewControlCenter(ctx context.Context, opts ControlOptions) (*ControlCenter, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	dir := opts.Dir
	if strings.TrimSpace(dir) == "" {
		dir = "."
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("control: resolve dir: %w", err)
	}
	runsDir := opts.RunsDir
	if runsDir == "" {
		runsDir = opts.LocalOpts.RunsDir
	}
	if runsDir == "" {
		runsDir = filepath.Join(absDir, ".eusocia", "runs")
	} else if !filepath.IsAbs(runsDir) {
		runsDir, err = filepath.Abs(runsDir)
		if err != nil {
			return nil, fmt.Errorf("control: resolve runs dir: %w", err)
		}
	}
	db, err := journal.NewStore(runsDir)
	if err != nil {
		return nil, err
	}
	historyDir := opts.HistoryDir
	if historyDir == "" {
		historyDir = filepath.Join(absDir, ".eusocia", "history")
	} else if !filepath.IsAbs(historyDir) {
		historyDir, err = filepath.Abs(historyDir)
		if err != nil {
			return nil, fmt.Errorf("control: resolve history dir: %w", err)
		}
	}
	backend := opts.HistoryBackend
	if backend == "" {
		backend = opts.LocalOpts.HistoryBackend
	}
	explicit := make([]string, 0, len(opts.Files))
	for _, f := range opts.Files {
		if strings.TrimSpace(f) == "" {
			continue
		}
		absFile, ferr := filepath.Abs(f)
		if ferr != nil {
			return nil, fmt.Errorf("control: resolve workflow %q: %w", f, ferr)
		}
		explicit = append(explicit, absFile)
	}
	defaultTab := "overview"
	if len(explicit) == 1 {
		defaultTab = "workflows"
	}
	c := &ControlCenter{
		ctx:            ctx,
		dir:            absDir,
		explicitFiles:  explicit,
		defaultTab:     defaultTab,
		historyDir:     historyDir,
		historyBackend: backend,
		adapterSchemas: append([]string(nil), opts.AdapterSchemas...),
		opts:           opts.LocalOpts,
		visibility:     opts.Visibility,
		store:          db,
		byID:           map[string]*managedWorkflow{},
		drained:        map[string]bool{},
		notices:        map[string]string{},
		active:         map[string]context.CancelFunc{},
		activeEnv:      map[string]string{},
		latest:         map[string]eusocia.Receipt{},
		hub:            NewEventHub(32),
	}
	if err := c.Rescan(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *ControlCenter) DefaultTab() string    { return c.defaultTab }
func (c *ControlCenter) LabelsHidden() bool    { return c.visibility.HideLabels }
func (c *ControlCenter) RunsDir() string       { return c.store.Root() }
func (c *ControlCenter) EventsHub() *EventHub  { return c.hub }
func (c *ControlCenter) Schema() SchemaCatalog { return CoreSchemaCatalog() }

// RecordSignal delivers a named signal to an existing journal run.
func (c *ControlCenter) RecordSignal(runID, signalName, payload string) error {
	if _, err := c.store.RecordSignal(runID, signalName, payload); err != nil {
		return err
	}
	c.invalidateHistoryCache()
	c.hub.Publish("run.signal", "", runID, signalName)
	return nil
}

// RecoverRun brings back a run that journal.ScanRecoverable reported. Nobody
// asked for it, so plain pauses in the run keep waiting for a person.
func (c *ControlCenter) RecoverRun(runID string) error {
	envs, err := c.Environments()
	if err != nil {
		return err
	}
	for _, env := range envs {
		r, ok := env.Find(runID)
		if !ok {
			continue
		}
		if r.Live {
			return nil
		}
		if !env.Online || env.Busy || env.Pending != "" || env.CompileError != "" {
			return fmt.Errorf("workflow %s cannot run now", env.ID)
		}
		c.mu.Lock()
		mw := c.byID[env.ID]
		c.mu.Unlock()
		if mw == nil {
			return errors.New("unknown workflow environment")
		}
		if err := mw.unchanged(env); err != nil {
			return err
		}
		c.resume(runID, mw, true)
		return nil
	}
	return fmt.Errorf("run %s not found in workspace workflows", runID)
}

// unchanged reports an error if the file no longer holds the plan that the
// environment was compiled from.
func (mw *managedWorkflow) unchanged(env Environment) error {
	data, err := os.ReadFile(mw.file)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != env.Source {
		return errors.New("workflow changed on disk, rescan or reopen it")
	}
	return nil
}

func (c *ControlCenter) resume(runID string, mw *managedWorkflow, unattended bool) {
	plan := mw.plan
	_, state, err := c.store.OpenRun(runID)
	if err == nil && len(state.Params) > 0 {
		if ir, ds, cerr := compile.File(mw.file, compile.Options{TargetName: local.TargetID, Params: state.Params, AdapterSchemas: c.adapterSchemas}); cerr == nil && !eusocia.HasErrors(ds) && ir != nil {
			if lowered, lds := local.NewTarget().Lower(ir, eusocia.LowerOptions{Params: extraBindings(ir, state.Params)}); !eusocia.HasErrors(lds) && lowered != nil {
				plan = lowered
			}
		}
	}
	c.startExecution(runID, mw.id, mw.file, mw.base.Pipeline, plan, func(o *local.LocalOptions) { o.Unattended = unattended }, false, true)
}

// Rescan discovers workspace `.eus` files (and any explicitly passed files or
// still-present ad-hoc dispatched files) and compiles them safely.
func (c *ControlCenter) Rescan() error {
	paths, err := c.discoverFiles()
	if err != nil {
		return err
	}
	compiled := make([]*managedWorkflow, 0, len(paths))
	byID := make(map[string]*managedWorkflow, len(paths))
	for _, file := range paths {
		id := c.workflowIDFor(file)
		mw := c.compileManagedFile(id, file, false)
		compiled = append(compiled, mw)
		byID[id] = mw
	}
	c.mu.Lock()
	for _, existing := range c.workflows {
		if existing.adHoc {
			if _, ok := byID[existing.id]; !ok {
				compiled = append(compiled, existing)
				byID[existing.id] = existing
			}
		}
	}
	c.workflows = compiled
	c.byID = byID
	c.mu.Unlock()
	c.hub.Publish("workspace.rescanned", "", "", "")
	return nil
}

func (c *ControlCenter) discoverFiles() ([]string, error) {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		clean := filepath.Clean(p)
		if !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
	}
	for _, f := range c.explicitFiles {
		add(f)
	}
	skipDirs := map[string]bool{
		".git":         true,
		".eusocia":     true,
		".buckley":     true,
		"node_modules": true,
		"vendor":       true,
		"dist":         true,
		"testdata":     true,
	}
	walkErr := filepath.WalkDir(c.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) && path == c.dir {
				return nil
			}
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path != c.dir && (skipDirs[name] || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			rel, _ := filepath.Rel(c.dir, path)
			if rel != "." && strings.Count(filepath.ToSlash(rel), "/") >= 5 {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(name, ".eus") {
			add(path)
		}
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	// Surface explicitly requested files first, then sorted discovered files.
	explicitCount := len(c.explicitFiles)
	if explicitCount < len(out) {
		slices.Sort(out[explicitCount:])
	}
	// Load any persisted ad-hoc dispatched workflows from runsDir sibling dir.
	dispatchedDir := filepath.Join(filepath.Dir(c.store.Root()), "dispatched")
	if entries, err := os.ReadDir(dispatchedDir); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".eus") {
				add(filepath.Join(dispatchedDir, ent.Name()))
			}
		}
	}
	return out, nil
}

func (c *ControlCenter) workflowIDFor(absFile string) string {
	dispatchedDir := filepath.Join(filepath.Dir(c.store.Root()), "dispatched")
	if rel, err := filepath.Rel(dispatchedDir, absFile); err == nil && !strings.HasPrefix(rel, "..") {
		return "dispatched/" + strings.TrimSuffix(filepath.ToSlash(rel), ".eus")
	}
	if rel, err := filepath.Rel(c.dir, absFile); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return absFile
}

func (c *ControlCenter) compileManagedFile(id, file string, adHoc bool) *managedWorkflow {
	mw := &managedWorkflow{id: id, file: file, adHoc: adHoc}
	src, err := os.ReadFile(file)
	if err != nil {
		mw.compileErr = err.Error()
		mw.base = Environment{
			ID:           id,
			Pipeline:     filepath.Base(file),
			Online:       true,
			LabelsHidden: c.visibility.HideLabels,
			CompileError: mw.compileErr,
		}
		return mw
	}
	ir, diags, err := compile.Source(file, src, compile.Options{TargetName: local.TargetID, AdapterSchemas: c.adapterSchemas})
	if err != nil {
		mw.compileErr = err.Error()
	} else if ir == nil || eusocia.HasErrors(diags) {
		mw.compileErr = formatFirstDiagnostic(diags)
	}
	if mw.compileErr != "" {
		mw.base = Environment{
			ID:           id,
			Pipeline:     filepath.Base(file),
			Online:       true,
			LabelsHidden: c.visibility.HideLabels,
			CompileError: mw.compileErr,
		}
		if c.visibility.HideLabels {
			mw.base.Pipeline = "Private workflow"
			mw.base.CompileError = "Compilation failed"
		}
		return mw
	}
	plan, lds := local.NewTarget().Lower(ir, eusocia.LowerOptions{})
	if eusocia.HasErrors(lds) {
		mw.compileErr = formatFirstDiagnostic(lds)
		name := ir.Metadata.Name
		if name == "" {
			name = filepath.Base(file)
		}
		errText := mw.compileErr
		if c.visibility.HideLabels {
			name = "Private workflow"
			errText = "Lowering failed"
		}
		mw.base = Environment{ID: id, Pipeline: name, Online: true, LabelsHidden: c.visibility.HideLabels, CompileError: errText}
		return mw
	}
	report, err := explain.Explain(ir)
	if err != nil {
		mw.compileErr = err.Error()
		name := ir.Metadata.Name
		if name == "" {
			name = filepath.Base(file)
		}
		errText := mw.compileErr
		if c.visibility.HideLabels {
			name = "Private workflow"
			errText = "Explain failed"
		}
		mw.base = Environment{ID: id, Pipeline: name, Online: true, LabelsHidden: c.visibility.HideLabels, CompileError: errText}
		return mw
	}
	opts := c.opts
	opts.SourcePath = file
	base, aliases := projectIR(id, ir, report, opts, c.visibility)
	if !c.visibility.HideLabels {
		if label := displayPipelineName(ir, base.Pipeline); label != "" {
			base.Pipeline = label
		}
	}
	mw.base = base
	mw.plan = plan
	mw.report = report
	mw.aliases = aliases
	return mw
}

func displayPipelineName(ir *eusocia.IR, fallback string) string {
	if ir != nil {
		if len(ir.Root.Children) == 1 && strings.TrimSpace(ir.Root.Children[0].Label) != "" {
			return ir.Root.Children[0].Label
		}
		if strings.TrimSpace(ir.Root.Label) != "" {
			return ir.Root.Label
		}
		if strings.TrimSpace(ir.Metadata.Name) != "" {
			return ir.Metadata.Name
		}
	}
	return fallback
}

func formatFirstDiagnostic(diags []eusocia.Diagnostic) string {
	for _, d := range diags {
		if d.Severity == "" || d.Severity == eusocia.SeverityError {
			return d.Format()
		}
	}
	if len(diags) > 0 {
		return diags[0].Format()
	}
	return "compilation produced no IR"
}

func (c *ControlCenter) readAllStates() ([]journal.RunState, error) {
	entries, err := os.ReadDir(c.store.Root())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, errors.New("cannot read journal directory")
	}
	c.stateCacheMu.Lock()
	if c.stateCache == nil {
		c.stateCache = make(map[string]cachedRunState)
	}
	seen := make(map[string]struct{}, len(entries))
	out := make([]journal.RunState, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "run-") {
			continue
		}
		runName := entry.Name()
		seen[runName] = struct{}{}
		statePath := filepath.Join(c.store.Root(), runName, "state.json")
		info, serr := os.Stat(statePath)
		if serr != nil {
			delete(c.stateCache, runName)
			continue
		}
		modNano := info.ModTime().UnixNano()
		size := info.Size()
		if cached, ok := c.stateCache[runName]; ok && cached.modTime == modNano && cached.size == size {
			out = append(out, cached.state)
			continue
		}
		raw, rerr := os.ReadFile(statePath)
		if rerr != nil {
			delete(c.stateCache, runName)
			continue
		}
		var st journal.RunState
		if json.Unmarshal(raw, &st) != nil || st.RunID != runName {
			delete(c.stateCache, runName)
			continue
		}
		c.stateCache[runName] = cachedRunState{modTime: modNano, size: size, state: st}
		out = append(out, st)
	}
	for key := range c.stateCache {
		if _, ok := seen[key]; !ok {
			delete(c.stateCache, key)
		}
	}
	c.stateCacheMu.Unlock()
	return out, nil
}

func (c *ControlCenter) matchWorkflowLocked(st journal.RunState) *managedWorkflow {
	if envID, ok := c.activeEnv[st.RunID]; ok {
		if mw := c.byID[envID]; mw != nil {
			return mw
		}
	}
	path := st.SourcePath
	if path != "" && !filepath.IsAbs(path) {
		path = filepath.Join(c.dir, path)
	}
	clean := ""
	if path != "" {
		clean = filepath.Clean(path)
	}
	var byPath, byHash *managedWorkflow
	for _, mw := range c.workflows {
		if clean != "" && filepath.Clean(mw.file) == clean {
			if st.SemanticPlanHash == "" || mw.base.Plan == st.SemanticPlanHash {
				return mw
			}
			if byPath == nil {
				byPath = mw
			}
		}
		if byHash == nil && st.SemanticPlanHash != "" && mw.base.Plan == st.SemanticPlanHash {
			byHash = mw
		}
	}
	if byPath != nil {
		return byPath
	}
	return byHash
}

func (c *ControlCenter) Environments() ([]Environment, error) {
	states, err := c.readAllStates()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()

	c.mu.Lock()
	defer c.mu.Unlock()

	envs := make([]Environment, 0, len(c.workflows))
	idxByID := make(map[string]int, len(c.workflows))
	for i, mw := range c.workflows {
		e := mw.base
		e.Drained = c.drained[mw.id]
		e.Notice = c.notices[mw.id]
		for _, envID := range c.activeEnv {
			if envID == mw.id {
				e.Busy = true
				break
			}
		}
		envs = append(envs, e)
		idxByID[mw.id] = i
	}
	for _, st := range states {
		mw := c.matchWorkflowLocked(st)
		if mw == nil {
			continue
		}
		idx, ok := idxByID[mw.id]
		if !ok {
			continue
		}
		_, isActive := c.active[st.RunID]
		r := runFromState(st, isActive || c.store.RunActive(st, nil), c.latest[st.RunID], mw.aliases, now)
		envs[idx].Runs = append(envs[idx].Runs, r)
	}
	for i := range envs {
		slices.SortFunc(envs[i].Runs, func(a, b Run) int { return strings.Compare(b.Started, a.Started) })
		if len(envs[i].Runs) > 40 {
			envs[i].Runs = envs[i].Runs[:40]
		}
	}
	return envs, nil
}

func (c *ControlCenter) Dispatch(cmd Command) error {
	c.mu.Lock()
	mw := c.byID[cmd.Environment]
	c.mu.Unlock()
	if mw == nil {
		return errors.New("unknown workflow environment")
	}

	envs, err := c.Environments()
	if err != nil {
		return err
	}
	var env Environment
	found := false
	for _, item := range envs {
		if item.ID == cmd.Environment {
			env = item
			found = true
			break
		}
	}
	if !found || env.CompileError != "" {
		return errors.New("workflow has compile errors or is unavailable")
	}
	if err := env.Validate(cmd); err != nil {
		return err
	}

	switch cmd.Action {
	case "drain", "enable":
		c.mu.Lock()
		c.drained[cmd.Environment] = cmd.Action == "drain"
		c.mu.Unlock()
		c.hub.Publish("workflow."+cmd.Action, cmd.Environment, "", "")
		return nil
	case "cancel":
		c.mu.Lock()
		cancel := c.active[cmd.RunID]
		c.mu.Unlock()
		if cancel == nil {
			return errors.New("run not owned by this session")
		}
		cancel()
		c.hub.Publish("run.canceled", cmd.Environment, cmd.RunID, "canceling")
		return nil
	}

	if err := mw.unchanged(env); err != nil {
		return err
	}

	switch cmd.Action {
	case "approve", "reject", "signal":
		_, state, err := c.store.OpenRun(cmd.RunID)
		if err != nil || state.Status != journal.StatusWaiting || state.UpdatedAt != cmd.Revision || waitName(state, mw.aliases) != cmd.Node {
			return errors.New("waiting node changed")
		}
		if cmd.Action == "signal" {
			_, err = c.store.RecordSignal(cmd.RunID, state.WaitSignal, "")
		} else {
			_, err = c.store.RecordApproval(cmd.RunID, state.WaitingNodeID, cmd.Action == "approve", "", "console")
		}
		if err != nil {
			return errors.New("could not record decision")
		}
		c.invalidateHistoryCache()
		c.hub.Publish("run."+cmd.Action, cmd.Environment, cmd.RunID, state.Status)
		return nil
	case "start":
		c.startExecution(newRunID(), mw.id, mw.file, mw.base.Pipeline, mw.plan, nil, false, false)
		return nil
	case "resume":
		c.resume(cmd.RunID, mw, false)
		return nil
	}
	return errors.New("unknown action")
}

func (c *ControlCenter) startExecution(runID, envID, file, pipelineID string, plan eusocia.Plan, extraOpts func(*local.LocalOptions), noCache, resume bool) {
	ctx, cancel := context.WithCancel(c.ctx)
	c.mu.Lock()
	c.active[runID] = cancel
	c.activeEnv[runID] = envID
	delete(c.notices, envID)
	c.mu.Unlock()
	c.invalidateHistoryCache()
	c.hub.Publish("run.started", envID, runID, "running")

	go func() {
		opts := c.opts
		opts.PipelineID = pipelineID
		opts.SourcePath = file
		opts.RunsDir = c.store.Root()
		opts.RunID = runID
		if opts.HistoryBackend == "" {
			opts.HistoryBackend = c.historyBackend
		}
		if noCache {
			opts.NoCache = true
		}
		if extraOpts != nil {
			extraOpts(&opts)
		}
		prevOnEvent := opts.OnEvent
		var evMu sync.Mutex
		var lastPing time.Time
		opts.OnEvent = func(ev eusocia.AdapterEvent) {
			if prevOnEvent != nil {
				prevOnEvent(ev)
			}
			evMu.Lock()
			due := time.Since(lastPing) >= 250*time.Millisecond
			if due {
				lastPing = time.Now()
			}
			evMu.Unlock()
			if due {
				c.hub.Publish("run.updated", envID, runID, "running")
			}
		}
		ex := local.NewExecutor(opts)
		rt := eusocia.Runtime{
			WorkDir:    c.dir,
			RunsDir:    c.store.Root(),
			HistoryDir: c.historyDir,
			Env:        os.Getenv,
			Secrets:    local.EnvSecrets,
		}
		var rec eusocia.Receipt
		var err error
		if resume {
			rec, err = ex.Resume(ctx, runID, plan, rt)
		} else {
			rec, err = ex.Execute(ctx, plan, rt)
		}
		cancel()

		c.mu.Lock()
		delete(c.active, runID)
		delete(c.activeEnv, runID)
		rec.Outputs = nil
		c.latest[runID] = rec
		if err != nil && !errors.Is(err, context.Canceled) {
			c.notices[envID] = "Execution stopped. Check the runner locally."
		}
		c.mu.Unlock()
		c.invalidateHistoryCache()
		c.hub.Publish("run.finished", envID, runID, rec.Status)
	}()
}

// Wait blocks until every run that this control center started has ended.
// Cancel the context given to NewControlCenter first.
func (c *ControlCenter) Wait() {
	for {
		c.mu.Lock()
		active := len(c.active)
		c.mu.Unlock()
		if active == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func newRunID() string {
	return "run-" + time.Now().UTC().Format("20060102T150405Z") + "-" + rand.Text()[:10]
}

func (c *ControlCenter) Workflows() ([]WorkflowEntry, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]WorkflowEntry, 0, len(c.workflows))
	for _, mw := range c.workflows {
		if mw.adHoc {
			continue
		}
		out = append(out, WorkflowEntry{
			ID:           mw.id,
			Pipeline:     mw.base.Pipeline,
			Plan:         mw.base.Plan,
			Source:       mw.base.Source,
			WaveCount:    len(mw.report.Waves),
			StepCount:    len(mw.base.Steps),
			Params:       slices.Clone(mw.base.Params),
			Steps:        slices.Clone(mw.base.Steps),
			CompileError: mw.compileErr,
		})
	}
	return out, nil
}

func (c *ControlCenter) compileRequest(req DispatchRequest) (filePath string, ir *eusocia.IR, report explain.Report, plan eusocia.Plan, diags []DiagnosticSummary, errMsg string) {
	var srcBytes []byte
	var name string
	switch req.Mode {
	case "", "workspace":
		c.mu.Lock()
		mw := c.byID[req.Environment]
		c.mu.Unlock()
		if mw == nil {
			return "", nil, explain.Report{}, nil, nil, "select a workspace workflow"
		}
		filePath = mw.file
		name = mw.file
		var err error
		srcBytes, err = os.ReadFile(mw.file)
		if err != nil {
			return "", nil, explain.Report{}, nil, nil, err.Error()
		}
	case "source":
		if c.visibility.HideLabels {
			return "", nil, explain.Report{}, nil, nil, "inline source dispatch is disabled when labels are redacted"
		}
		if strings.TrimSpace(req.Source) == "" {
			return "", nil, explain.Report{}, nil, nil, "workflow source is empty"
		}
		srcBytes = []byte(req.Source)
		name = "dispatch.eus"
	default:
		return "", nil, explain.Report{}, nil, nil, fmt.Sprintf("unsupported dispatch mode %q", req.Mode)
	}

	params, err := parseDispatchParams(req.Params)
	if err != nil {
		return "", nil, explain.Report{}, nil, nil, err.Error()
	}
	compiledIR, compDiags, err := compile.Source(name, srcBytes, compile.Options{
		TargetName:     local.TargetID,
		AdapterSchemas: c.adapterSchemas,
		Params:         params,
	})
	if err != nil {
		return "", nil, explain.Report{}, nil, nil, err.Error()
	}
	if compiledIR == nil || eusocia.HasErrors(compDiags) {
		return "", nil, explain.Report{}, nil, toDiagSummaries(compDiags), "compilation failed"
	}
	targets := trimSlice(req.TargetNodes)
	from := trimSlice(req.FromNodes)
	if len(targets) > 0 || len(from) > 0 {
		sliced, serr := eusocia.SelectSubgraph(compiledIR, eusocia.SelectOptions{Targets: targets, From: from})
		if serr != nil {
			return "", nil, explain.Report{}, nil, nil, serr.Error()
		}
		compiledIR = sliced
	}
	lowered, lds := local.NewTarget().Lower(compiledIR, eusocia.LowerOptions{Params: extraBindings(compiledIR, params)})
	if eusocia.HasErrors(lds) {
		return "", nil, explain.Report{}, nil, toDiagSummaries(lds), "lowering failed"
	}
	rep, err := explain.Explain(compiledIR)
	if err != nil {
		return "", nil, explain.Report{}, nil, nil, err.Error()
	}
	return filePath, compiledIR, rep, lowered, toDiagSummaries(append(compDiags, lds...)), ""
}

func (c *ControlCenter) CheckSource(req DispatchRequest) CheckResponse {
	_, ir, rep, plan, diags, errMsg := c.compileRequest(req)
	if errMsg != "" || ir == nil {
		return CheckResponse{OK: false, Diagnostics: diags, Error: errMsg}
	}
	envBase, _ := projectIR("preview", ir, rep, c.opts, c.visibility)
	if !c.visibility.HideLabels {
		envBase.Pipeline = displayPipelineName(ir, envBase.Pipeline)
	}
	waves := make([][]string, len(rep.Waves))
	for i, w := range rep.Waves {
		waves[i] = make([]string, len(w.Nodes))
		for j, id := range w.Nodes {
			if c.visibility.HideLabels {
				waves[i][j] = fmt.Sprintf("step-%02d", j+1)
			} else {
				waves[i][j] = nodeName(id)
			}
		}
	}
	return CheckResponse{
		OK:          true,
		Pipeline:    envBase.Pipeline,
		PlanHash:    plan.SemanticHash(),
		WaveCount:   len(rep.Waves),
		StepCount:   len(envBase.Steps),
		Waves:       waves,
		Params:      envBase.Params,
		Diagnostics: diags,
	}
}

func (c *ControlCenter) Launch(req DispatchRequest) (LaunchResponse, error) {
	if c.visibility.HideLabels && req.Mode == "source" {
		return LaunchResponse{}, errors.New("inline source dispatch is disabled when labels are redacted")
	}
	filePath, ir, rep, plan, _, errMsg := c.compileRequest(req)
	if errMsg != "" || ir == nil {
		return LaunchResponse{}, errors.New(errMsg)
	}

	runID := newRunID()
	envID := req.Environment
	pipelineName := displayPipelineName(ir, rep.Pipeline)
	if req.Mode == "source" {
		if strings.TrimSpace(req.SaveAs) != "" {
			savedPath, relID, err := c.resolveSavePath(req.SaveAs)
			if err != nil {
				return LaunchResponse{}, err
			}
			if err := os.MkdirAll(filepath.Dir(savedPath), 0o755); err != nil {
				return LaunchResponse{}, fmt.Errorf("create workflow directory: %w", err)
			}
			if err := verifySaveTarget(filepath.Dir(c.dir), savedPath); err != nil {
				return LaunchResponse{}, err
			}
			if err := writeWorkflowAtomically(savedPath, []byte(req.Source)); err != nil {
				return LaunchResponse{}, fmt.Errorf("save workflow: %w", err)
			}
			filePath = savedPath
			envID = relID
		} else {
			dispatchedDir := filepath.Join(filepath.Dir(c.store.Root()), "dispatched")
			if err := os.MkdirAll(dispatchedDir, 0o755); err != nil {
				return LaunchResponse{}, fmt.Errorf("create dispatched dir: %w", err)
			}
			filePath = filepath.Join(dispatchedDir, runID+".eus")
			if err := os.WriteFile(filePath, []byte(req.Source), 0o600); err != nil {
				return LaunchResponse{}, fmt.Errorf("persist dispatched workflow: %w", err)
			}
			envID = "dispatched/" + runID
		}
		opts := c.opts
		opts.SourcePath = filePath
		base, aliases := projectIR(envID, ir, rep, opts, c.visibility)
		base.Plan = plan.SemanticHash()
		if !c.visibility.HideLabels && pipelineName != "" {
			base.Pipeline = pipelineName
		}
		mw := &managedWorkflow{
			id:      envID,
			file:    filePath,
			base:    base,
			plan:    plan,
			report:  rep,
			aliases: aliases,
			adHoc:   strings.TrimSpace(req.SaveAs) == "",
		}
		c.mu.Lock()
		replaced := false
		for i, existing := range c.workflows {
			if existing.id == envID {
				c.workflows[i] = mw
				replaced = true
				break
			}
		}
		if !replaced {
			c.workflows = append(c.workflows, mw)
		}
		c.byID[envID] = mw
		c.mu.Unlock()
	} else {
		c.mu.Lock()
		drained := c.drained[envID]
		if mw := c.byID[envID]; mw != nil && mw.base.Pipeline != "" && !c.visibility.HideLabels {
			pipelineName = mw.base.Pipeline
		}
		c.mu.Unlock()
		if drained {
			return LaunchResponse{}, errors.New("environment is drained")
		}
	}

	c.startExecution(runID, envID, filePath, pipelineName, plan, nil, req.NoCache, false)
	return LaunchResponse{
		RunID:       runID,
		Environment: envID,
		Pipeline:    pipelineName,
		PlanHash:    plan.SemanticHash(),
	}, nil
}

func writeWorkflowAtomically(path string, data []byte) (err error) {
	if info, statErr := os.Lstat(path); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return errors.New("save target cannot be a symlink")
	} else if statErr != nil && !os.IsNotExist(statErr) {
		return statErr
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-eus-*")
	if err != nil {
		return err
	}
	defer func() {
		_ = os.Remove(tmp.Name())
	}()
	if err = tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err = tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if info, statErr := os.Lstat(path); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return errors.New("save target cannot be a symlink")
	} else if statErr != nil && !os.IsNotExist(statErr) {
		return statErr
	}
	return os.Rename(tmp.Name(), path)
}

func (c *ControlCenter) resolveSavePath(saveAs string) (string, string, error) {
	trimmed := strings.TrimSpace(saveAs)
	if trimmed == "" {
		return "", "", errors.New("save path is required")
	}
	for _, r := range trimmed {
		if r < ' ' || r == 0x7f {
			return "", "", errors.New("save path contains control characters")
		}
	}
	if filepath.IsAbs(trimmed) {
		return "", "", errors.New("save path must be workspace-relative")
	}
	slash := filepath.ToSlash(filepath.Clean(trimmed))
	if slash == "." || slash == ".." || strings.HasPrefix(slash, "../") || strings.Contains(slash, "/../") {
		return "", "", errors.New("save path cannot escape workspace")
	}
	if !strings.HasSuffix(slash, ".eus") {
		slash += ".eus"
	}
	for _, segment := range strings.Split(slash, "/") {
		if strings.HasPrefix(segment, ".") {
			return "", "", errors.New("cannot save inside hidden workspace metadata")
		}
	}
	root, err := filepath.EvalSymlinks(c.dir)
	if err != nil {
		return "", "", fmt.Errorf("resolve workspace: %w", err)
	}
	target := filepath.Join(root, filepath.FromSlash(slash))
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", errors.New("save path must stay inside workspace")
	}
	if err := verifySaveTarget(root, target); err != nil {
		return "", "", err
	}
	return target, filepath.ToSlash(rel), nil
}

// verifySaveTarget resolves each existing component without following it blindly,
// rejecting symlinked parents that leave the workspace and all symlink targets.
func verifySaveTarget(root, target string) error {
	current := root
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return errors.New("save path must stay inside workspace")
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect save path: %w", err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		if current == target {
			return errors.New("save target cannot be a symlink")
		}
		resolved, err := resolveSymlinkChain(current)
		if err != nil {
			return fmt.Errorf("resolve save path symlink: %w", err)
		}
		rel, err := filepath.Rel(root, resolved)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return errors.New("save path symlink escapes workspace")
		}
		current = resolved
	}
	return nil
}

func resolveSymlinkChain(path string) (string, error) {
	current := path
	for hops := 0; hops < 40; hops++ {
		info, err := os.Lstat(current)
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return filepath.EvalSymlinks(current)
		}
		dest, err := os.Readlink(current)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(dest) {
			dest = filepath.Join(filepath.Dir(current), dest)
		}
		current = filepath.Clean(dest)
	}
	return "", errors.New("too many symlink hops")
}

func (c *ControlCenter) RunEvents(runID string) ([]EventSummary, error) {
	if strings.TrimSpace(runID) == "" {
		return nil, nil
	}
	events, err := c.store.ReadEvents(runID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, errors.New("cannot read run events")
	}
	var aliases map[string]string
	if _, st, oerr := c.store.OpenRun(runID); oerr == nil {
		c.mu.Lock()
		if mw := c.matchWorkflowLocked(st); mw != nil {
			aliases = mw.aliases
		}
		c.mu.Unlock()
	}
	out := make([]EventSummary, 0, len(events))
	for _, ev := range events {
		item := EventSummary{
			Seq:        ev.Seq,
			Kind:       string(ev.Kind),
			At:         ev.At,
			Node:       aliasOrPublic(ev.NodeID, aliases),
			Status:     ev.NodeStatus,
			WaitKind:   ev.WaitKind,
			CostMicros: ev.CostMicros,
		}
		if item.Status == "" {
			item.Status = ev.Status
		}
		if ev.TotalCostMicros > 0 && item.CostMicros == 0 {
			item.CostMicros = ev.TotalCostMicros
		}
		if ev.Step != nil {
			item.DurationMS = ev.Step.DurationMS
			item.Cached = ev.Step.CacheHit
			if ev.Step.CostMicrosUSD > 0 {
				item.CostMicros = ev.Step.CostMicrosUSD
			}
		}
		out = append(out, item)
	}
	return out, nil
}

func (c *ControlCenter) invalidateHistoryCache() {
	c.histMu.Lock()
	c.histCached = time.Time{}
	c.histResult = nil
	c.histMu.Unlock()
}

func (c *ControlCenter) queryHistory() *history.QueryResult {
	c.histMu.Lock()
	defer c.histMu.Unlock()
	if c.histResult != nil && time.Since(c.histCached) < 2*time.Second {
		return c.histResult
	}
	if _, err := os.Stat(c.historyDir); err != nil {
		return nil
	}
	store, err := history.NewStoreWithBackend(c.historyDir, history.BackendKind(c.historyBackend))
	if err != nil {
		return nil
	}
	res, err := store.Query(history.QueryFilter{})
	if err != nil {
		return nil
	}
	c.histCached = time.Now()
	c.histResult = &res
	return c.histResult
}

func (c *ControlCenter) Overview() (Overview, error) {
	states, err := c.readAllStates()
	if err != nil {
		return Overview{}, err
	}
	hist := c.queryHistory()
	now := time.Now().UTC()

	c.mu.Lock()
	wfCount := 0
	for _, mw := range c.workflows {
		if !mw.adHoc {
			wfCount++
		}
	}
	activeCount := len(c.active)
	activeMap := maps.Clone(c.active)
	latestMap := maps.Clone(c.latest)
	drainedMap := maps.Clone(c.drained)

	stateByID := make(map[string]journal.RunState, len(states))
	mwByRun := make(map[string]*managedWorkflow, len(states))
	for _, st := range states {
		stateByID[st.RunID] = st
		mwByRun[st.RunID] = c.matchWorkflowLocked(st)
	}
	c.mu.Unlock()

	diagByRun := map[string]eusocia.RunDiagnostic{}
	if hist != nil {
		for _, d := range hist.DetailedRuns {
			diagByRun[d.RunID] = d
		}
	}

	seen := map[string]bool{}
	var summaries []RunSummary
	var attention []AttentionItem
	stepKinds := map[string]*stepKindAcc{}

	accumulateStep := func(kind, status string, durMS, cost int64) {
		if kind == "" {
			kind = "step"
		}
		acc := stepKinds[kind]
		if acc == nil {
			acc = &stepKindAcc{kind: kind}
			stepKinds[kind] = acc
		}
		acc.count++
		if status == "ok" || status == "skipped" {
			acc.pass++
		} else if status == "domain_failed" || status == "infra_error" || status == "canceled" {
			acc.fail++
		}
		acc.cost += cost
		acc.durations = append(acc.durations, durMS)
	}

	for _, st := range states {
		seen[st.RunID] = true
		mw := mwByRun[st.RunID]
		var aliases map[string]string
		envID := ""
		stepTotal := 0
		pipeline := st.PipelineID
		if mw != nil {
			aliases = mw.aliases
			envID = mw.id
			stepTotal = len(mw.base.Steps)
			if c.visibility.HideLabels {
				pipeline = mw.base.Pipeline
			}
		} else if c.visibility.HideLabels {
			pipeline = "Private workflow"
		}
		_, isActive := activeMap[st.RunID]
		run := runFromState(st, isActive || c.store.RunActive(st, nil), latestMap[st.RunID], aliases, now)

		done := 0
		hits := 0
		var sumStepDur int64
		for _, step := range run.Steps {
			if step.Status == "ok" || step.Status == "skipped" {
				done++
			}
			if step.Cached {
				hits++
			}
			sumStepDur += step.Duration
		}
		if stepTotal < len(run.Steps) {
			stepTotal = len(run.Steps)
		}
		durMS := computeRunDurationMS(st.StartedAt, st.FinishedAt, sumStepDur)
		if d, ok := diagByRun[st.RunID]; ok && d.TotalDurationMS > 0 {
			durMS = d.TotalDurationMS
		}
		for _, node := range st.Completed {
			accumulateStep(node.Step.Kind, node.Status, node.Step.DurationMS, node.Step.CostMicrosUSD)
		}

		summaries = append(summaries, RunSummary{
			RunID:       st.RunID,
			Pipeline:    pipeline,
			EnvID:       envID,
			Plan:        st.SemanticPlanHash,
			Revision:    st.UpdatedAt,
			Node:        run.Node,
			Status:      run.Status,
			Started:     st.StartedAt,
			Finished:    st.FinishedAt,
			DurationMS:  durMS,
			StepDone:    done,
			StepTotal:   stepTotal,
			CacheHits:   hits,
			CostMicros:  run.Cost,
			Resumes:     run.Resumes,
			Recoverable: run.Recoverable,
			Wait:        run.Wait,
		})

		envStub := Environment{ID: envID, Plan: st.SemanticPlanHash, Online: mw != nil, Busy: isActive, Drained: drainedMap[envID]}
		actions := envStub.Actions(run)
		if run.Status == journal.StatusWaiting || run.Recoverable != "" || run.Status == journal.StatusDomainFailed || run.Status == journal.StatusInfraError {
			reason := attentionReason(run)
			if reason != "" {
				attention = append(attention, AttentionItem{
					RunID:    st.RunID,
					Pipeline: pipeline,
					EnvID:    envID,
					Plan:     st.SemanticPlanHash,
					Revision: run.Revision,
					Node:     run.Node,
					Status:   run.Status,
					Reason:   reason,
					WaitKind: run.Wait,
					Decision: run.Decision,
					Actions:  actions,
				})
			}
		}
	}

	if hist != nil {
		for _, d := range hist.DetailedRuns {
			if seen[d.RunID] {
				continue
			}
			pipeline := d.PipelineID
			if c.visibility.HideLabels {
				pipeline = "Private workflow"
			}
			done, hits := 0, 0
			for _, st := range d.Steps {
				if st.Status == "ok" || st.Status == "skipped" {
					done++
				}
				if st.CacheHit {
					hits++
				}
				accumulateStep(st.Kind, st.Status, st.DurationMS, st.CostMicrosUSD)
			}
			summaries = append(summaries, RunSummary{
				RunID:      d.RunID,
				Pipeline:   pipeline,
				Plan:       d.SemanticPlanHash,
				Status:     d.Status,
				Started:    d.StartedAt,
				Finished:   d.FinishedAt,
				DurationMS: d.TotalDurationMS,
				StepDone:   done,
				StepTotal:  len(d.Steps),
				CacheHits:  hits,
				CostMicros: d.TotalCostMicrosUSD,
			})
		}
	}

	slices.SortFunc(summaries, func(a, b RunSummary) int { return strings.Compare(b.Started, a.Started) })

	var metrics FleetMetrics
	var allDurations []int64
	byPipe := map[string]*pipeAcc{}

	for _, s := range summaries {
		metrics.TotalRuns++
		metrics.TotalCostMicros += s.CostMicros
		metrics.CacheHits += s.CacheHits
		metrics.TotalSteps += s.StepTotal
		if s.Recoverable != "" {
			metrics.Recoverable++
		}
		switch s.Status {
		case journal.StatusOK:
			metrics.Passed++
		case journal.StatusWaiting:
			metrics.Waiting++
		case journal.StatusRunning:
			metrics.Running++
		case journal.StatusDomainFailed, journal.StatusInfraError, journal.StatusCanceled:
			metrics.Failed++
		}
		if s.DurationMS > 0 {
			allDurations = append(allDurations, s.DurationMS)
		}
		key := s.Pipeline
		if s.EnvID != "" {
			key = s.EnvID + "|" + s.Pipeline
		}
		pa := byPipe[key]
		if pa == nil {
			pa = &pipeAcc{pipeline: s.Pipeline, envID: s.EnvID, lastStatus: s.Status, lastStarted: s.Started}
			byPipe[key] = pa
		}
		pa.runs++
		pa.cost += s.CostMicros
		if s.Status == journal.StatusOK {
			pa.passed++
		} else if s.Status == journal.StatusWaiting {
			pa.waiting++
		} else if s.Status == journal.StatusDomainFailed || s.Status == journal.StatusInfraError || s.Status == journal.StatusCanceled {
			pa.failed++
		}
		if s.DurationMS > 0 {
			pa.durations = append(pa.durations, s.DurationMS)
		}
	}

	finishedTotal := metrics.Passed + metrics.Failed
	if finishedTotal > 0 {
		metrics.PassRatePct = float64(metrics.Passed) * 100.0 / float64(finishedTotal)
	}
	if metrics.TotalSteps > 0 {
		metrics.CacheRatePct = float64(metrics.CacheHits) * 100.0 / float64(metrics.TotalSteps)
	}
	metrics.Duration = computeDurationMetrics(allDurations)

	trendCount := min(30, len(summaries))
	trend := make([]TrendPoint, 0, trendCount)
	for i := trendCount - 1; i >= 0; i-- {
		s := summaries[i]
		trend = append(trend, TrendPoint{
			RunID:      s.RunID,
			Pipeline:   s.Pipeline,
			EnvID:      s.EnvID,
			Status:     s.Status,
			DurationMS: s.DurationMS,
			CostMicros: s.CostMicros,
			Started:    s.Started,
		})
	}

	pipelines := make([]PipelineMetric, 0, len(byPipe))
	for _, pa := range byPipe {
		dm := computeDurationMetrics(pa.durations)
		rate := 0.0
		if f := pa.passed + pa.failed; f > 0 {
			rate = float64(pa.passed) * 100.0 / float64(f)
		}
		pipelines = append(pipelines, PipelineMetric{
			Pipeline:        pa.pipeline,
			EnvID:           pa.envID,
			Runs:            pa.runs,
			Passed:          pa.passed,
			Failed:          pa.failed,
			Waiting:         pa.waiting,
			PassRatePct:     rate,
			P50MS:           dm.P50MS,
			P95MS:           dm.P95MS,
			TotalCostMicros: pa.cost,
			LastStatus:      pa.lastStatus,
			LastStarted:     pa.lastStarted,
		})
	}
	slices.SortFunc(pipelines, func(a, b PipelineMetric) int {
		if b.Runs != a.Runs {
			return b.Runs - a.Runs
		}
		return strings.Compare(a.Pipeline, b.Pipeline)
	})

	rollups := make([]StepKindMetric, 0, len(stepKinds))
	for _, acc := range stepKinds {
		dm := computeDurationMetrics(acc.durations)
		rollups = append(rollups, StepKindMetric{
			Kind:       acc.kind,
			Count:      acc.count,
			PassCount:  acc.pass,
			FailCount:  acc.fail,
			MeanMS:     dm.MeanMS,
			P95MS:      dm.P95MS,
			CostMicros: acc.cost,
		})
	}
	slices.SortFunc(rollups, func(a, b StepKindMetric) int {
		if b.Count != a.Count {
			return b.Count - a.Count
		}
		return strings.Compare(a.Kind, b.Kind)
	})

	if len(summaries) > 120 {
		summaries = summaries[:120]
	}

	return Overview{
		Workspace:     filepath.Base(c.dir),
		Metrics:       metrics,
		Trend:         trend,
		Attention:     attention,
		Pipelines:     pipelines,
		StepRollups:   rollups,
		Runs:          summaries,
		WorkflowCount: wfCount,
		ActiveRuns:    activeCount,
	}, nil
}

type pipeAcc struct {
	pipeline, envID         string
	runs, passed, failed    int
	waiting                 int
	cost                    int64
	durations               []int64
	lastStatus, lastStarted string
}

type stepKindAcc struct {
	kind              string
	count, pass, fail int
	cost              int64
	durations         []int64
}

func attentionReason(r Run) string {
	switch {
	case r.Recoverable == string(journal.ReasonCrashedPID):
		return "Worker exited · recoverable"
	case r.Recoverable == string(journal.ReasonTimerDue):
		return "Timer due · ready to resume"
	case r.Decision != "" && r.Status == journal.StatusWaiting:
		return titles[r.Decision] + " · " + nodeName(r.Node) + " · ready to resume"
	case r.Status == journal.StatusWaiting:
		return "Waiting at " + nodeName(r.Node)
	case r.Status == journal.StatusDomainFailed || r.Status == journal.StatusInfraError:
		if r.Decision == "rejected" {
			return ""
		}
		return "Stopped with " + strings.ToLower(titles[r.Status])
	default:
		return ""
	}
}

func computeRunDurationMS(started, finished string, fallbackStepSum int64) int64 {
	st, err1 := time.Parse(time.RFC3339Nano, started)
	ft, err2 := time.Parse(time.RFC3339Nano, finished)
	if err1 == nil && err2 == nil && !ft.Before(st) {
		return ft.Sub(st).Milliseconds()
	}
	return fallbackStepSum
}

func computeDurationMetrics(vals []int64) DurationMetrics {
	if len(vals) == 0 {
		return DurationMetrics{}
	}
	sorted := slices.Clone(vals)
	slices.Sort(sorted)
	var sum int64
	for _, v := range sorted {
		sum += v
	}
	pct := func(p int) int64 {
		idx := (len(sorted)*p+99)/100 - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= len(sorted) {
			idx = len(sorted) - 1
		}
		return sorted[idx]
	}
	return DurationMetrics{
		MinMS:  sorted[0],
		MeanMS: float64(sum) / float64(len(sorted)),
		P50MS:  pct(50),
		P95MS:  pct(95),
		P99MS:  pct(99),
		MaxMS:  sorted[len(sorted)-1],
	}
}

func parseDispatchParams(raw map[string]string) (map[string]eusocia.Value, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make(map[string]eusocia.Value, len(raw))
	for k, v := range raw {
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		if strings.TrimSpace(v) == "" {
			continue
		}
		trimmed := strings.TrimSpace(v)
		switch trimmed {
		case "true":
			out[key] = eusocia.Value{Kind: eusocia.ValueBool, Bool: true}
			continue
		case "false":
			out[key] = eusocia.Value{Kind: eusocia.ValueBool, Bool: false}
			continue
		}
		if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil && trimmed[0] != '+' {
			out[key] = eusocia.Value{Kind: eusocia.ValueInt, Int: n}
			continue
		}
		if d, err := time.ParseDuration(trimmed); err == nil && strings.ContainsAny(trimmed, "smh") {
			out[key] = eusocia.Value{Kind: eusocia.ValueDuration, Duration: d}
			continue
		}
		out[key] = eusocia.Value{Kind: eusocia.ValueString, String: v}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func extraBindings(ir *eusocia.IR, params map[string]eusocia.Value) map[string]eusocia.Value {
	if len(params) == 0 {
		return nil
	}
	extra := maps.Clone(params)
	if ir != nil {
		for _, in := range ir.Inputs {
			delete(extra, in.Name)
		}
	}
	if len(extra) == 0 {
		return nil
	}
	return extra
}

func trimSlice(in []string) []string {
	var out []string
	for _, s := range in {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func toDiagSummaries(diags []eusocia.Diagnostic) []DiagnosticSummary {
	if len(diags) == 0 {
		return nil
	}
	out := make([]DiagnosticSummary, 0, len(diags))
	for _, d := range diags {
		sev := string(d.Severity)
		if sev == "" {
			sev = string(eusocia.SeverityError)
		}
		out = append(out, DiagnosticSummary{
			Code:     d.Code,
			Severity: sev,
			Line:     d.Primary.StartLine,
			Col:      d.Primary.StartCol,
			Message:  d.Message,
			Hint:     d.Hint,
		})
	}
	return out
}
