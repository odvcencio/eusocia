package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestServeCLIValidationAndFlags(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := run([]string{"serve", "--help"}, &out, &errBuf); code != exitOK {
		t.Fatalf("serve --help failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "serve [") {
		t.Fatalf("expected serve in usage text: %s", out.String())
	}

	errBuf.Reset()
	if code := run([]string{"serve", "--webhook-addr", "127.0.0.1:0"}, &out, &errBuf); code != exitUsage {
		t.Fatalf("expected usage error without webhook secret, got %d (%s)", code, errBuf.String())
	}

	errBuf.Reset()
	if code := run([]string{"serve", "--watch", "missing-equals"}, &out, &errBuf); code != exitUsage {
		t.Fatalf("expected usage error on bad --watch flag, got %d (%s)", code, errBuf.String())
	}

	t.Setenv("EUSOCIA_WEBHOOK_SECRET", "env-secret")
	dir := t.TempDir()
	pf, err := parseFlags([]string{
		"--dir", dir,
		"--webhook-addr", "127.0.0.1:8080",
		"--max-concurrent", "8",
		"--recover-interval", "2s",
		"--watch", "orders.csv=partitions.eus",
		"--ui",
		"--ui-port", "9090",
	}, []flagSpec{
		{name: "dir", hasValue: true},
		{name: "webhook-addr", hasValue: true},
		{name: "webhook-secret", hasValue: true},
		{name: "allow-unsigned-loopback"},
		{name: "max-concurrent", hasValue: true},
		{name: "recover-interval", hasValue: true},
		{name: "recover-crashed"},
		{name: "watch", hasValue: true},
		{name: "ui"},
		{name: "ui-port", hasValue: true},
		{name: "redact-labels"},
	})
	if err != nil {
		t.Fatal(err)
	}
	opts, err := buildServeOptions(pf)
	if err != nil {
		t.Fatal(err)
	}
	if opts.WebhookSecret != "env-secret" || opts.MaxConcurrent != 8 || opts.RecoverInterval != 2*time.Second || opts.UIPort != 9090 || !opts.UIEnabled {
		t.Fatalf("unexpected parsed serve options: %+v", opts)
	}
	if len(opts.Watches) != 1 || opts.Watches[0].Path != "orders.csv" || opts.Watches[0].Workflow != "partitions.eus" {
		t.Fatalf("unexpected watch rules: %+v", opts.Watches)
	}
}
