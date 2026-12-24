package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/target/local"
)

type recoverEntry struct {
	Candidate journal.RecoveryCandidate `json:"candidate"`
	Resumed   bool                      `json:"resumed,omitempty"`
	NewStatus string                    `json:"new_status,omitempty"`
	Succeeded *bool                     `json:"succeeded,omitempty"`
	Error     string                    `json:"error,omitempty"`
}

type recoverReport struct {
	RunsDir    string         `json:"runs_dir"`
	Candidates int            `json:"candidates"`
	Resumed    int            `json:"resumed"`
	Failed     int            `json:"failed"`
	Runs       []recoverEntry `json:"runs"`
}

func cmdRecover(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		{name: "history-dir", aliases: []string{"history_dir"}, hasValue: true},
		{name: "backend", hasValue: true},
		{name: "cache-dir", aliases: []string{"cache_dir"}, hasValue: true},
		{name: "remote-cache", aliases: []string{"remote_cache"}, hasValue: true},
		{name: "remote-cache-readonly", aliases: []string{"remote_cache_readonly"}},
		{name: "pipeline", hasValue: true},
		{name: "resume"},
		{name: "allow-sunset", aliases: []string{"allow_sunset"}},
		{name: "format", hasValue: true},
		maxParallelSpec,
	})
	if err != nil {
		return usageError(stderr, "recover", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	if len(pf.positionals) != 0 {
		return usageError(stderr, "recover", fmt.Errorf("unexpected argument %q", pf.positionals[0]))
	}
	format, err := validateFormat("recover", pf.get("format"), "text", "text", "json")
	if err != nil {
		return usageError(stderr, "recover", err)
	}

	maxParallel, err := maxParallelFlag(pf)
	if err != nil {
		return usageError(stderr, "recover", err)
	}

	runsDir := resolveRunsDirFlag(pf)
	store, err := journal.NewStore(runsDir)
	if err != nil {
		return failError(stderr, "recover", err)
	}
	cands, err := store.ScanRecoverable(time.Now().UTC(), journal.ProcessAlive)
	if err != nil {
		return failError(stderr, "recover", err)
	}

	filterPipeline := strings.TrimSpace(pf.get("pipeline"))
	filtered := make([]journal.RecoveryCandidate, 0, len(cands))
	for _, c := range cands {
		if filterPipeline != "" && c.PipelineID != filterPipeline {
			continue
		}
		filtered = append(filtered, c)
	}

	workDir := pf.get("dir")
	if workDir == "" {
		workDir = "."
	}
	doResume := pf.boolean("resume")
	remoteURL, remoteToken, remoteRO := remoteCacheFromFlags(pf)

	rep := recoverReport{
		RunsDir:    runsDir,
		Candidates: len(filtered),
		Runs:       make([]recoverEntry, 0, len(filtered)),
	}

	ctx, stop := engineContext()
	defer stop()
	for _, c := range filtered {
		entry := recoverEntry{Candidate: c}
		if doResume && ctx.Err() == nil {
			receipt, diags, _, rerr := resumeStoredRun(ctx, resumeRunRequest{
				Unattended:          true,
				MaxParallel:         maxParallel,
				RunID:               c.RunID,
				WorkDir:             workDir,
				RunsDir:             runsDir,
				HistoryDir:          pf.get("history-dir"),
				HistoryBackend:      pf.get("backend"),
				CacheDir:            pf.get("cache-dir"),
				RemoteCacheURL:      remoteURL,
				RemoteCacheToken:    remoteToken,
				RemoteCacheReadOnly: remoteRO,
				PipelineID:          c.PipelineID,
				CompileOpts: compile.Options{
					AllowSunset: pf.boolean("allow-sunset"),
					TargetName:  local.TargetID,
				},
			})
			if rerr != nil {
				entry.Error = rerr.Error()
				rep.Failed++
			} else if len(diags) > 0 {
				entry.Error = diags[0].Format()
				rep.Failed++
			} else {
				entry.Resumed = true
				entry.NewStatus = receipt.Status
				ok := receipt.Succeeded
				entry.Succeeded = &ok
				rep.Resumed++
				if !receipt.Succeeded && receipt.Status != journal.StatusWaiting {
					rep.Failed++
				}
			}
		}
		rep.Runs = append(rep.Runs, entry)
	}

	if format == "json" {
		data, merr := json.MarshalIndent(rep, "", "  ")
		if merr != nil {
			return failError(stderr, "recover", merr)
		}
		ensureNewline(stdout, data)
	} else {
		fmt.Fprintf(stdout, "Candidates: %d\n", rep.Candidates)
		for _, item := range rep.Runs {
			fmt.Fprintf(stdout, "  %s\tpipeline=%s\treason=%s", item.Candidate.RunID, item.Candidate.PipelineID, item.Candidate.Reason)
			if item.Resumed {
				fmt.Fprintf(stdout, "\tresumed_status=%s", item.NewStatus)
			}
			if item.Error != "" {
				fmt.Fprintf(stdout, "\terr=%q", item.Error)
			}
			fmt.Fprintln(stdout)
		}
	}
	if rep.Failed > 0 {
		return exitError
	}
	return exitOK
}
