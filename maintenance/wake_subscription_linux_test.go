//go:build linux

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/journal"
)

func TestProcessSubscriptionLinkWaitsForExactSuccessfulNode(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)

	store, err := journal.NewStore(filepath.Join(root, ".eusocia", "runs"))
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
	target, err := store.CreateRun(journal.RunMeta{
		RunID:      "target",
		PipelineID: "target",
		SourcePath: "target.eus",
	})
	if err != nil {
		t.Fatal(err)
	}

	const (
		waitNode   = "root.subscribe"
		sourceNode = "root.build.prepare"
	)
	signal := journal.SubscriptionKey(source.RunID(), sourceNode)
	if err := target.RecordNodeWaiting(waitNode, "subscribe", "", signal, ""); err != nil {
		t.Fatal(err)
	}

	targetState := target.State()
	if err := journal.RegisterSubscription(store, targetState, source.RunID(), sourceNode, ""); err != nil {
		t.Fatal(err)
	}

	marker := filepath.Join(root, "resumed")
	t.Setenv("EUSOCIA_TEST_MARKER", marker)
	installStatefulFakeEusocia(t, filepath.Join(root, ".eusocia", "runs"), target.RunID(), waitNode)
	links, err := filepath.Glob(".eusocia/maintenance/watch/links/*.json")
	if err != nil || len(links) != 1 {
		t.Fatalf("links=%v err=%v", links, err)
	}
	assertNotResumed := func() {
		t.Helper()
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("target resumed before the subscribed node succeeded; marker stat error = %v", err)
		}
	}
	assertNoLegacySignals := func() {
		t.Helper()
		events, err := store.ReadEvents(target.RunID())
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range events {
			if event.Kind == journal.EventSignalReceived {
				t.Fatal("subscription delivery must not record or consume a legacy signal")
			}
		}
	}

	ctx := context.Background()
	if err := processLinks(ctx); err != nil {
		t.Fatal(err)
	}
	assertNotResumed()
	assertNoLegacySignals()

	if err := source.RecordNodeCompleted("root.build.other", "ok", nil, eusocia.StepDiagnostic{}, 0); err != nil {
		t.Fatal(err)
	}
	if err := processLinks(ctx); err != nil {
		t.Fatal(err)
	}
	assertNotResumed()
	assertNoLegacySignals()

	if err := source.RecordNodeCompleted(sourceNode, "ok", nil, eusocia.StepDiagnostic{}, 0); err != nil {
		t.Fatal(err)
	}
	ready, err := journal.SubscriptionReady(store, source.RunID(), sourceNode)
	if err != nil {
		t.Fatal(err)
	}
	if !ready {
		t.Fatal("exact successful node should be ready while its source run is still active")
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
	assertNoLegacySignals()
	assertLinkDelivered(t, links[0])
}

func installStatefulFakeEusocia(t *testing.T, runsRoot, targetRun, targetNode string) {
	t.Helper()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(binDir, "eusocia")
	script := "#!/bin/sh\nprintf x >> \"$EUSOCIA_TEST_MARKER\"\nexec \"$EUSOCIA_TEST_BINARY\" -test.run='^TestStatefulFakeEusociaResume$'\n"
	if err := os.WriteFile(fake, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("EUSOCIA_TEST_BINARY", exe)
	t.Setenv("EUSOCIA_TEST_RUNS_ROOT", runsRoot)
	t.Setenv("EUSOCIA_TEST_TARGET_RUN", targetRun)
	t.Setenv("EUSOCIA_TEST_TARGET_NODE", targetNode)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestStatefulFakeEusociaResume(t *testing.T) {
	runsRoot := os.Getenv("EUSOCIA_TEST_RUNS_ROOT")
	if runsRoot == "" {
		return
	}

	store, err := journal.NewStore(runsRoot)
	if err != nil {
		t.Fatal(err)
	}
	run, _, err := store.OpenRun(os.Getenv("EUSOCIA_TEST_TARGET_RUN"))
	if err != nil {
		t.Fatal(err)
	}
	if err := run.RecordRunResumed(); err != nil {
		t.Fatal(err)
	}
	if err := run.RecordNodeCompleted(
		os.Getenv("EUSOCIA_TEST_TARGET_NODE"),
		"ok",
		nil,
		eusocia.StepDiagnostic{},
		0,
	); err != nil {
		t.Fatal(err)
	}
	if err := run.RecordRunCompleted("ok", 0); err != nil {
		t.Fatal(err)
	}
}

func assertLinkDelivered(t *testing.T, path string) {
	t.Helper()

	if _, err := os.Stat(path + ".done"); err != nil {
		t.Fatalf("expected delivered link %q: %v", path+".done", err)
	}
	if _, err := os.Stat(path + ".failed"); !os.IsNotExist(err) {
		t.Fatalf("link must not be marked failed; stat error = %v", err)
	}
}
