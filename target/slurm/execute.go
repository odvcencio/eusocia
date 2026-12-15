package slurm

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/history"
	"github.com/odvcencio/eusocia/journal"
)

// Options configures live sbatch submission via Executor.
type Options struct {
	SubmitCommand  string
	SubmitRunner   func(ctx context.Context, args []string, script string, workDir string) (string, error)
	HistoryDir     string
	HistoryBackend string
	RunsDir        string
	PipelineID     string
	DryRun         bool
}

// Executor submits a Slurm Plan through sbatch --parsable chains and records
// submission receipts + job IDs into Eusocia's journal and CorkscrewDB history.
type Executor struct {
	opts Options
}

// NewExecutor returns a Slurm Executor.
func NewExecutor(opts Options) *Executor {
	return &Executor{opts: opts}
}

// Execute submits plan jobs in DAG order and returns an eusocia.Receipt.
func (e *Executor) Execute(ctx context.Context, plan eusocia.Plan, rt eusocia.Runtime) (eusocia.Receipt, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	p, ok := plan.(*Plan)
	if !ok || p == nil {
		return eusocia.Receipt{TargetID: TargetID}, fmt.Errorf("slurm: execute: expected *slurm.Plan, got %T", plan)
	}
	pipelineID := strings.TrimSpace(e.opts.PipelineID)
	if pipelineID == "" {
		pipelineID = p.Pipeline
	}
	runsDir := strings.TrimSpace(e.opts.RunsDir)
	if runsDir == "" {
		runsDir = strings.TrimSpace(rt.RunsDir)
	}
	if runsDir == "" && strings.TrimSpace(rt.WorkDir) != "" {
		runsDir = filepath.Join(rt.WorkDir, ".eusocia", "runs")
	}

	var runLog *journal.RunLog
	var runID string
	if runsDir != "" {
		if jstore, err := journal.NewStore(runsDir); err == nil {
			if rl, cerr := jstore.CreateRun(journal.RunMeta{
				PipelineID:       pipelineID,
				SemanticPlanHash: p.SemanticHash(),
				Now:              time.Now().UTC(),
			}); cerr == nil {
				runLog = rl
				runID = rl.RunID()
			}
		}
	}

	started := time.Now().UTC()
	submitted := make(map[string]string, len(p.Jobs))
	outputs := make(map[string]eusocia.Value, len(p.Jobs))
	var steps []eusocia.StepDiagnostic

	for _, j := range p.Jobs {
		stepStart := time.Now().UTC()
		var depIDs []string
		for _, dep := range j.DependsOn {
			if sid := submitted[dep]; sid != "" {
				depIDs = append(depIDs, sid)
			}
		}
		args := []string{"--parsable"}
		if len(depIDs) > 0 {
			args = append(args, "--dependency=afterok:"+strings.Join(depIDs, ":"))
		}
		script := RenderBatchScript(j)
		slurmJobID, err := e.submitOne(ctx, args, script, rt.WorkDir, len(submitted)+1)
		stepEnd := time.Now().UTC()
		status := "ok"
		if err != nil {
			status = "infra_error"
		}
		step := eusocia.StepDiagnostic{
			NodeID:     j.ID,
			Kind:       j.Kind,
			RegionID:   j.RegionID,
			Attempt:    1,
			Status:     status,
			StartedAt:  stepStart.Format(time.RFC3339Nano),
			FinishedAt: stepEnd.Format(time.RFC3339Nano),
			DurationMS: stepEnd.Sub(stepStart).Milliseconds(),
			Adapter:    TargetID,
		}
		steps = append(steps, step)
		if err != nil {
			if runLog != nil {
				_ = runLog.RecordRunCompleted("infra_error", 0)
			}
			return eusocia.Receipt{
				RunID:    runID,
				TargetID: TargetID,
				PlanHash: p.SemanticHash(),
				Status:   "infra_error",
			}, err
		}
		submitted[j.ID] = slurmJobID
		outputs[j.ID+".slurm_job_id"] = eusocia.Value{Kind: eusocia.ValueString, String: slurmJobID}
		if runLog != nil {
			_ = runLog.RecordNodeCompleted(j.ID, "ok", map[string]eusocia.Value{
				"slurm_job_id": {Kind: eusocia.ValueString, String: slurmJobID},
			}, step, 0)
		}
	}

	finished := time.Now().UTC()
	if runLog != nil {
		_ = runLog.RecordRunCompleted("ok", 0)
	}

	diag := eusocia.RunDiagnostic{
		RunID:            runID,
		PipelineID:       pipelineID,
		SemanticPlanHash: p.SemanticHash(),
		StartedAt:        started.Format(time.RFC3339Nano),
		FinishedAt:       finished.Format(time.RFC3339Nano),
		TotalDurationMS:  finished.Sub(started).Milliseconds(),
		Status:           "ok",
		Steps:            steps,
	}

	histDir := strings.TrimSpace(e.opts.HistoryDir)
	if histDir == "" {
		histDir = strings.TrimSpace(rt.HistoryDir)
	}
	if histDir == "" && strings.TrimSpace(rt.WorkDir) != "" {
		histDir = filepath.Join(rt.WorkDir, ".eusocia", "history")
	}
	if histDir != "" {
		if hs, err := history.NewStoreWithBackend(histDir, history.BackendKind(e.opts.HistoryBackend)); err == nil {
			_, _ = hs.RecordRun(diag)
		}
	}

	return eusocia.Receipt{
		RunID:      runID,
		TargetID:   TargetID,
		PlanHash:   p.SemanticHash(),
		Succeeded:  true,
		Status:     "ok",
		Outputs:    outputs,
		Diagnostic: &diag,
	}, nil
}

func (e *Executor) submitOne(ctx context.Context, args []string, script, workDir string, drySeq int) (string, error) {
	if e.opts.DryRun {
		return fmt.Sprintf("dry-%d", drySeq), nil
	}
	if e.opts.SubmitRunner != nil {
		return e.opts.SubmitRunner(ctx, args, script, workDir)
	}
	bin := strings.TrimSpace(e.opts.SubmitCommand)
	if bin == "" {
		bin = "sbatch"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	if strings.TrimSpace(workDir) != "" {
		cmd.Dir = workDir
	}
	cmd.Stdin = strings.NewReader(script)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("slurm: %s %v failed: %w (%s)", bin, args, err, strings.TrimSpace(errBuf.String()))
	}
	jobID := strings.TrimSpace(outBuf.String())
	if cut, _, ok := strings.Cut(jobID, ";"); ok {
		jobID = strings.TrimSpace(cut)
	}
	if jobID == "" {
		return "", fmt.Errorf("slurm: empty job ID from %s --parsable", bin)
	}
	return jobID, nil
}
