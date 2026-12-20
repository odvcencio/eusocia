//go:build linux

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func useHookTempDir(t *testing.T) {
	t.Helper()

	t.Chdir(t.TempDir())
}

func writeTestHookConfig(t *testing.T, cfg hookConfig) string {
	t.Helper()

	if err := os.MkdirAll(wakeDir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(wakeDir, "hooks.json")
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSubmitHookAcceptsAndQueuesEvent(t *testing.T) {
	useHookTempDir(t)
	writeTestHookConfig(t, hookConfig{
		Sources: map[string]string{"partner:v1": "wake"},
	})

	const source, id, body = "partner:v1", "item.1_2-3", "inert hook evidence"
	if err := submitHook(source, id, strings.NewReader(body)); err != nil {
		t.Fatalf("submitHook: %v", err)
	}

	key := digest([]byte(source + "\x00" + id))
	events, err := pendingHooks()
	if err != nil {
		t.Fatalf("pendingHooks: %v", err)
	}
	event, ok := events[key]
	if !ok {
		t.Fatalf("queued event %q not found", key)
	}
	if event.Source != source || event.ID != id || event.Route != "wake" {
		t.Fatalf("unexpected event metadata: %+v", event)
	}
	if event.Body != body || event.Status != "pending" {
		t.Fatalf("unexpected queued event: %+v", event)
	}
	if event.Received.IsZero() {
		t.Fatal("queued event has no received time")
	}

	var notify string
	err = readJSON(filepath.Join(wakeDir, "hooks.notify"), &notify)
	if err != nil {
		t.Fatalf("read notification: %v", err)
	}
	if notify != key {
		t.Fatalf("notification = %q, want %q", notify, key)
	}
}

func TestSubmitHookValidatesInput(t *testing.T) {
	useHookTempDir(t)
	writeTestHookConfig(t, hookConfig{
		Sources: map[string]string{"trusted": "astra"},
	})

	tests := []struct {
		name   string
		source string
		id     string
		input  string
	}{
		{name: "empty id", source: "trusted", id: "", input: "body"},
		{name: "unsafe id", source: "trusted", id: "../item", input: "body"},
		{name: "whitespace id", source: "trusted", id: "bad id", input: "body"},
		{name: "non-ascii id", source: "trusted", id: "café", input: "body"},
		{name: "unknown source", source: "unapproved", id: "item-1", input: "body"},
		{name: "invalid UTF-8", source: "trusted", id: "item-2", input: string([]byte{0xff})},
		{name: "oversized input", source: "trusted", id: "item-3", input: strings.Repeat("x", 4097)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := submitHook(tt.source, tt.id, strings.NewReader(tt.input)); err == nil {
				t.Fatal("submitHook succeeded for invalid input")
			}
		})
	}
}

func TestReadHooksRejectsInvalidConfiguration(t *testing.T) {
	tests := []struct {
		name string
		cfg  hookConfig
	}{
		{name: "unsupported route", cfg: hookConfig{Sources: map[string]string{"trusted": "shell"}}},
		{name: "unsafe source", cfg: hookConfig{Sources: map[string]string{"bad/source": "wake"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			useHookTempDir(t)
			writeTestHookConfig(t, tt.cfg)
			if _, err := readHooks(); err == nil {
				t.Fatal("readHooks succeeded for invalid configuration")
			}
		})
	}
}

func TestMissingHookConfigDisablesSubmission(t *testing.T) {
	useHookTempDir(t)

	cfg, err := readHooks()
	if err != nil {
		t.Fatalf("readHooks for missing config: %v", err)
	}
	if len(cfg.Sources) != 0 || cfg.GitHub {
		t.Fatalf("missing config did not disable hooks: %+v", cfg)
	}
	if err := submitHook("unconfigured", "item-1", strings.NewReader("body")); err == nil {
		t.Fatal("submitHook succeeded without an approved source")
	}
}

func TestSubmitHookDeduplicatesConcurrentCallsDurably(t *testing.T) {
	useHookTempDir(t)
	writeTestHookConfig(t, hookConfig{
		Sources: map[string]string{"trusted": "wake"},
	})

	const (
		source  = "trusted"
		id      = "concurrent-item"
		body    = "same event body"
		callers = 32
	)
	errs := make(chan error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- submitHook(source, id, strings.NewReader(body))
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent submitHook: %v", err)
		}
	}

	entries, err := os.ReadDir(filepath.Join(wakeDir, "hooks"))
	if err != nil {
		t.Fatalf("read hooks directory: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("persisted %d events, want exactly one", len(entries))
	}

	key := digest([]byte(source + "\x00" + id))
	events, err := pendingHooks()
	if err != nil {
		t.Fatalf("pendingHooks: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("pendingHooks returned %d events, want one", len(events))
	}
	event, ok := events[key]
	if !ok {
		t.Fatalf("durable event %q not found", key)
	}
	if event.Body != body || event.Status != "pending" {
		t.Fatalf("unexpected durable event: %+v", event)
	}
	info, err := os.Stat(filepath.Join(wakeDir, "hooks", key+".json"))
	if err != nil {
		t.Fatalf("stat durable event: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("event permissions = %04o, want 0600", info.Mode().Perm())
	}
}

func TestReadHooksRequiresPrivateConfiguration(t *testing.T) {
	useHookTempDir(t)
	path := writeTestHookConfig(t, hookConfig{
		Sources: map[string]string{"trusted": "wake"},
	})

	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readHooks(); err == nil {
		t.Fatal("readHooks accepted a non-private configuration file")
	}
}

func TestReconcileWakeOnlyHookDispatchesOnce(t *testing.T) {
	reconcile, markerCount := setupWake(t)
	writeTestHookConfig(t, hookConfig{
		Sources: map[string]string{"partner:v1": "wake"},
	})

	now := time.Now()
	reconcile(now)
	if got := markerCount(); got != 1 {
		t.Fatalf("initial reconciliation wake count = %d, want 1", got)
	}

	const source, id, body = "partner:v1", "item-1", "inert hook evidence"
	if err := submitHook(source, id, strings.NewReader(body)); err != nil {
		t.Fatalf("submitHook: %v", err)
	}
	reconcile(now.Add(time.Second))
	if got := markerCount(); got != 2 {
		t.Fatalf("wake-only hook dispatch count = %d, want 2", got)
	}

	if err := submitHook(source, id, strings.NewReader(body)); err != nil {
		t.Fatalf("submit duplicate hook: %v", err)
	}
	reconcile(now.Add(2 * time.Second))
	if got := markerCount(); got != 2 {
		t.Fatalf("duplicate receipt wake count = %d, want 2", got)
	}

	// Reconcile again to verify the completed hook is not redispatched after restart.
	reconcile(now.Add(3 * time.Second))
	if got := markerCount(); got != 2 {
		t.Fatalf("restart wake count = %d, want 2", got)
	}
}
