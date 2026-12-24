package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/odvcencio/eusocia/target/local"
)

// engineContext is the context for a command that executes runs. On Ctrl-C or
// SIGTERM the engine stops its steps and leaves its runs resumable. A second
// signal ends the process at once.
func engineContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(context.Background())
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-signals:
			signal.Stop(signals)
			cancel(local.ErrInterrupted)
		case <-ctx.Done():
		}
	}()
	return ctx, func() {
		signal.Stop(signals)
		cancel(local.ErrInterrupted)
	}
}

func explainInterruption(stderr io.Writer, runID string, err error) {
	if runID != "" && errors.Is(err, local.ErrInterrupted) {
		fmt.Fprintf(stderr, "To continue: eusocia resume %s\nTo end it:   eusocia stop %s\n", runID, runID)
	}
}
