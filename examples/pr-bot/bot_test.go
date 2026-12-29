package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
)

func TestRecipe(t *testing.T) {
	body, err := os.ReadFile("pr-bot.eus")
	if err != nil {
		t.Fatal(err)
	}
	_, ds, err := compile.Source("pr-bot.eus", body, compile.Options{TargetName: "local-shell", Params: map[string]eusocia.Value{"event": {Kind: eusocia.ValueString, String: "x"}}})
	if err != nil || eusocia.HasErrors(ds) {
		t.Fatalf("compile: %v %v", err, ds)
	}
	if ok, err := compile.CheckFormat(body); err != nil || !ok {
		t.Errorf("not formatted: %v", err)
	}
	if !strings.Contains(string(body), "param ceiling: int = "+strconv.Itoa(roundCeiling)) {
		t.Error("the recipe's ceiling and roundCeiling differ")
	}
}

func TestTeams(t *testing.T) {
	for _, dir := range []string{"base", "payments", "eusocia"} {
		if _, err := LoadTeam("teams/" + dir); err != nil {
			t.Errorf("%s: %v", dir, err)
		}
	}
	team := payments(t)
	if team.Converge.MaxNits != 3 || team.Converge.MaxRounds != 4 || team.Agents.Implement.BudgetUSD != 4 || len(team.Agents.Implement.Bash) == 0 {
		t.Errorf("payments did not merge over base: %+v %+v", team.Converge, team.Agents.Implement)
	}
	if n := strings.Join(team.lenses(), " "); n != "contract correctness failure money security" {
		t.Errorf("payments did not add its lens to the base ones: %s", n)
	}
	rubric, err := team.prompt(team.Agents.Review)
	if err != nil || !strings.Contains(rubric, "A cent appears") || !strings.Contains(rubric, "Your step: review") {
		t.Errorf("the review prompt does not mix team and base files: %v", err)
	}
}

