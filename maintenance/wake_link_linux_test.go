//go:build linux

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/odvcencio/eusocia/journal"
)

func TestProcessLinksDeliversAfterSourceCompletesOnce(t *testing.T) {
	t.Run("new", func(t *testing.T) { checkLink(t, false) })
	t.Run("restart after signal", func(t *testing.T) { checkLink(t, true) })
}
func checkLink(t *testing.T, restart bool) {
	root := t.TempDir()
	t.Chdir(root)

	runsDir := filepath.Join(root, ".eusocia", "runs")
	store, err := journal.NewStore(runsDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("target.eus", []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}

	source, err := store.CreateRun(journal.RunMeta{RunID: "source", PipelineID: "source"})
	if err != nil {
		t.Fatal(err)
	}
	target, err := store.CreateRun(journal.RunMeta{RunID: "target", PipelineID: "target", SourcePath: "target.eus"})
	if err != nil {
		t.Fatal(err)
	}

	const signal = "source-finished"
	if err := target.RecordNodeWaiting("pause", "pause", "waiting for source", signal, ""); err != nil {
		t.Fatal(err)
	}
	if err := registerLink(source.RunID(), target.RunID(), signal); err != nil {
		t.Fatal(err)
	}

	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "resumed")
	fakeEusocia := filepath.Join(binDir, "eusocia")
	if err := os.WriteFile(fakeEusocia, []byte("#!/bin/sh\nprintf x >> \"$EUSOCIA_TEST_MARKER\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EUSOCIA_TEST_MARKER", marker)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx := context.Background()
	if err := processLinks(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("running source signaled target; marker stat error = %v", err)
	}

	if err := source.RecordRunCompleted("ok", 0); err != nil {
		t.Fatal(err)
	}
	if restart {
		if _, err := store.RecordSignal(target.RunID(), signal, source.RunID()); err != nil {
			t.Fatal(err)
		}
	}
	if err := processLinks(ctx); err != nil {
		t.Fatal(err)
	}
	if err := processLinks(ctx); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "x" {
		t.Fatalf("target resumed %d times; want exactly once", len(got))
	}
	events, err := store.ReadEvents(target.RunID())
	if err != nil {
		t.Fatal(err)
	}
	signalReceived := 0
	for _, event := range events {
		if event.Kind == journal.EventSignalReceived {
			signalReceived++
		}
	}
	if signalReceived != 1 {
		t.Fatalf("got %d signal_received events; want exactly one", signalReceived)
	}
}
