//go:build linux

package main

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func setupFakeGitHub(t *testing.T) {
	t.Helper()

	root := t.TempDir()
	t.Chdir(root)
	fixtures := filepath.Join(root, "fixtures")
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(fixtures, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}

	hooks := filepath.Join(wakeDir, "hooks.json")
	if err := os.MkdirAll(filepath.Dir(hooks), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hooks, []byte(`{"sources":{"github":"wake"},"github":true}`), 0600); err != nil {
		t.Fatal(err)
	}

	logPath := filepath.Join(root, "gh.log")
	if err := os.WriteFile(logPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$GH_LOG"
case "$GH_MODE" in
  failure) echo "simulated gh failure" >&2; exit 1 ;;
  *) exec /bin/cat "$GH_FIXTURES/$GH_MODE.json" ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("GH_LOG", logPath)
	t.Setenv("GH_FIXTURES", fixtures)
	t.Setenv("GH_MODE", "baseline")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	writeFixture := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(fixtures, name+".json"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeFixture("baseline", `[
		{"number":1,"title":"old issue","body":"old issue body","updated_at":"2029-12-31T23:00:00Z"},
		{"number":2,"title":"old pull request","body":"old pull request body","updated_at":"2029-12-31T23:30:00Z","pull_request":{"url":"https://api.github.com/repos/odvcencio/eusocia/pulls/2"}}
	]`)
	writeFixture("updates", `[
		{"number":7,"title":"fresh issue marker","body":"fresh issue body marker","updated_at":"2030-01-01T00:10:00Z"},
		{"number":8,"title":"fresh pull request marker","body":"fresh pull request body marker","updated_at":"2030-01-01T00:11:00Z","pull_request":{"url":"https://api.github.com/repos/odvcencio/eusocia/pulls/8"}}
	]`)
}

func fakeGitHubCalls(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(os.Getenv("GH_LOG"))
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line != "" {
			calls = append(calls, line)
		}
	}
	return calls
}

