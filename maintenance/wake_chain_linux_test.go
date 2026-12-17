//go:build linux

package main

import (
	"context"
	"os"

	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestAdvanceWakeAndProcessLinksIntegration(t *testing.T) {
	cli := os.Getenv("EUSOCIA_TEST_CLI")
	if cli == "" {
		t.Skip("EUSOCIA_TEST_CLI is unset")
	}
	if !filepath.IsAbs(cli) {
		t.Fatalf("EUSOCIA_TEST_CLI must be absolute, got %q", cli)
	}
	info, err := os.Stat(cli)
	if err != nil {
		t.Fatalf("stat EUSOCIA_TEST_CLI: %v", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		t.Fatalf("EUSOCIA_TEST_CLI is not an executable regular file: %q", cli)
	}

	// Copy the checked-in recipes before changing out of the maintenance package.
	sandbox := t.TempDir()
	maintenanceDir := filepath.Join(sandbox, "maintenance")
	if err := os.MkdirAll(maintenanceDir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"reeve-pass.eus", "reeve-sync.eus"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read maintenance/%s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(maintenanceDir, name), data, 0600); err != nil {
			t.Fatalf("copy maintenance/%s: %v", name, err)
		}
	}

	binDir := filepath.Join(sandbox, "bin")
	if err := os.MkdirAll(binDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cli, filepath.Join(binDir, "eusocia")); err != nil {
		t.Fatalf("link real Eusocia CLI into test PATH: %v", err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "local-heavy"), []byte(`#!/bin/sh
set -eu
case "$*" in
  *sync-buckley*) printf '%s\n' invoke-sync >> "$EUSOCIA_TEST_EVENTS" ;;
  *)              printf '%s\n' invoke-pass >> "$EUSOCIA_TEST_EVENTS" ;;
esac
exec "$@"
`), 0700); err != nil {
		t.Fatal(err)
	}

	distDir := filepath.Join(sandbox, "dist")
	if err := os.MkdirAll(distDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(distDir, "maintain"), []byte(`#!/bin/sh
set -eu
if [ "${1-}" = sync-buckley ]; then
  printf '%s\n' sync >> "$EUSOCIA_TEST_EVENTS"
  exit 0
fi
registered=false
for link in .eusocia/maintenance/watch/links/*.json; do
  if [ -f "$link" ]; then
    registered=true
    break
  fi
done
if [ "$registered" != true ]; then
  echo "subscriber link was not registered before pass started" >&2
  exit 41
fi
printf '%s\n' pass >> "$EUSOCIA_TEST_EVENTS"
`), 0700); err != nil {
		t.Fatal(err)
	}

	t.Chdir(sandbox)
	eventsPath := filepath.Join(sandbox, "events.log")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("EUSOCIA_TEST_EVENTS", eventsPath)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	chain := &wakeChain{}
	save := func() error {
		return durableWrite(filepath.Join(wakeDir, "test-chain.json"), chain)
	}

	readEvents := func() []string {
		t.Helper()
		data, err := os.ReadFile(eventsPath)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatalf("read event log: %v", err)
		}
		var events []string
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line != "" {
				events = append(events, line)
			}
		}
		return events
	}
	countEvent := func(events []string, want string) int {
		count := 0
		for _, event := range events {
			if event == want {
				count++
			}
		}
		return count
	}

	if done, err := advanceWake(ctx, chain, save); err != nil || done {
		t.Fatalf("initial advance done=%v err=%v", done, err)
	}
	if err := readJSON(filepath.Join(wakeDir, "test-chain.json"), &chain); err != nil {
		t.Fatal(err)
	}
	if done, err := advanceWake(ctx, chain, save); err != nil || done {
		t.Fatalf("recovered advance done=%v err=%v", done, err)
	}
	// The link worker is the sole downstream delivery mechanism. Reprocessing
	// the directory must not run the subscriber more than once.
	if err := processLinks(ctx); err != nil {
		t.Fatalf("first processLinks: %v", err)
	}
	if err := processLinks(ctx); err != nil {
		t.Fatalf("second processLinks: %v", err)
	}

	if done, err := advanceWake(ctx, chain, save); err != nil || !done {
		t.Fatalf("after delivery done=%v err=%v", done, err)
	}
	// A further reconciliation and link scan must remain idempotent.
	if err := processLinks(ctx); err != nil {
		t.Fatalf("final processLinks: %v", err)
	}
	againDone, err := advanceWake(ctx, chain, save)
	if err != nil {
		t.Fatalf("final advanceWake: %v", err)
	}
	if !againDone {
		t.Fatal("completed wake chain became incomplete")
	}

	events := readEvents()
	if want := []string{"invoke-pass", "pass", "invoke-sync", "sync"}; !reflect.DeepEqual(events, want) {
		t.Fatalf("unexpected command order or repeated execution: got %v, want %v", events, want)
	}
	if countEvent(events, "pass") != 1 || countEvent(events, "sync") != 1 {
		t.Fatalf("maintenance commands repeated: %v", events)
	}
}