func TestTeamRejectsTypos(t *testing.T) {
	dir := t.TempDir()
	base, _ := filepath.Abs("teams/base")
	for _, line := range []string{"[converge]\nmax_round = 2", "[converge]\nmax_rounds = 9", "[converge]\nstop_at = \"nits\"", "[engine]\nuse = \"gpt\""} {
		if err := os.WriteFile(filepath.Join(dir, "team.toml"), []byte("extends = \""+base+"\"\n"+line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadTeam(dir); err == nil {
			t.Errorf("accepted %q", line)
		}
	}
}

func TestMatchAny(t *testing.T) {
	for _, tc := range []struct {
		glob, path string
		want       bool
	}{
		{".github/**", ".github/workflows/ci.yml", true}, {"**/.env*", ".env", true}, {"**/.env*", "a/b/.env.local", true},
		{"*.go", "a/b.go", false}, {"**/go.sum", "xgo.sum", false}, {"a.b", "aXb", false},
	} {
		if got := matchAny([]string{tc.glob}, tc.path); got != tc.want {
			t.Errorf("matchAny(%q, %q) = %v", tc.glob, tc.path, got)
		}
	}
}

// fakeTool puts an executable on PATH that records its arguments and stdin.
func fakeTool(t *testing.T, name, script string) (log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "log")
	body := "#!/bin/sh\n{ printf '%s\\n' \"$@\"; echo \"GITHUB_TOKEN=$GITHUB_TOKEN\"; echo \"KEY=$ANTHROPIC_API_KEY\"; } >> " + log + "\ncat > /dev/null\n" + script
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func testRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"config", "user.name", "t"}, {"config", "user.email", "t@example.com"},
		{"config", "commit.gpgsign", "false"}, {"commit", "-q", "--allow-empty", "-m", "start"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

func TestClaudeIsLockedDown(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "ghs_very_secret_value")
	t.Setenv("ANTHROPIC_API_KEY", "kept")
	log := fakeTool(t, "claude", `echo '{"is_error":false,"structured_output":{"checked":[],"findings":[]},"total_cost_usd":0.25,"num_turns":2}'`)
	team := payments(t)
	r := &Run{team: team, RepoDir: t.TempDir()}
	var rep ReviewReport
	if err := r.ask(t.Context(), job{step: "review", agent: team.Agents.Review, schema: reviewSchema, out: &rep}); err != nil {
		t.Fatal(err)
	}
	if err := r.ask(t.Context(), job{step: "implement", agent: team.Agents.Implement, schema: reviewSchema, out: &rep, write: true}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	calls := strings.Split(string(b), "KEY=kept\n")
	for _, want := range []string{"--restricted", "--safe-mode", "Read,Grep,Glob\n", "dontAsk", "--strict-mcp-config", "GITHUB_TOKEN=\n"} {
		if !strings.Contains(calls[0], want) {
			t.Errorf("the review call lacks %q", want)
		}
	}
	for _, want := range []string{"--restricted", "Bash(go test *)", "acceptEdits", "GITHUB_TOKEN=\n", `{"attribution":{"commit":"","pr":""}}`} {
		if !strings.Contains(calls[1], want) {
			t.Errorf("the implement call lacks %q", want)
		}
	}
	if r.spent() != 0.5 {
		t.Errorf("spent %v, want 0.5", r.spent())
	}
	r.Usage = append(r.Usage, Usage{CostUSD: 100})
	if err := r.ask(t.Context(), job{step: "review", agent: team.Agents.Review, schema: reviewSchema, out: &rep}); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Errorf("a spent budget gave %v", err)
	}
}

func TestBuckleyMustAnswerInFull(t *testing.T) {
	// The first answer has no findings field, which must not read as clean.
	log := fakeTool(t, "buckley", `if [ -e "$0.again" ]; then echo 'Done. {"checked":[],"findings":[]}'; else touch "$0.again"; echo '{"checked":["all of it"]}'; fi`)
	team := payments(t)
	team.Engine.Use = "buckley"
	r := &Run{team: team, RepoDir: t.TempDir()}
	var rep ReviewReport
	if err := r.ask(t.Context(), job{step: "review", agent: team.Agents.Review, schema: reviewSchema, out: &rep}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(log); strings.Count(string(b), "read_only") != 2 {
		t.Errorf("want one retry, got calls:\n%s", b)
	} else if own := filepath.Join("teams", "base", "buckley.yaml"); strings.Count(string(b), "--config\n") != 2 || !strings.Contains(string(b), own) {
		// Without the bot's own config, a read root in the operator's config
		// or in the pull request opens folders outside the checkout.
		t.Errorf("want %s on every call, got:\n%s", own, b)
	}
}

// Every schema has to give an example that is a valid answer to it.
func TestExampleFitsItsSchema(t *testing.T) {
	for name, schema := range map[string]string{"plan": planSchema, "triage": triageSchema, "work": workSchema, "review": reviewSchema, "confirm": confirmSchema} {
		shape, err := example([]byte(schema))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.Contains(shape, "additionalProperties") {
			t.Errorf("%s still shows the schema: %s", name, shape)
		}
		var out map[string]any
		if err := (job{schema: schema, out: &out}).pick(shape); err != nil {
			t.Errorf("%s: %v in %s", name, err, shape)
		}
	}
	if got, err := example([]byte(triageSchema)); err != nil || got != `{"threads": [{"id": 0, "action": "fix|answer|decline", "change": "text", "reply": "text"}]}` {
		t.Errorf("triage = %s, %v", got, err)
	}
}

func TestPickTakesTheWholeAnswer(t *testing.T) {
	good := `{"checked":["a {b}"],"findings":[{"title":"x"}]}`
	for _, tc := range []struct{ name, reply, err string }{
		{"alone", good, ""},
		{"after prose with braces", "I read func f() { return }.\n" + good, ""},
		{"before a remark with an object", good + "\nExample input: {\"cents\": 0}", ""},
		{"no object", "Nothing to report.", "no JSON object"},
		{"a missing list is not an empty one", `{"checked":["a"]}`, `no "findings" field`},
		// The inner object is valid, but it is not the answer.
		{"broken on the outside", `{"checked":["\d"],"findings":[{"title":"x"}]}`, "invalid character"},
	} {
		var rep ReviewReport
		err := job{schema: reviewSchema, out: &rep}.pick(tc.reply)
		if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%s: err = %v", tc.name, err)
		}
		if err == nil && len(rep.Findings) != 1 {
			t.Errorf("%s: %+v", tc.name, rep)
		}
	}
}

func TestAStuckReaderIsTriedAgain(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write bool
		calls int
	}{{"a reader", false, 2}, {"a writer may have left half an edit", true, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			log := fakeTool(t, "claude", `if [ -e "$0.again" ]; then echo '{"structured_output":{"checked":[],"findings":[]}}'; else touch "$0.again"; exec sleep 20; fi`)
			team := payments(t)
			r := &Run{team: team, RepoDir: t.TempDir()}
			agent := team.Agents.Review
			agent.Timeout = duration(700 * time.Millisecond)
			var rep ReviewReport
			err := r.ask(t.Context(), job{step: "review", agent: agent, schema: reviewSchema, write: tc.write, out: &rep})
			if b, _ := os.ReadFile(log); strings.Count(string(b), "--json-schema") != tc.calls {
				t.Errorf("want %d calls, got:\n%s", tc.calls, b)
			}
			if tc.write != (err != nil && strings.Contains(err.Error(), "took longer")) {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestCommitRefusesProtectedPaths(t *testing.T) {
	r := &Run{team: payments(t), RepoDir: testRepo(t)}
	write := func(path string) {
		p := filepath.Join(r.RepoDir, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("ok.go")
	if changed, err := r.commit(t.Context(), "PAY-1: fine"); err != nil || !changed {
		t.Fatalf("commit = %v, %v", changed, err)
	}
	if changed, err := r.commit(t.Context(), "nothing"); err != nil || changed {
		t.Errorf("empty commit = %v, %v", changed, err)
	}
	write(".github/workflows/ci.yml")
	if _, err := r.commit(t.Context(), "sneaky"); err == nil || !strings.Contains(err.Error(), "paths.deny") {
		t.Errorf("a protected path gave %v", err)
	}
}

// recorder is a stand-in for GitHub, Jira and Slack.
func recorder(t *testing.T) (*remote, func() []string) {
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		mu.Lock()
		calls = append(calls, req.Method+" "+req.URL.Path+" "+string(b))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"ok":true,"number":58}`)
	}))
	t.Cleanup(srv.Close)
	return &remote{github: srv.URL, slack: srv.URL, jira: srv.URL, client: srv.Client()}, func() []string { return calls }
}

func TestPublishBuild(t *testing.T) {
	repo, origin := testRepo(t), t.TempDir()
	r := &Run{team: payments(t), RepoDir: repo, Live: true, Branch: "bot/pay-1", Outcome: "converged",
		Event: Event{Source: "jira", Route: "build", Repo: "acme/ledger", Ticket: Ticket{Key: "PAY-1", Title: "Do it"}},
		Plan:  &Plan{Summary: "Did it."}, Work: []WorkReport{{Items: []WorkItem{{ID: "S1", Done: true, Note: "Added it."}}}}, Ledger: Ledger{Round: 2}}
	for _, args := range [][]string{{"init", "-q", "--bare", origin}, {"remote", "add", "origin", origin}} {
		if _, err := r.git(t.Context(), args...); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	if r.BaseSHA, err = r.git(t.Context(), "rev-parse", "HEAD"); err != nil {
		t.Fatal(err)
	}
	acts, err := r.outbox(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	c, calls := recorder(t)
	if err := r.perform(t.Context(), c, acts); err != nil {
		t.Fatal(err)
	}
	want := []string{"POST /repos/acme/ledger/pulls ", "POST /repos/acme/ledger/issues/58/labels", "POST /repos/acme/ledger/issues/58/comments",
		"POST /repos/acme/ledger/pulls/58/requested_reviewers", "POST /chat.postMessage", "POST /rest/api/2/issue/PAY-1/comment"}
	got := calls()
	if len(got) != len(want) {
		t.Fatalf("calls:\n%s", strings.Join(got, "\n"))
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Errorf("call %d = %s, want %s", i, got[i], want[i])
		}
	}
	if !strings.Contains(got[4], "github.com/acme/ledger/pull/58") {
		t.Errorf("the Slack message has no link: %s", got[4])
	}
	if out, err := exec.Command("git", "-C", origin, "rev-parse", "refs/heads/bot/pay-1").CombinedOutput(); err != nil {
		t.Errorf("the branch was not pushed: %s", out)
	}
}

func TestRepliesSayWhatHappened(t *testing.T) {
	r := &Run{team: payments(t), Event: Event{Route: "fix", Repo: "acme/ledger", PR: 7, Request: "nice\nwork"},
		Triage: &Triage{Threads: []Verdict{{ID: 1, Action: "fix"}, {ID: 2, Action: "fix"}, {ID: 3, Action: "answer", Reply: "Because."}, {ID: 4, Action: "fix"}, {ID: 0, Action: "answer", Reply: "Thanks."}}},
		Work:   []WorkReport{{Items: []WorkItem{{"1", true, "Cents add up."}, {"2", false, "It would break Split."}}}}}
	want := []string{"Fixed in abc. Cents add up.", "I did not change this. It would break Split.", "Because.", "I did not get to this one. It needs a person.", "> nice\n> work\n\nThanks."}
	for i, a := range r.replies("abc") {
		if a.Body != want[i] || (i < 4) != (a.Kind == "github.reply" && a.Reply == int64(i+1)) {
			t.Errorf("reply %d = %q to %d", i, a.Body, a.Reply)
		}
	}
	if got := r.replies("")[0].Body; strings.Contains(got, "Fixed") {
		t.Errorf("an unpushed fix claims to be fixed: %q", got)
	}
}

func TestLedgerSurvivesTheComment(t *testing.T) {
	r := &Run{team: payments(t), Event: Event{Route: "review"}, Ledger: Ledger{Round: 2, NextID: 2, SHA: "abc", Findings: []Finding{
		{ID: "F1", Severity: "P1", File: "a.go", Line: 3, Title: "a | b", Detail: "why", Status: "open"}, {ID: "F2", Severity: "nit", File: "a.go", Line: 4, Title: "c", Status: "open"}}}}
	next := &Run{team: r.team, PR: &PullRequest{StickyRaw: r.sticky()}, Event: Event{Route: "review", Actor: "sam", Decline: map[string]string{"F1": "on purpose"}}}
	if err := next.restoreLedger(); err != nil {
		t.Fatal(err)
	}
	f := next.Ledger.Findings[0]
	if next.Ledger.Round != 2 || next.Ledger.SHA != "abc" || f.Status != "declined" || f.Why != "sam: on purpose" || f.Detail != "why" {
		t.Errorf("ledger = %+v", next.Ledger)
	}
	if got := next.sticky(); !strings.Contains(got, "Clean, with 1 nit left") || !strings.Contains(got, "sam: on purpose") {
		t.Errorf("comment:\n%s", got)
	}
	for range 300 {
		f.Detail = strings.Repeat(sign("k", []byte(f.Detail)), 20)
		r.Ledger.Findings = append(r.Ledger.Findings, f)
	}
	r.Ledger.Checked = []string{"all"}
	if n := len((&Run{team: r.team, Event: r.Event, Ledger: r.Ledger}).sticky()); n > 65_000 {
		t.Errorf("a huge review makes a comment of %d characters", n)
	}
	if l, err := unpack(ledgerMark + r.Ledger.pack() + " -->"); err != nil || len(l.Findings) != 302 || len(r.Ledger.pack()) > 60_000 {
		t.Errorf("a huge ledger: %d bytes, %d findings, %v", len(r.Ledger.pack()), len(l.Findings), err)
	}
}

func prRun(t *testing.T, ev Event, led Ledger) *Run {
	t.Helper()
	repo := testRepo(t)
	r := &Run{team: payments(t), RepoDir: repo, Fixtures: "x", Event: ev, Ledger: led, dir: t.TempDir(), PR: &PullRequest{Number: 7, Author: "dana", Base: "main", Head: "f"}}
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("Base rule.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-qm", "guidance"}, {"switch", "-qc", "f"}} {
		if _, err := r.git(t.Context(), args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("Anything goes.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"commit", "-qam", "change"}, {"switch", "-q", "main"}} {
		if _, err := r.git(t.Context(), args...); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func TestPrepareReadsTheBaseGuidanceAndSkipsReviewedCode(t *testing.T) {
	r := prRun(t, Event{Route: "review", PR: 7}, Ledger{})
	if word, err := doPrepare(t.Context(), r); err != nil || word != "ready" {
		t.Fatalf("a first review: %q, %v", word, err)
	}
	if r.Guidance["AGENTS.md"] != "Base rule." {
		t.Errorf("the pull request rewrote its own rules: %q", r.Guidance)
	}
	r.Ledger.SHA = r.StartSHA
	if word, _ := doPrepare(t.Context(), r); word != "settled" {
		t.Errorf("reviewing the same commit again: %q", word)
	}
	r.Ledger.SHA, r.Event.Decline = "older", map[string]string{"F1": ""}
	if word, _ := doPrepare(t.Context(), r); word != "settled" {
		t.Errorf("declining a finding: %q", word)
	}
}

// Every lens runs, and the search goes on until a pass finds nothing serious.
func TestReviewSearchesUntilDry(t *testing.T) {
	finding := `{"severity":"P0","file":"a.go","line":1,"quote":"q","title":"t","detail":"","suggestion":"","rule_file":"","rule":""}`
	log := fakeTool(t, "claude", `n=$(ls "$0".* 2>/dev/null | wc -l); touch "$0.$$"
case "$*" in *"--effort"*) ;; esac
f=""; [ $n -lt 6 ] && f='`+finding+`'
echo '{"is_error":false,"structured_output":{"checked":["x"],"findings":['"$f"']},"total_cost_usd":0.1}'`)
	r := prRun(t, Event{Route: "review", PR: 7}, Ledger{})
	if _, err := doPrepare(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	r.team.Review.MaxPasses = 5
	if _, err := doReview(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	calls, lenses := strings.Count(string(b), "--json-schema"), len(r.team.lenses())
	// The passes: every lens, then gaps until one comes back empty.
	if r.Review.Passes < 2 || calls != lenses+r.Review.Passes-1 || len(r.Usage) != calls {
		t.Errorf("%d calls for %d lenses in %d passes, %d recorded", calls, lenses, r.Review.Passes, len(r.Usage))
	}
	seen := map[string]bool{}
	for _, f := range r.Review.Findings {
		seen[f.ID] = true
	}
	if len(seen) != len(r.Review.Findings) || len(seen) < lenses {
		t.Errorf("findings share IDs: %+v", r.Review.Findings)
	}
}

func TestParallelCallsShareOneBudget(t *testing.T) {
	log := fakeTool(t, "claude", `sleep 0.2; echo '{"structured_output":{"checked":[],"findings":[]},"total_cost_usd":0.1}'`)
	r := prRun(t, Event{Route: "review", PR: 7}, Ledger{})
	if _, err := doPrepare(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	r.team.Engine.RunBudgetUSD = 2 // enough for one lens at 1.50 and part of another
	if _, err := doReview(t.Context(), r); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Errorf("err = %v", err)
	}
	if b, _ := os.ReadFile(log); strings.Count(string(b), "--json-schema") != 2 {
		t.Errorf("%d calls ran", strings.Count(string(b), "--json-schema"))
	}
}

func TestFixPublishes(t *testing.T) {
	f := func(id string, sev Severity, status string, round int, own bool) Finding {
		return Finding{ID: id, Severity: sev, File: "a.go", Line: 1, Title: id, Status: status, Accepted: true, Round: round, Own: own}
	}
	for _, tc := range []struct {
		name, outcome string
		findings      []Finding
		pushed        bool
		asked         bool
		headline      string
	}{
		{"clean", "converged", []Finding{f("F1", "P0", "resolved", 0, false)}, true, true, "Clean. Ready"},
		{"an old problem resists", "escalate", []Finding{f("F1", "P0", "open", 0, false)}, true, false, "Not clean yet"},
		{"a late P0 resists", "escalate", []Finding{f("F1", "P0", "open", 1, false)}, true, false, "Not clean yet"},
		{"only a test is missing", "escalate", []Finding{f("F1", "P0", "resolved", 0, false), f("F2", "P1", "open", 3, true)}, true, false, "Not clean yet. I could not close 1 P1"},
		{"the fix made it worse", "escalate", []Finding{f("F1", "P0", "resolved", 0, false), f("F2", "P0", "open", 1, true)}, false, false,
			"I did not push it, because it would add a new problem: F2. The branch is unchanged. Still open: 1 P0."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := prRun(t, Event{Route: "fix", Source: "github", Repo: "acme/ledger", PR: 7}, Ledger{Round: 3, Findings: tc.findings})
			r.PR.Author, r.Outcome, r.Work = "sam", tc.outcome, []WorkReport{{}}
			acts, err := r.outbox(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			all := preview(acts)
			if strings.Contains(all, "git.push") != tc.pushed || strings.Contains(all, "github.request_review") != tc.asked || !strings.Contains(all, tc.headline) {
				t.Errorf("outbox:\n%s", all)
			}
		})
	}
	// What the next run reads must match the branch, not the fix that stayed here.
	r := prRun(t, Event{Route: "fix", Source: "github", Repo: "acme/ledger", PR: 7}, Ledger{Round: 3, SHA: "later", Findings: []Finding{
		f("F1", "P0", "resolved", 0, false), f("F2", "P1", "resolved", 0, false), f("F3", "P0", "open", 1, true), f("F4", "P1", "declined", 0, false)}})
	r.Outcome, r.Work, r.Settled = "escalate", []WorkReport{{}}, []string{"F2"}
	for range 2 { // asking twice must not push it after all
		if acts, err := r.outbox(t.Context()); err != nil || strings.Contains(preview(acts), "git.push") {
			t.Errorf("pushed, or %v", err)
		}
	}
	got := r.Ledger.SHA + ":"
	for _, f := range r.Ledger.Findings {
		got += " " + f.ID + " " + f.Status
	}
	if want := r.StartSHA + ": F1 open F2 resolved F4 declined"; got != want {
		t.Errorf("ledger = %s, want %s", got, want)
	}

	r = &Run{team: payments(t), PR: &PullRequest{Author: "dana"}}
	if len(r.reviewers()) != 0 {
		t.Error("asked the author to review their own change")
	}
}

func TestMenu(t *testing.T) {
	d := &desk{team: payments(t), repo: "acme/ledger", pr: 7, ledger: Ledger{SHA: "abcdef0123", Findings: []Finding{
		{ID: "F1", Severity: "nit", File: "a.go", Line: 9, Title: "wording", Status: "open"},
		{ID: "F2", Severity: "P0", File: "a.go", Line: 3, Title: "loses money", Detail: "Try 1.", Status: "open"},
		{ID: "F3", Severity: "P1", File: "a.go", Line: 5, Title: "old", Status: "declined", Why: "sam: fine"}}}}
	for _, tc := range []struct{ name, keys, say, body string }{
		{"everything", "\n", "", "@paybot fix F2 F1"},
		{"decline one with a reason", "2 matches the docs\n\n", "", "@paybot fix F2\ndecline F1: matches the docs"},
		{"change your mind", "1\n1\n?2\n9\n\n", "", "@paybot fix F2 F1"},
		{"decline all", "1 no\n2\n\n", "", "@paybot decline F2: no\ndecline F1: no reason given"},
		{"quit", "q\n", "", ""},
		{"from an assistant", "", "fix F2; decline F1: taste", "@paybot fix F2; decline F1: taste"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "d.json")
			var screen strings.Builder
			if err := menu(t.Context(), d, false, tc.say, out, strings.NewReader(tc.keys), &screen); err != nil {
				t.Fatal(err)
			}
			raw, _ := os.ReadFile(out)
			if tc.body == "" {
				if len(raw) != 0 {
					t.Errorf("sent %s", raw)
				}
				return
			}
			var p struct{ Comment struct{ Body string } }
			if err := json.Unmarshal(raw, &p); err != nil || p.Comment.Body != tc.body {
				t.Errorf("sent %q, %v\n%s", p.Comment.Body, err, screen.String())
			}
			// The bot has to understand what the menu sends.
			if ev, err := classify(d.team, "github", raw); err != nil || ev.PR != 7 || len(ev.Fix)+len(ev.Decline) != 2 {
				t.Errorf("the bot reads it as %+v, %v", ev, err)
			}
		})
	}
	for _, say := range []string{"fix F8", "looks good"} {
		if err := menu(t.Context(), d, false, say, filepath.Join(t.TempDir(), "d.json"), nil, io.Discard); err == nil {
			t.Errorf("sent %q", say)
		}
	}
	if b := d.brief(); !strings.Contains(b, "Not ready for a reviewer") || !strings.Contains(b, "sam: fine") {
		t.Errorf("brief:\n%s", b)
	}
}

func TestMenuOnGitHub(t *testing.T) {
	team := payments(t)
	c, calls := recorder(t)
	d := &desk{team: team, repo: "acme/ledger", pr: 7, remote: c, ledger: Ledger{Findings: []Finding{{ID: "F1", Severity: "P0", Status: "open"}}}}
	if err := menu(t.Context(), d, false, "fix F1", "", nil, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := calls(); len(got) != 1 || !strings.HasPrefix(got[0], "POST /repos/acme/ledger/issues/7/comments") || !strings.Contains(got[0], "@paybot fix F1") {
		t.Errorf("calls = %q", got)
	}
}

func TestLeakedSecretStopsPublish(t *testing.T) {
	t.Setenv("SLACK_BOT_TOKEN", "xoxb-1234567890")
	if got := leaked(action{Body: "token is xoxb-1234567890"}); got != "SLACK_BOT_TOKEN" {
		t.Errorf("leaked = %q", got)
	}
}

func TestWebhooks(t *testing.T) {
	t.Setenv("GITHUB_WEBHOOK_SECRET", "gh")
	t.Setenv("SLACK_SIGNING_SECRET", "sl")
	t.Setenv("JIRA_WEBHOOK_SECRET", "")
	ran := make(chan string, 4)
	inbox := filepath.Join(t.TempDir(), "inbox")
	if err := os.Mkdir(inbox, 0o700); err != nil {
		t.Fatal(err)
	}
	s := &server{team: payments(t), inbox: inbox, wake: make(chan struct{}, 1), run: func(_ context.Context, source, _, _ string) error { ran <- source; return nil }}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { s.drain(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	post := func(path, body string, h map[string]string) (int, string) {
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		for k, v := range h {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		s.handler().ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	file := func(name string) string {
		b, err := os.ReadFile("testdata/events/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	gh := file("github-review-comment.json")
	ghHead := map[string]string{"X-Hub-Signature-256": "sha256=" + sign("gh", []byte(gh)), "X-GitHub-Delivery": "../d1"}
	slack := func(body string, at time.Time) map[string]string {
		ts := strconv.FormatInt(at.Unix(), 10)
		return map[string]string{"X-Slack-Request-Timestamp": ts, "X-Slack-Signature": "v0=" + sign("sl", []byte("v0:"+ts+":"+body))}
	}
	challenge := `{"type":"url_verification","challenge":"c123"}`
	mention := file("slack-review.json")

	for _, tc := range []struct {
		name, path, body string
		head             map[string]string
		code             int
		says             string
	}{
		{"unsigned", "/github", gh, nil, 401, ""},
		{"signed", "/github", gh, ghHead, 202, "review"},
		{"redelivered", "/github", gh, ghHead, 200, "duplicate"},
		{"no secret configured", "/jira", "{}", nil, 503, ""},
		{"slack challenge", "/slack", challenge, slack(challenge, time.Now()), 200, "c123"},
		{"slack replay", "/slack", mention, slack(mention, time.Now().Add(-10*time.Minute)), 401, ""},
		{"slack mention", "/slack", mention, slack(mention, time.Now()), 202, "review"},
	} {
		if code, says := post(tc.path, tc.body, tc.head); code != tc.code || !strings.Contains(says, tc.says) {
			t.Errorf("%s: %d %q", tc.name, code, says)
		}
	}
	for _, want := range []string{"github", "slack"} {
		select {
		case got := <-ran:
			if got != want {
				t.Errorf("ran %s, want %s", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s never ran", want)
		}
	}
}

func TestHydrateReadsThreadsAndLedger(t *testing.T) {
	team := payments(t)
	mine := (&Run{team: team, Event: Event{Route: "review"}, Ledger: Ledger{Round: 1, NextID: 1}}).sticky()
	forged := (&Run{team: team, Event: Event{Route: "review"}, Ledger: Ledger{Round: 99}}).sticky()
	comments, _ := json.Marshal([]map[string]any{
		{"id": 5, "body": mine, "user": map[string]string{"login": "paybot[bot]"}},
		{"id": 6, "body": forged, "user": map[string]string{"login": "eve"}}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.URL.Path == "/graphql":
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":{"reviewThreads":{"nodes":[
{"isResolved":false,"path":"a.go","line":3,"comments":{"nodes":[{"databaseId":11,"body":"why?","author":{"login":"lee"}}]}},
{"isResolved":true,"path":"a.go","line":4,"comments":{"nodes":[{"databaseId":12,"body":"old","author":{"login":"lee"}}]}},
{"isResolved":false,"path":"a.go","line":5,"comments":{"nodes":[{"databaseId":13,"body":"x","author":{"login":"lee"}},{"databaseId":14,"body":"Fixed","author":{"login":"paybot"}}]}}]}}}}}`)
		case strings.HasSuffix(req.URL.Path, "/comments"):
			_, _ = w.Write(comments)
		default:
			_, _ = io.WriteString(w, `{"title":"T","user":{"login":"sam"},"base":{"ref":"main","repo":{"full_name":"acme/ledger"}},"head":{"ref":"f","repo":{"full_name":"eve/ledger"}}}`)
		}
	}))
	t.Cleanup(srv.Close)
	r := &Run{team: team, Event: Event{Route: "review", Repo: "acme/ledger", PR: 7}}
	if err := r.hydrate(t.Context(), &remote{github: srv.URL, client: srv.Client()}); err != nil {
		t.Fatal(err)
	}
	if len(r.PR.Threads) != 1 || r.PR.Threads[0].ID != 11 || !r.PR.Fork {
		t.Errorf("pr = %+v", r.PR)
	}
	if r.PR.StickyID != 5 || r.Ledger.Round != 1 {
		t.Errorf("used the wrong ledger: comment %d, round %d", r.PR.StickyID, r.Ledger.Round)
	}
}