func TestPollGitHubBaselinesAndImportsLaterItems(t *testing.T) {
	setupFakeGitHub(t)

	ctx := context.Background()
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

	// The initial poll may establish its baseline without making a request.
	next, err := pollGitHub(ctx, now)
	if err != nil {
		t.Fatalf("initial pollGitHub: %v", err)
	}
	events, err := pendingHooks()
	if err != nil {
		t.Fatalf("pendingHooks after baseline: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("baseline imported backlog: got %d events", len(events))
	}

	if next.Sub(now) < 5*time.Minute || len(fakeGitHubCalls(t)) != 1 {
		t.Fatal("missing baseline request or throttle")
	}
	baselineAt := now
	t.Setenv("GH_MODE", "updates")
	before := len(fakeGitHubCalls(t))
	if _, err := pollGitHub(ctx, baselineAt.Add(4*time.Minute)); err != nil {
		t.Fatalf("pollGitHub before throttle deadline: %v", err)
	}
	if got := len(fakeGitHubCalls(t)); got != before {
		t.Fatalf("pollGitHub made a request after only 4 minutes: calls %d -> %d", before, got)
	}

	if _, err := pollGitHub(ctx, baselineAt.Add(5*time.Minute)); err != nil {
		t.Fatalf("pollGitHub after throttle deadline: %v", err)
	}
	calls := fakeGitHubCalls(t)
	if len(calls) <= before {
		t.Fatalf("pollGitHub did not request updates after 5 minutes")
	}
	for _, call := range calls {
		if !strings.Contains(call, "--method GET") ||
			!strings.Contains(call, "/repos/odvcencio/eusocia/issues") {
			t.Errorf("unexpected gh request: %q", call)
		}
	}

	events, err = pendingHooks()
	if err != nil {
		t.Fatalf("pendingHooks after updates: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("got %d pending events, want issue and pull request: %#v", len(events), events)
	}
	foundIssue, foundPR := false, false
	for _, event := range events {
		if event.Source != "github" {
			t.Errorf("event source = %q, want github", event.Source)
		}
		if strings.Contains(event.Body, "fresh issue marker") {
			foundIssue = true
		}
		if strings.Contains(event.Body, "fresh pull request marker") {
			foundPR = true
		}
		if strings.Contains(event.Body, "old issue") || strings.Contains(event.Body, "old pull request") {
			t.Errorf("backlog item was imported: %q", event.Body)
		}
	}
	if !foundIssue || !foundPR {
		t.Errorf("missing fresh issue or pull request (issue=%t, pull request=%t)", foundIssue, foundPR)
	}
}

func TestPollGitHubRetriesPersistentFailures(t *testing.T) {
	setupFakeGitHub(t)
	t.Setenv("GH_MODE", "failure")

	ctx := context.Background()
	now := time.Date(2030, 2, 1, 0, 0, 0, 0, time.UTC)

	retryAt, err := pollGitHub(ctx, now)
	if err == nil || retryAt.Sub(now) < 5*time.Minute {
		t.Fatal("missing failure backoff")
	}
	firstCount := len(fakeGitHubCalls(t))
	if firstCount == 0 {
		t.Fatal("pollGitHub did not attempt the failing fake gh")
	}

	// The failed request must remain throttled, including when state is read
	// again through another pollGitHub call.
	lastRequestAt := now
	if next, err := pollGitHub(ctx, lastRequestAt.Add(4*time.Minute)); err != nil || !next.Equal(retryAt) {
		t.Fatal("failed poll did not retain retry deadline")
	}
	if got := len(fakeGitHubCalls(t)); got != firstCount {
		t.Fatalf("failed request retried before 5 minutes: calls %d -> %d", firstCount, got)
	}

	retryNow := lastRequestAt.Add(5 * time.Minute)
	if retryAt.After(retryNow) {
		retryNow = retryAt
	}
	secondRetryAt, err := pollGitHub(ctx, retryNow)
	if err == nil {
		t.Fatal("pollGitHub did not report the repeated gh failure")
	}
	secondCount := len(fakeGitHubCalls(t))
	if secondCount <= firstCount {
		t.Fatalf("pollGitHub did not retry the persistent failure: calls %d -> %d", firstCount, secondCount)
	}

	t.Setenv("GH_MODE", "updates")
	nextAttempt := retryNow.Add(5 * time.Minute)
	if secondRetryAt.After(nextAttempt) {
		nextAttempt = secondRetryAt
	}
	if _, err := pollGitHub(ctx, nextAttempt); err != nil {
		t.Fatalf("pollGitHub did not recover after persistent failures: %v", err)
	}
	if got := len(fakeGitHubCalls(t)); got <= secondCount {
		t.Fatalf("pollGitHub did not make a recovery request: calls %d -> %d", secondCount, got)
	}
}

func TestPollGitHubPaginatesTimestampTiesAndPersistsProgress(t *testing.T) {
	setupFakeGitHub(t)

	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	ctx := context.Background()
	if _, err := pollGitHub(ctx, now); err != nil {
		t.Fatalf("initial pollGitHub: %v", err)
	}

	timestamp := now.Format(time.RFC3339)
	rows := make([]string, 0, 100)
	for i := 1; i <= 100; i++ {
		rows = append(rows, `{"number":`+strconv.Itoa(i)+`,"title":"same timestamp","body":"","updated_at":"`+timestamp+`"}`)
	}
	writeFixture := func(name, content string) {
		t.Helper()
		path := filepath.Join(os.Getenv("GH_FIXTURES"), name+".json")
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatalf("write %s fixture: %v", name, err)
		}
	}
	writeFixture("tie-page1", "["+strings.Join(rows, ",")+"]")
	writeFixture("tie-page2", `[
		{"number":100,"title":"duplicate tie","body":"","updated_at":"`+timestamp+`"},
		{"number":101,"title":"final tie","body":"","updated_at":"`+timestamp+`"}
	]`)

	t.Setenv("GH_MODE", "tie-page1")
	firstPageAt := now.Add(5 * time.Minute)
	if _, err := pollGitHub(ctx, firstPageAt); err != nil {
		t.Fatalf("pollGitHub first tie page: %v", err)
	}

	statePath := wakeDir + "/github.json"
	var state githubPollState
	if err := readJSON(statePath, &state); err != nil {
		t.Fatalf("read progress after first tie page: %v", err)
	}
	if state.Page != 2 {
		t.Fatalf("page after full tie page = %d, want 2", state.Page)
	}
	if !state.Watermark.Equal(now) || !state.BatchMax.Equal(now) {
		t.Fatalf("progress after first tie page = watermark %s, batch max %s; want watermark %s and matching batch max", state.Watermark, state.BatchMax, now)
	}

	t.Setenv("GH_MODE", "tie-page2")
	finalPageAt := now.Add(10 * time.Minute)
	if _, err := pollGitHub(ctx, finalPageAt); err != nil {
		t.Fatalf("pollGitHub final tie page: %v", err)
	}

	calls := fakeGitHubCalls(t)
	if len(calls) != 3 {
		t.Fatalf("gh call count = %d, want baseline plus two tie pages: %#v", len(calls), calls)
	}
	if !strings.Contains(calls[1], "page=1") || !strings.Contains(calls[2], "page=2") {
		t.Fatalf("tie-page requests did not advance from page 1 to page 2: %#v", calls)
	}

	events, err := pendingHooks()
	if err != nil {
		t.Fatalf("pendingHooks: %v", err)
	}
	if len(events) != 101 {
		t.Fatalf("pending event count = %d, want 101 unique updates after deduplicating the repeated tie", len(events))
	}

	if err := readJSON(statePath, &state); err != nil {
		t.Fatalf("read final GitHub progress: %v", err)
	}
	if state.Page != 0 || !state.Watermark.Equal(now) || !state.BatchMax.IsZero() {
		t.Fatalf("final progress = page %d, watermark %s, batch max %s; want page 0, watermark %s, and empty batch max", state.Page, state.Watermark, state.BatchMax, now)
	}
	if !state.LastSuccess.Equal(finalPageAt) || state.Failures != 0 {
		t.Fatalf("final success progress = last success %s, failures %d; want %s and 0 failures", state.LastSuccess, state.Failures, finalPageAt)
	}
}
