//go:build linux

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func setupHookPlanner(t *testing.T) (string, string) {
	t.Helper()

	passDir := filepath.Join(t.TempDir(), "pass")
	if err := os.MkdirAll(filepath.Join(passDir, "maintenance"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(passDir)

	for _, recipe := range []string{"recon.eus", "designer.eus"} {
		if err := os.WriteFile(filepath.Join(passDir, "maintenance", recipe), []byte("# dummy recipe\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	binDir := filepath.Join(passDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	tillerScript := `#!/bin/sh
count=
while [ "$#" -gt 0 ]; do
	if [ "$1" = "--count" ]; then
		shift
		count="$1"
	fi
	shift
done
case "$count" in
	2) response="$TILLER_TWO" ;;
	1) response="$TILLER_ONE" ;;
	*) exit 2 ;;
esac
[ -n "$response" ] || exit 2
printf '%s\n' "$response"
`
	if err := os.WriteFile(filepath.Join(binDir, "tiller"), []byte(tillerScript), 0o755); err != nil {
		t.Fatal(err)
	}

	unexpected := filepath.Join(passDir, "unexpected-buckley-call")
	t.Setenv("HOOK_UNEXPECTED_CALL", unexpected)
	buckleyScript := `#!/bin/sh
original="$*"
brief=
stage=
while [ "$#" -gt 0 ]; do
	if [ "$1" = "--param" ]; then
		shift
		case "$1" in
			brief=*) brief=${1#brief=} ;;
		esac
	fi
	case "$1" in
		*maintenance/recon.eus*) stage=recon ;;
		*maintenance/designer.eus*) stage=planner ;;
	esac
	shift
done
[ -n "$brief" ] || exit 92
case "$brief" in
	\{*) exit 93 ;;
esac
case "$brief" in
 *"bounded observation about recovery"*) ;;
 *) exit 94 ;;
esac
case "$original" in
	*"maintenance/designer.eus"*) response="$BUCKLEY_DESIGNER" ;;
	*"maintenance/recon.eus"*) response="$BUCKLEY_SCOUT" ;;
	*) printf '%s\n' "$*" >> "$HOOK_UNEXPECTED_CALL"; exit 91 ;;
