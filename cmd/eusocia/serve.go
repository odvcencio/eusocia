package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/odvcencio/eusocia/runui"
	"github.com/odvcencio/eusocia/serve"
	"github.com/odvcencio/eusocia/target/local"
)

func cmdServe(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "runs-dir", aliases: []string{"runs_dir"}, hasValue: true},
		{name: "history-dir", aliases: []string{"history_dir"}, hasValue: true},
		{name: "backend", hasValue: true},
		{name: "remote-cache", aliases: []string{"remote_cache"}, hasValue: true},
		{name: "remote-cache-readonly", aliases: []string{"remote_cache_readonly"}},
		{name: "lockfile", hasValue: true},
		{name: "adapter-schema", aliases: []string{"adapter_schema"}, hasValue: true},
		{name: "webhook-addr", aliases: []string{"webhook_addr"}, hasValue: true},
		{name: "webhook-secret", aliases: []string{"webhook_secret"}, hasValue: true},
		{name: "allow-unsigned-loopback", aliases: []string{"allow_unsigned_loopback"}},
		{name: "max-concurrent", aliases: []string{"max_concurrent"}, hasValue: true},
		{name: "recover-interval", aliases: []string{"recover_interval"}, hasValue: true},
		{name: "recover-crashed", aliases: []string{"recover_crashed"}},
		{name: "watch", hasValue: true},
		{name: "ui"},
		{name: "ui-port", aliases: []string{"ui_port"}, hasValue: true},
		{name: "redact-labels", aliases: []string{"redact_labels"}},
		maxParallelSpec,
	})
	if err != nil {
		return usageError(stderr, "serve", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}

	opts, err := buildServeOptions(pf)
	if err != nil {
		return usageError(stderr, "serve", err)
	}
	ctx, stop := engineContext()
	defer stop()
	srv, err := serve.New(ctx, opts)
	if err != nil {
		return failError(stderr, "serve", err)
	}
	if opts.WebhookAddr != "" {
		_, _ = fmt.Fprintf(stdout, "Eusocia webhooks (HMAC)    http://%s\n", opts.WebhookAddr)
	}
	err = srv.Run(ctx, stdout)
	stop()
	srv.ControlCenter().Wait()
	if err != nil {
		return failError(stderr, "serve", err)
	}
	return exitOK
}

func buildServeOptions(pf parsedFlags) (serve.Options, error) {
	workDir := pf.get("dir")
	if workDir == "" {
		workDir = "."
	}
	maxConc := 4
	if raw := pf.get("max-concurrent"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return serve.Options{}, fmt.Errorf("invalid --max-concurrent %q", raw)
		}
		maxConc = n
	}
	recoverInterval := 5 * time.Second
	if raw := pf.get("recover-interval"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return serve.Options{}, fmt.Errorf("invalid --recover-interval %q", raw)
		}
		recoverInterval = d
	}
	uiPort := 0
	if raw := pf.get("ui-port"); raw != "" {
		p, err := strconv.Atoi(raw)
		if err != nil || p < 0 || p > 65535 {
			return serve.Options{}, fmt.Errorf("invalid --ui-port %q", raw)
		}
		uiPort = p
	}
	maxParallel, err := maxParallelFlag(pf)
	if err != nil {
		return serve.Options{}, err
	}
	watches, err := parseWatchFlags(pf.getAll("watch"))
	if err != nil {
		return serve.Options{}, err
	}
	secret := pf.get("webhook-secret")
	if secret == "" {
		secret = os.Getenv("EUSOCIA_WEBHOOK_SECRET")
	}
	webhookAddr := pf.get("webhook-addr")
	if webhookAddr != "" && strings.TrimSpace(secret) == "" && !pf.boolean("allow-unsigned-loopback") {
		return serve.Options{}, fmt.Errorf("--webhook-addr requires --webhook-secret or EUSOCIA_WEBHOOK_SECRET")
	}
	remoteURL, remoteToken, remoteRO := remoteCacheFromFlags(pf)
	return serve.Options{
		Dir:                   workDir,
		Files:                 pf.positionals,
		RunsDir:               pf.get("runs-dir"),
		HistoryDir:            pf.get("history-dir"),
		HistoryBackend:        pf.get("backend"),
		AdapterSchemas:        pf.getAll("adapter-schema"),
		LocalOpts:             local.LocalOptions{HistoryBackend: pf.get("backend"), RunsDir: pf.get("runs-dir"), LockfilePath: pf.get("lockfile"), RemoteCacheURL: remoteURL, RemoteCacheToken: remoteToken, RemoteCacheReadOnly: remoteRO, MaxParallel: maxParallel},
		Visibility:            runui.Visibility{HideLabels: pf.boolean("redact-labels")},
		WebhookAddr:           webhookAddr,
		WebhookSecret:         secret,
		AllowUnsignedLoopback: pf.boolean("allow-unsigned-loopback"),
		MaxConcurrent:         maxConc,
		RecoverInterval:       recoverInterval,
		AutoRecoverCrashed:    pf.boolean("recover-crashed"),
		Watches:               watches,
		UIEnabled:             pf.boolean("ui"),
		UIPort:                uiPort,
	}, nil
}

func parseWatchFlags(raws []string) ([]serve.WatchRule, error) {
	if len(raws) == 0 {
		return nil, nil
	}
	out := make([]serve.WatchRule, 0, len(raws))
	for _, raw := range raws {
		idx := strings.IndexByte(raw, '=')
		if idx <= 0 || idx >= len(raw)-1 {
			return nil, fmt.Errorf("invalid --watch %q: expected PATH=WORKFLOW.eus", raw)
		}
		path := strings.TrimSpace(raw[:idx])
		wf := strings.TrimSpace(raw[idx+1:])
		if path == "" || wf == "" {
			return nil, fmt.Errorf("invalid --watch %q: expected PATH=WORKFLOW.eus", raw)
		}
		out = append(out, serve.WatchRule{Path: path, Workflow: wf})
	}
	return out, nil
}
