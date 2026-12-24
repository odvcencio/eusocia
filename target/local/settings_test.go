package local_test

import (
	"context"
	"os"
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"github.com/odvcencio/eusocia/target/local"
)

// Every "paid" step reports a cost of $0.40.
func paidRun(t *testing.T, src string, status func(call int) string) (eusocia.Receipt, int) {
	t.Helper()
	r := newCrashRig(t, src)
	calls := 0
	rec, err := local.NewExecutor(local.LocalOptions{RunID: "r", HistoryBackend: "json", KindHandlers: map[string]local.NodeHandler{
		"worker": func(context.Context, local.NodeRequest) (local.NodeResponse, error) {
			calls++
			return local.NodeResponse{Status: status(calls), CostMicros: 400_000}, nil
		},
	}}).Execute(t.Context(), r.plan, r.rt)
	if err != nil {
		t.Fatal(err)
	}
	return rec, calls
}

func TestBudgetsStopFurtherSpending(t *testing.T) {
	ok := func(int) string { return "ok" }
	fail := func(int) string { return "domain_failed" }
	for _, tc := range []struct {
		name, src string
		status    func(int) string
		want      string
		calls     int
	}{
		{"within budget", `pipeline "p" { budget = $1.00
  worker "a" { command = "x" } worker "b" { after a command = "x" } }`, ok, "ok", 2},
		{"pipeline budget", `pipeline "p" { budget = $0.50
  worker "a" { command = "x" } worker "b" { after a command = "x" } worker "c" { after b command = "x" } }`, ok, "domain_failed", 2},
		{"loop budget covers every round", `pipeline "p" {
  stage "s" { budget = $0.80
    loop "l"(max = 9) { worker "a" { command = "x" } } until false } }`, ok, "domain_failed", 2},
		{"a roomy inner budget does not lift the outer one", `pipeline "p" { budget = $0.50
  stage "s" { budget = $9.00
    worker "a" { command = "x" } worker "b" { after a command = "x" } worker "c" { after b command = "x" } } }`, ok, "domain_failed", 2},
		{"step budget limits retries", `pipeline "p" {
  worker "a" { budget = $0.50 retry 5 command = "x" } }`, fail, "domain_failed", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, calls := paidRun(t, tc.src, tc.status)
			if rec.Status != tc.want || calls != tc.calls {
				t.Fatalf("status %s after %d paid steps, want %s after %d", rec.Status, calls, tc.want, tc.calls)
			}
			if tc.want == "ok" {
				return
			}
			var msg string
			for _, s := range rec.Diagnostic.Steps {
				msg += s.Error
			}
			if !strings.Contains(msg, "budget") {
				t.Fatalf("no step explains that the budget ran out: %+v", rec.Diagnostic.Steps)
			}
		})
	}
}

// A setting that the engine cannot honor has to be an error, not a comment.
func TestSettingsTheTargetCannotHonorAreRejected(t *testing.T) {
	for _, tc := range []struct{ target, attr, want string }{
		{local.TargetID, `retry 2 backoff 1s fallback model("backup")`, "fallback"},
		{"github-actions", `retry 2 backoff 1s fallback model("backup")`, "fallback"},
		{local.TargetID, `retry 2 fallback shell("backup")`, "fallback"},
		{local.TargetID, `banana`, "banana"},
		{"github-actions", `on_interrupt = "ask"`, "on_interrupt"},
		{local.TargetID, `on_interrupt = "sometimes"`, "rerun, ask or fail"},
	} {
		_, diags, err := compile.Source("t.eus", []byte(`pipeline "p" { shell "s" { `+tc.attr+` command = "true" } }`), compile.Options{TargetName: tc.target})
		if err != nil {
			t.Fatal(err)
		}
		var msgs []string
		for _, d := range diags {
			if d.Severity == eusocia.SeverityError {
				msgs = append(msgs, d.Message)
			}
		}
		if !strings.Contains(strings.Join(msgs, "\n"), tc.want) {
			t.Errorf("%s with %s: errors %q, want one about %q", tc.target, tc.attr, msgs, tc.want)
		}
	}
}

func TestSecretsComeFromTheEnvironmentAndStayOutOfTheJournal(t *testing.T) {
	const value = "s3cr3t-value"
	t.Setenv("EUSOCIA_SECRET_DEPLOY_TOKEN", value)
	r := newCrashRig(t, `pipeline "p" {
  shell "uses" {
    env = { TOKEN = secret("deploy-token") }
    command = "test $TOKEN = s3cr3t-value && echo got $TOKEN; echo err $TOKEN >&2; env > uses.env"
  }
  exec "argv" { after uses argv = ["echo", secret("deploy-token")] }
  shell "other" { after argv command = "env > other.env" }
}`)
	r.rt.Secrets = local.EnvSecrets
	rec, err := r.run()
	wantStatus(t, rec, err, "ok")
	if got := rec.Outputs["root.p.uses.stdout"].String; got != "got ***" {
		t.Fatalf("stdout = %q, want the secret masked", got)
	}
	for _, line := range r.journalLines() {
		if strings.Contains(string(line), value) {
			t.Fatalf("the journal holds the secret: %s", line)
		}
	}
	other, err := os.ReadFile(r.ws + "/other.env")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(other), value) {
		t.Fatal("a step that never asked for the secret can read it")
	}
	if _, err := local.EnvSecrets(t.Context(), "missing"); err == nil || !strings.Contains(err.Error(), "EUSOCIA_SECRET_MISSING") {
		t.Fatalf("missing secret: %v, want an error naming the variable to set", err)
	}
}

// Resuming a failed run tries again, but it cannot start the budget over.
func TestABudgetCoversEveryResume(t *testing.T) {
	r := newCrashRig(t, `pipeline "p" { budget = $1.00
  worker "a" { command = "x" } worker "b" { after a command = "x" } }`)
	calls := 0
	opts := local.LocalOptions{RunID: "r", HistoryBackend: "json", KindHandlers: map[string]local.NodeHandler{
		"worker": func(_ context.Context, req local.NodeRequest) (local.NodeResponse, error) {
			calls++
			status := "ok"
			if strings.HasSuffix(req.InstanceID, ".b") {
				status = "domain_failed"
			}
			return local.NodeResponse{Status: status, CostMicros: 400_000}, nil
		},
	}}
	rec, err := local.NewExecutor(opts).Execute(t.Context(), r.plan, r.rt)
	wantStatus(t, rec, err, "domain_failed")
	for range 3 {
		rec, err = local.NewExecutor(opts).Resume(t.Context(), "r", r.plan, r.rt)
		wantStatus(t, rec, err, "domain_failed")
	}
	// a, b, then b once more: $1.20. The step that crosses the line finishes.
	if calls != 3 || rec.CostMicros != 1_200_000 {
		t.Fatalf("%d paid steps and a total of %d micros, want 3 and 1200000", calls, rec.CostMicros)
	}
}