esac
[ -n "$response" ] || exit 2
printf '%s\n' "$response"
`
	if err := os.WriteFile(filepath.Join(binDir, "buckley"), []byte(buckleyScript), 0o755); err != nil {
		t.Fatal(err)
	}

	marshal := func(v any) string {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	routeJSON := func(count int) string {
		return marshal(plannerRoute{
			Count: count, Role: "worker", Profile: "execution", Tier: "execute",
			Rule: "AllowDispatch", Policy: strings.Repeat("a", 64),
			Brief: plannerBriefBytes, Turns: 60, Minutes: 45,
		})
	}
	makeWorker := func(id, workerModel, answer string) map[string]any {
		w := buckleyWorker(id, workerModel, "completed", "")
		w["answer"] = answer
		return w
	}

	quote := "bounded observation about recovery"
	mapleObservation := "Scout maple found the recovery cursor is not persisted between batches."
	pineObservation := "Scout pine found retries can replay tenant writes after interruption."
	scoutResponse := buckleyReceipt(true,
		makeWorker("maple", model, findingAnswer(t, quote, mapleObservation)),
		makeWorker("pine", model, findingAnswer(t, quote, pineObservation)))
	designerResponse := buckleyReceipt(true, makeWorker("oak", "openai/gpt-6.3-astra", marshal(map[string]string{
		"problem": "Recovery state is lost between tenant batches.",
		"change":  "Persist a recovery cursor before each batch is applied.",
		"proof":   "A retry resumes from the saved cursor without replaying writes.",
	})))

	t.Setenv("TILLER_TWO", routeJSON(2))
	t.Setenv("TILLER_ONE", routeJSON(1))
	t.Setenv("BUCKLEY_SCOUT", string(scoutResponse))
	t.Setenv("BUCKLEY_DESIGNER", string(designerResponse))
	t.Setenv("SCOUT_MAPLE_OBSERVATION", mapleObservation)
	t.Setenv("SCOUT_PINE_OBSERVATION", pineObservation)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	return wakeDir, unexpected
}

func configureHookSource(t *testing.T, source, route string) {
	t.Helper()
	if err := os.MkdirAll(wakeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(hookConfig{Sources: map[string]string{source: route}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wakeDir, "hooks.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readSubmittedHook(t *testing.T, source, id string) hookEvent {
	t.Helper()
	key := digest([]byte(source + "\x00" + id))
	raw, err := os.ReadFile(filepath.Join(wakeDir, "hooks", key+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var event hookEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatal(err)
	}
	return event
}

func TestReconcileHooksTriagesOnceWithoutImplementers(t *testing.T) {
	maintenanceDir, unexpected := setupHookPlanner(t)
	configureHookSource(t, "triage-source", "astra")

	body := "A bounded observation about recovery behavior that should remain inert evidence."
	if err := submitHook("triage-source", "event-1", strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	if _, err := reconcileHooks(context.Background(), now); err != nil {
		t.Fatal(err)
	}

	event := readSubmittedHook(t, "triage-source", "event-1")
	if event.Status != "done" {
		t.Fatalf("hook status = %q, want done", event.Status)
	}
	if event.Body != body {
		t.Fatalf("hook body = %q, want bounded evidence unchanged", event.Body)
	}

	ledgerAfterTriage, err := loadLedger(maintenanceDir, now)
	if err != nil {
		t.Fatal(err)
	}
	if ledgerAfterTriage.DesignRequests != 3 {
		t.Fatal("triage did not exercise the fake planner pipeline")
	}

	if _, err := reconcileHooks(context.Background(), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	ledgerAfterRetry, err := loadLedger(maintenanceDir, now)
	if err != nil {
		t.Fatal(err)
	}
	if ledgerAfterRetry.Requests != ledgerAfterTriage.Requests ||
		ledgerAfterRetry.DesignRequests != ledgerAfterTriage.DesignRequests {
		t.Fatalf("retry charged again: requests %d -> %d, design requests %d -> %d",
			ledgerAfterTriage.Requests, ledgerAfterRetry.Requests,
			ledgerAfterTriage.DesignRequests, ledgerAfterRetry.DesignRequests)
	}
	if _, err := os.Stat(unexpected); !os.IsNotExist(err) {
		t.Fatalf("unexpected implementer or other Buckley invocation: stat error = %v", err)
	}
}

func TestReconcileHooksDefersWhenBudgetIsExhausted(t *testing.T) {
	maintenanceDir, unexpected := setupHookPlanner(t)
	configureHookSource(t, "triage-source", "astra")

	now := time.Now()
	if err := os.MkdirAll(filepath.Dir(ledgerFile(maintenanceDir)), 0o700); err != nil {
		t.Fatal(err)
	}
	ledgerRaw, err := json.Marshal(map[string]any{
		"day":            now.UTC().Format(time.DateOnly),
		"requests":       1 << 30,
		"DesignRequests": 1 << 30,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ledgerFile(maintenanceDir), ledgerRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := submitHook("triage-source", "event-budget", strings.NewReader("Keep this evidence pending until the budget rolls over.")); err != nil {
		t.Fatal(err)
	}

	deferred, err := reconcileHooks(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	nextUTC := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day()+1, 0, 0, 0, 0, time.UTC)
	if !deferred.After(now) || deferred.After(nextUTC) {
		t.Fatalf("deferred deadline = %v, want a retry no later than next UTC rollover %v", deferred, nextUTC)
	}

	key := digest([]byte("triage-source\x00event-budget"))
	pending, err := pendingHooks()
	if err != nil {
		t.Fatal(err)
	}
	event, ok := pending[key]
	if !ok || event.Status != "pending" {
		t.Fatalf("budget-deferred event not retained as pending: present=%v status=%q", ok, event.Status)
	}

	ledger, err := loadLedger(maintenanceDir, now)
	if err != nil {
		t.Fatal(err)
	}
	if ledger.Requests != 1<<30 || ledger.DesignRequests != 1<<30 {
		t.Fatalf("budget deferral changed ledger: requests=%d design requests=%d", ledger.Requests, ledger.DesignRequests)
	}
	if _, err := os.Stat(unexpected); !os.IsNotExist(err) {
		t.Fatalf("budget deferral invoked an implementer or unexpected command: stat error = %v", err)
	}
}

func TestReconcileHooksRestartWithSeenLedgerMarksPendingEventUncertain(t *testing.T) {
	maintenanceDir, unexpected := setupHookPlanner(t)
	configureHookSource(t, "triage-source", "astra")

	now := time.Now()
	id := "event-restart"
	if err := submitHook("triage-source", id, strings.NewReader("Persisted evidence must not be triaged twice.")); err != nil {
		t.Fatal(err)
	}
	key := digest([]byte("triage-source\x00" + id))
	dir := filepath.Dir(ledgerFile(maintenanceDir))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ledgerRaw, err := json.Marshal(map[string]any{
		"day":            now.UTC().Format(time.DateOnly),
		"requests":       0,
		"DesignRequests": 0,
		"Seen":           map[string]bool{"hook:" + key: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ledgerFile(maintenanceDir), ledgerRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := reconcileHooks(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	event := readSubmittedHook(t, "triage-source", id)
	if event.Status != "uncertain" {
		t.Fatalf("hook status = %q, want uncertain", event.Status)
	}

	if _, err := reconcileHooks(context.Background(), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	event = readSubmittedHook(t, "triage-source", id)
	if event.Status != "uncertain" {
		t.Fatalf("hook status after restart retry = %q, want uncertain", event.Status)
	}

	ledger, err := loadLedger(maintenanceDir, now)
	if err != nil {
		t.Fatal(err)
	}
	if ledger.Requests != 0 || ledger.DesignRequests != 0 {
		t.Fatalf("seen hook was triaged again despite available quota: requests=%d design requests=%d",
			ledger.Requests, ledger.DesignRequests)
	}
	if !ledger.Seen["hook:"+key] {
		t.Fatal("ledger lost the hook's seen fingerprint")
	}
	if _, err := os.Stat(unexpected); !os.IsNotExist(err) {
		t.Fatalf("seen hook invoked an unexpected command: stat error = %v", err)
	}
}
