package main

import (
	"fmt"
	"io"
	"strconv"

	"github.com/odvcencio/eusocia/runui"
	"github.com/odvcencio/eusocia/target/local"
)

func cmdUI(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "port", hasValue: true},
		{name: "dir", hasValue: true},
		{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		{name: "history-dir", aliases: []string{"history_dir"}, hasValue: true},
		{name: "backend", hasValue: true},
		{name: "remote-cache", aliases: []string{"remote_cache"}, hasValue: true},
		{name: "remote-cache-readonly", aliases: []string{"remote_cache_readonly"}},
		{name: "lockfile", hasValue: true},
		{name: "adapter-schema", aliases: []string{"adapter_schema"}, hasValue: true},
		{name: "redact-labels"},
		maxParallelSpec,
	})
	if err != nil {
		return usageError(stderr, "ui", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	var port int
	if s := pf.get("port"); s != "" {
		port, err = strconv.Atoi(s)
		if err != nil || port < 0 || port > 65535 {
			return usageError(stderr, "ui", fmt.Errorf("invalid port"))
		}
	}
	maxParallel, err := maxParallelFlag(pf)
	if err != nil {
		return usageError(stderr, "ui", err)
	}
	workDir := pf.get("dir")
	if workDir == "" {
		workDir = "."
	}
	remoteURL, remoteToken, remoteRO := remoteCacheFromFlags(pf)
	ctx, stop := engineContext()
	defer stop()
	cc, err := runui.NewControlCenter(ctx, runui.ControlOptions{
		Dir:            workDir,
		Files:          pf.positionals,
		RunsDir:        pf.get("runs-dir"),
		HistoryDir:     pf.get("history-dir"),
		HistoryBackend: pf.get("backend"),
		AdapterSchemas: pf.getAll("adapter-schema"),
		LocalOpts: local.LocalOptions{
			HistoryBackend:      pf.get("backend"),
			RunsDir:             pf.get("runs-dir"),
			LockfilePath:        pf.get("lockfile"),
			RemoteCacheURL:      remoteURL,
			RemoteCacheToken:    remoteToken,
			RemoteCacheReadOnly: remoteRO,
			MaxParallel:         maxParallel,
		},
		Visibility: runui.Visibility{HideLabels: pf.boolean("redact-labels")},
	})
	if err != nil {
		return failError(stderr, "ui", err)
	}
	err = runui.Listen(ctx, cc, port, stdout)
	stop()
	cc.Wait()
	if err != nil {
		return failError(stderr, "ui", err)
	}
	return exitOK
}
