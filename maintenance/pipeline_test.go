package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPlanDesignEndToEnd(t *testing.T) {
	passDir := filepath.Join(t.TempDir(), "pass")
	if err := os.Mkdir(passDir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(passDir)

	if err := os.MkdirAll(filepath.Join(passDir, "maintenance"), 0o755); err != nil {
		t.Fatal(err)
	}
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
		count=${1-}
	fi
	shift
done
case "$count" in
	2) response=${TILLER_TWO-} ;;
	1) response=${TILLER_ONE-} ;;
	*) exit 2 ;;
esac
[ -n "$response" ] || exit 2
cat <<EOF
$response
EOF
`
	if err := os.WriteFile(filepath.Join(binDir, "tiller"), []byte(tillerScript), 0o755); err != nil {
		t.Fatal(err)
	}

	body := "The migration path must preserve existing tenant records while making recovery deterministic after interruption."
	quote := "preserve existing tenant records"
	mapleObservation := "Scout maple found the recovery cursor is not persisted between batches."
	pineObservation := "Scout pine found retries can replay tenant writes after interruption."

	marshal := func(v interface{}) string {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	routeJSON := func(count int) string {
		return marshal(plannerRoute{Count: count, Role: "worker", Profile: "execution", Tier: "execute", Rule: "AllowDispatch", Policy: strings.Repeat("a", 64), Brief: plannerBriefBytes, Turns: 60, Minutes: 45})
	}
	makeWorker := func(id, model, answer string) map[string]any {
		w := buckleyWorker(id, model, "completed", "")
		w["answer"] = answer
		return w
	}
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

	buckleyScript := `#!/bin/sh
case "$*" in
	*"maintenance/designer.eus"*)
		case "$*" in *"$SCOUT_MAPLE_OBSERVATION"*) ;; *) exit 1 ;; esac
		case "$*" in *"$SCOUT_PINE_OBSERVATION"*) ;; *) exit 1 ;; esac
		response=${BUCKLEY_DESIGNER-}
		;;
	*"maintenance/recon.eus"*)
		response=${BUCKLEY_SCOUT-}
		;;
	*) exit 2 ;;
esac
[ -n "$response" ] || exit 2
cat <<EOF
$response
EOF
`
	if err := os.WriteFile(filepath.Join(binDir, "buckley"), []byte(buckleyScript), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	g := ledgerTestGoal("g", "e")
	for _, tc := range []struct {
		name string
		want int
	}{{"no findings", 2}, {"abstain", 3}, {"implement", 5}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.want == 2 {
				t.Setenv("BUCKLEY_SCOUT", string(buckleyReceipt(true, makeWorker("maple", model, "null"), makeWorker("pine", model, "null"))))
			}
			if tc.want == 3 {
				t.Setenv("BUCKLEY_DESIGNER", string(buckleyReceipt(true, makeWorker("oak", "openai/gpt-6.3-astra", "null"))))
			}
			directive, err := planDesign(dir, g, body)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == 5 {
				if !strings.Contains(directive, "Persist a recovery cursor") {
					t.Fatalf("unexpected directive %q", directive)
				}
				if err := reserveImplementers(dir, g); err != nil {
					t.Fatal(err)
				}
			} else if directive != "" {
				t.Fatalf("expected abstention, got %q", directive)
			}
			l, err := loadLedger(dir, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if l.Requests != tc.want || l.DesignRequests != tc.want {
				t.Fatalf("got %d total, %d design, want %d each", l.Requests, l.DesignRequests, tc.want)
			}
		})
	}
}
