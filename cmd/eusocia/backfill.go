package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/execution"
	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/target/local"
)

func cmdBackfill(args []string, stdout, stderr io.Writer) int {
	specs := append(append([]flagSpec{}, commonCompileFlags...),
		flagSpec{name: "dir", hasValue: true},
		flagSpec{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		flagSpec{name: "history-dir", aliases: []string{"history_dir"}, hasValue: true},
		flagSpec{name: "backend", hasValue: true},
		flagSpec{name: "cache-dir", aliases: []string{"cache_dir"}, hasValue: true},
		flagSpec{name: "remote-cache", aliases: []string{"remote_cache"}, hasValue: true},
		flagSpec{name: "remote-cache-readonly", aliases: []string{"remote_cache_readonly"}},
		flagSpec{name: "no-cache", aliases: []string{"no_cache"}},
		flagSpec{name: "refresh-cache", aliases: []string{"refresh_cache"}},
		flagSpec{name: "lockfile", hasValue: true},
		flagSpec{name: "pipeline", hasValue: true},
		flagSpec{name: "target-node", aliases: []string{"target_node"}, hasValue: true},
		flagSpec{name: "from-node", aliases: []string{"from_node"}, hasValue: true},
		flagSpec{name: "partition", aliases: []string{"sweep-param"}, hasValue: true},
		flagSpec{name: "range", hasValue: true},
		flagSpec{name: "step", hasValue: true},
		flagSpec{name: "values", hasValue: true},
		flagSpec{name: "concurrency", hasValue: true},
		flagSpec{name: "skip-completed", aliases: []string{"skip_completed"}},
		flagSpec{name: "continue-on-error", aliases: []string{"continue_on_error"}},
		flagSpec{name: "dry-run", aliases: []string{"dry_run"}},
		maxParallelSpec,
	)
	pf, err := parseFlags(args, specs)
	if err != nil {
		return usageError(stderr, "backfill", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	format, err := validateFormat("backfill", pf.get("format"), "text", "text", "json")
	if err != nil {
		return usageError(stderr, "backfill", err)
	}
	maxParallel, err := maxParallelFlag(pf)
	if err != nil {
		return usageError(stderr, "backfill", err)
	}
	file, code, ok := singleFile("backfill", pf, stderr)
	if !ok {
		return code
	}

	partParam := strings.TrimSpace(pf.get("partition"))
	if partParam == "" {
		return usageError(stderr, "backfill", fmt.Errorf("--partition <param-name> is required (e.g. --partition day --range 2026-12-01..2026-12-05)"))
	}
	concurrency := 1
	if rawC := strings.TrimSpace(pf.get("concurrency")); rawC != "" {
		n, perr := strconv.Atoi(rawC)
		if perr != nil || n <= 0 {
			return usageError(stderr, "backfill", fmt.Errorf("invalid --concurrency %q", rawC))
		}
		concurrency = n
	}

	values := splitCSVFlags(pf.getAll("values"))
	parts, err := execution.ExpandPartitions(execution.PartitionSpec{
		Param:  partParam,
		Range:  pf.get("range"),
		Step:   pf.get("step"),
		Values: values,
	})
	if err != nil {
		return usageError(stderr, "backfill", err)
	}

	baseParams, err := parseCLIParams(pf.getAll("param"))
	if err != nil {
		return usageError(stderr, "backfill", err)
	}
	workDir := pf.get("dir")
	if workDir == "" {
		workDir = "."
	}
	runsDir := resolveRunsDirFlag(pf)

	var existingCompleted map[string]string // semanticPlanHash+"|"+bindingHash -> runID
	skipCompleted := pf.boolean("skip-completed")
	if skipCompleted && runsDir != "" {
		if jstore, jerr := journal.NewStore(runsDir); jerr == nil {
			if completedRuns, lerr := jstore.ListRuns(journal.ListFilter{Status: journal.StatusOK}); lerr == nil {
				existingCompleted = make(map[string]string, len(completedRuns))
				for _, r := range completedRuns {
					if r.SemanticPlanHash != "" && r.BindingHash != "" {
						existingCompleted[r.SemanticPlanHash+"|"+r.BindingHash] = r.RunID
					}
				}
			}
		}
	}

	type compiledPartition struct {
		idx         int
		val         string
		ir          *eusocia.IR
		plan        eusocia.Plan
		planHash    string
		bindingHash string
		pipelineID  string
	}
	prepared := make([]compiledPartition, 0, len(parts))
	pipelineID := strings.TrimSpace(pf.get("pipeline"))
	for i, val := range parts {
		pMap := maps.Clone(baseParams)
		if pMap == nil {
			pMap = make(map[string]eusocia.Value, 1)
		}
		pVal, err := parseCLIParamValue(val)
		if err != nil {
			return failError(stderr, "backfill", err)
		}
		// Keep date/integer strings exact when typed string matches partition token.
		pMap[partParam] = eusocia.Value{Kind: eusocia.ValueString, String: val}
		_ = pVal

		ir, diags, err := compile.File(file, compile.Options{
			AllowSunset:    pf.boolean("allow-sunset"),
			TargetName:     local.TargetID,
			AdapterSchemas: pf.getAll("adapter-schema"),
			Params:         pMap,
		})
		if err != nil {
			return failError(stderr, "backfill", err)
		}
		if eusocia.HasErrors(diags) {
			printDiagnostics(stderr, diags)
			return exitError
		}
		if ir == nil {
			return failError(stderr, "backfill", fmt.Errorf("%s: compilation produced no IR", file))
		}
		ir, err = applySubgraphSlice(ir, pf)
		if err != nil {
			return failError(stderr, "backfill", err)
		}
		extraBindings := runtimeBindings(ir, pMap)
		plan, lowerDiags := local.NewTarget().Lower(ir, eusocia.LowerOptions{Params: extraBindings})
		if eusocia.HasErrors(lowerDiags) {
			printDiagnostics(stderr, lowerDiags)
			return exitError
		}
		planHash := plan.SemanticHash()
		bHash := bindingHashForBackfill(ir, extraBindings)
		if pipelineID == "" {
			pipelineID = ir.Metadata.Name
			if pipelineID == "" {
				pipelineID = ir.Root.Label
			}
			if pipelineID == "" {
				pipelineID = ir.Root.ID
			}
		}
		prepared = append(prepared, compiledPartition{
			idx:         i,
			val:         val,
			ir:          ir,
			plan:        plan,
			planHash:    planHash,
			bindingHash: bHash,
			pipelineID:  pipelineID,
		})
	}

	report := execution.BackfillReport{
		PipelineID: pipelineID,
		Param:      partParam,
		Total:      len(prepared),
		DryRun:     pf.boolean("dry-run"),
		Partitions: make([]execution.BackfillPartitionResult, len(prepared)),
	}

	if pf.boolean("dry-run") {
		for _, cp := range prepared {
			res := execution.BackfillPartitionResult{
				Value:            cp.val,
				SemanticPlanHash: cp.planHash,
				BindingHash:      cp.bindingHash,
			}
			if prevRunID, ok := existingCompleted[cp.planHash+"|"+cp.bindingHash]; ok {
				res.Status = "skipped"
				res.CachedRunID = prevRunID
				report.Skipped++
			} else {
				res.Status = "planned"
				report.Planned++
			}
			report.Partitions[cp.idx] = res
		}
		return renderBackfillReport(report, format, stdout, stderr)
	}

	remoteURL, remoteToken, remoteRO := remoteCacheFromFlags(pf)
	continueOnErr := pf.boolean("continue-on-error")
	ctx, stop := engineContext()
	defer stop()
	var halt atomic.Bool
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex

	for _, cp := range prepared {
		if prevRunID, ok := existingCompleted[cp.planHash+"|"+cp.bindingHash]; ok {
			report.Partitions[cp.idx] = execution.BackfillPartitionResult{
				Value:            cp.val,
				Status:           "skipped",
				SemanticPlanHash: cp.planHash,
				BindingHash:      cp.bindingHash,
				CachedRunID:      prevRunID,
			}
			report.Skipped++
			continue
		}
		if halt.Load() || ctx.Err() != nil {
			report.Partitions[cp.idx] = execution.BackfillPartitionResult{
				Value:            cp.val,
				Status:           "skipped",
				SemanticPlanHash: cp.planHash,
				BindingHash:      cp.bindingHash,
			}
			report.Skipped++
			continue
		}

		wg.Add(1)
		sem <- struct{}{}
		go func(item compiledPartition) {
			defer wg.Done()
			defer func() { <-sem }()

			if halt.Load() || ctx.Err() != nil {
				mu.Lock()
				report.Partitions[item.idx] = execution.BackfillPartitionResult{
					Value:            item.val,
					Status:           "skipped",
					SemanticPlanHash: item.planHash,
					BindingHash:      item.bindingHash,
				}
				report.Skipped++
				mu.Unlock()
				return
			}

			exec := local.NewExecutor(local.LocalOptions{
				PipelineID:          pf.get("pipeline"),
				SourcePath:          file,
				LockfilePath:        pf.get("lockfile"),
				AllowSunset:         pf.boolean("allow-sunset"),
				NoCache:             pf.boolean("no-cache"),
				RefreshCache:        pf.boolean("refresh-cache"),
				CacheDir:            pf.get("cache-dir"),
				RemoteCacheURL:      remoteURL,
				RemoteCacheToken:    remoteToken,
				RemoteCacheReadOnly: remoteRO,
				HistoryBackend:      pf.get("backend"),
				RunsDir:             runsDir,
				MaxParallel:         maxParallel,
			})
			receipt, execErr := exec.Execute(ctx, item.plan, eusocia.Runtime{
				WorkDir:    workDir,
				HistoryDir: pf.get("history-dir"),
				RunsDir:    runsDir,
				Env:        os.Getenv,
				Secrets:    local.EnvSecrets,
			})

			res := execution.BackfillPartitionResult{
				Value:            item.val,
				RunID:            receipt.RunID,
				Status:           receipt.Status,
				SemanticPlanHash: item.planHash,
				BindingHash:      item.bindingHash,
			}
			if receipt.Diagnostic != nil {
				res.DurationMS = receipt.Diagnostic.TotalDurationMS
				res.CostMicrosUSD = receipt.Diagnostic.TotalCostMicrosUSD
			}
			if execErr != nil {
				res.Error = execErr.Error()
				if res.Status == "" {
					res.Status = journal.StatusInfraError
				}
			}
			okPart := execErr == nil && receipt.Succeeded

			mu.Lock()
			report.Partitions[item.idx] = res
			report.TotalDurationMS += res.DurationMS
			report.TotalCostMicros += res.CostMicrosUSD
			if okPart {
				report.Succeeded++
			} else {
				report.Failed++
				if !continueOnErr {
					halt.Store(true)
				}
			}
			mu.Unlock()
		}(cp)
	}
	wg.Wait()

	return renderBackfillReport(report, format, stdout, stderr)
}

func bindingHashForBackfill(ir *eusocia.IR, extra map[string]eusocia.Value) string {
	base := make(map[string]eusocia.Value)
	for _, p := range ir.Inputs {
		if p.Default != nil {
			base[p.Name] = *p.Default
		}
	}
	for k, v := range extra {
		base[k] = v
	}
	return execution.BindingHash(base)
}

func renderBackfillReport(report execution.BackfillReport, format string, stdout, stderr io.Writer) int {
	if format == "json" {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return failError(stderr, "backfill", err)
		}
		ensureNewline(stdout, data)
	} else {
		fmt.Fprintf(stdout, "Pipeline: %s\nParam: %s\nTotal: %d\nSucceeded: %d\nSkipped: %d\nFailed: %d\n",
			report.PipelineID, report.Param, report.Total, report.Succeeded, report.Skipped, report.Failed)
		if report.DryRun {
			fmt.Fprintf(stdout, "Planned: %d (dry-run)\n", report.Planned)
		}
		for _, p := range report.Partitions {
			fmt.Fprintf(stdout, "  %s: status=%s run=%s", p.Value, p.Status, p.RunID)
			if p.CachedRunID != "" {
				fmt.Fprintf(stdout, " cached_run=%s", p.CachedRunID)
			}
			if p.Error != "" {
				fmt.Fprintf(stdout, " err=%q", p.Error)
			}
			fmt.Fprintln(stdout)
		}
	}
	if report.Failed > 0 {
		return exitError
	}
	return exitOK
}
