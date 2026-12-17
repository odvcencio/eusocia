package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"

	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/runui"
	"github.com/odvcencio/eusocia/target/local"
)

func cmdUI(args []string, stdout, stderr io.Writer) int {
	pf, err := parseFlags(args, []flagSpec{{name: "port", hasValue: true}, {name: "redact-labels"}})
	if err != nil {
		return usageError(stderr, "ui", err)
	}
	if pf.helpRequested() {
		printUsage(stdout)
		return exitOK
	}
	file, code, ok := singleFile("ui", pf, stderr)
	if !ok {
		return code
	}
	var port int
	if s := pf.get("port"); s != "" {
		port, err = strconv.Atoi(s)
		if err != nil || port < 0 || port > 65535 {
			return usageError(stderr, "ui", fmt.Errorf("invalid port"))
		}
	}
	ir, diags, err := compile.File(file, compile.Options{TargetName: local.TargetID})
	if err != nil {
		return failError(stderr, "ui", err)
	}
	if ir == nil || eusocia.HasErrors(diags) {
		printDiagnostics(stderr, diags)
		return exitError
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	runner, err := runui.NewRunner(ctx, "local", ".", file, ir, local.LocalOptions{}, runui.Visibility{HideLabels: pf.boolean("redact-labels")})
	if err != nil {
		return failError(stderr, "ui", err)
	}
	if err = runui.Listen(ctx, runner, port, stdout); err != nil {
		return failError(stderr, "ui", err)
	}
	return exitOK
}
