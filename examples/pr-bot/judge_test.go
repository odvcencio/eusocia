package main

import (
	"strings"
	"testing"
)

var policy = Converge{StopAt: "nit", MaxRounds: 3, MaxAttempts: 2, LateSeverity: "P0", MaxNits: 2}

const source = "package x\n\nfunc A() {\n\tone()\n\ttwo()\n\tthree()\n}\n"

func facts(since ...int) evidence {
	all := map[int]bool{}
	for n := 1; n <= 7; n++ {
		all[n] = true
	}
	ev := evidence{diff: map[string]map[int]bool{"a.go": all}, canEdit: true,
		rules: map[string]string{"AGENTS.md": "- Name things\n  after what they do.", "sub/AGENTS.md": "Only for the sub folder."},
		lines: func(f string) []string {
			if f != "a.go" && f != "other.go" {
				return nil
			}
			return strings.Split(source, "\n")
		}}
	if since != nil {
		changed := map[int]bool{}
		for _, n := range since {
			changed[n] = true
		}
		ev.since = map[string]map[int]bool{"a.go": changed}
	}
	return ev
}

func claim(sev Severity, line int, quote string) Finding {
	f := Finding{Severity: sev, File: "a.go", Line: line, Quote: quote, Title: string(sev) + " " + quote}
	if sev == "nit" {
		f.RuleFile, f.Rule = "AGENTS.md", "Name things after what they do."
	}
	return f
}

func TestJudgeAdmission(t *testing.T) {
	elsewhere := claim("P1", 4, "one()")
	elsewhere.File = "other.go"
	taste, foreign := claim("nit", 4, "one()"), claim("nit", 4, "one()")
	taste.Rule = "I would have written this differently."
	foreign.RuleFile, foreign.Rule = "sub/AGENTS.md", "Only for the sub folder."
	for _, tc := range []struct {
		name    string
		led     Ledger
		ev      evidence
		in      Finding
		status  string
		outcome string
	}{
		{"a real P0 is open", Ledger{}, facts(), claim("P0", 4, "one()"), "open", "continue"},
		{"a nit backed by the guidance is open and does not block", Ledger{}, facts(), claim("nit", 4, "one()"), "open", "converged"},
		{"a nit without a written rule is dropped", Ledger{}, facts(), taste, "dropped", "converged"},
		{"a nit from another folder's guidance is dropped", Ledger{}, facts(), foreign, "dropped", "converged"},
		{"an invented quote is dropped", Ledger{}, facts(), claim("P0", 4, "nothere()"), "dropped", "converged"},
		{"an empty quote is dropped", Ledger{}, facts(), claim("P0", 4, " "), "dropped", "converged"},
		{"a file outside the change is dropped", Ledger{}, facts(), elsewhere, "dropped", "converged"},
		{"a late P1 is noted, not blocking", Ledger{Round: 1}, facts(6), claim("P1", 4, "one()"), "noted", "converged"},
		{"a late nit is dropped", Ledger{Round: 1}, facts(6), claim("nit", 4, "one()"), "dropped", "converged"},
		{"a late P0 still gets fixed", Ledger{Round: 1}, facts(6), claim("P0", 4, "one()"), "open", "continue"},
		{"a P1 on a changed line gets fixed", Ledger{Round: 1}, facts(4), claim("P1", 4, "one()"), "open", "continue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			led, outcome := judge(policy, tc.led, ReviewReport{Findings: []Finding{tc.in}}, tc.ev)
			got := "missing"
			if len(led.Dropped) == 1 {
				got = led.Dropped[0].Status
			} else if n := len(led.Findings); n > len(tc.led.Findings) {
				got = led.Findings[n-1].Status
			}
			if got != tc.status || outcome != tc.outcome {
				t.Errorf("got %s and %s, want %s and %s", got, outcome, tc.status, tc.outcome)
			}
		})
	}
}

// Bugs crowd together. An earlier version merged findings by location and lost
// two or three real P0s in every review.
func TestTwoBugsOnOneLineAreTwoFindings(t *testing.T) {
	a, b := claim("P0", 4, "one()"), claim("P0", 4, "one()")
	a.ID, a.Title, b.ID, b.Title = "C1", "the error is ignored", "C2", "the key repeats"
	led, _ := judge(policy, Ledger{}, ReviewReport{Findings: []Finding{a, b}}, facts())
	if len(led.status("open")) != 2 {
		t.Errorf("open = %+v, dropped = %+v", led.status("open"), led.Dropped)
	}
}

func TestRulings(t *testing.T) {
	named := func(id string, sev Severity) Finding {
		f := claim(sev, 4, "one()")
		f.ID = id
		return f
	}
	rep := ReviewReport{
		Findings: []Finding{named("C1", "P1"), named("C2", "P0"), named("C3", "P0"), named("C4", "P2"), named("C5", "P0"), named("C6", "P1"), named("C7", "P0")},
		Rulings: []Ruling{
			{ID: "C1", Verdict: "real", Severity: "P1"},
			{ID: "C2", Verdict: "duplicate", Of: "C1", Severity: "P0"}, // raises C1
			{ID: "C3", Verdict: "wrong", Reason: "line 9 checks it"},
			{ID: "C4", Verdict: "real", Severity: "P0"}, // the ruling sets the severity
			{ID: "C5", Verdict: "duplicate", Of: "C3"},  // of a refuted claim, so it stands
			{ID: "C6", Verdict: "duplicate", Of: "C6"},  // of itself, so it stands
			{ID: "C8", Verdict: "duplicate", Of: "F1"},  // of something fixed, so it is a regression
			{ID: "C9", Verdict: "duplicate", Of: "F2"},  // of something a person declined
		}} // C7 has no ruling, so it stands
	rep.Findings = append(rep.Findings, named("C8", "P0"), named("C9", "P0"))
	kept, dropped := rep.ruled(Ledger{Findings: []Finding{{ID: "F1", Status: "resolved"}, {ID: "F2", Status: "declined"}}})
	got := ""
	for _, f := range kept {
		got += f.ID + string(f.Severity) + " "
	}
	if got != "C1P0 C4P0 C5P0 C6P1 C7P0 C8P0 " || len(dropped) != 3 || !strings.Contains(dropped[1].Why, "line 9") {
		t.Errorf("kept %s, dropped %+v", got, dropped)
	}
}

func TestRemoteClaimsAreListedButNeverBlock(t *testing.T) {
	for _, tc := range []struct {
		sev     Severity
		status  string
		outcome string
	}{{"P1", "noted", "converged"}, {"P2", "noted", "converged"}, {"P0", "open", "continue"}} {
		f := claim(tc.sev, 4, "one()")
		f.ID = "C1"
		rep := ReviewReport{Findings: []Finding{f}, Rulings: []Ruling{{ID: "C1", Verdict: "remote", Severity: tc.sev, Reason: "only a seeded store has it"}}}
		led, outcome := judge(policy, Ledger{}, rep, facts())
		if got := led.Findings[0]; got.Status != tc.status || outcome != tc.outcome || (tc.status == "noted") != strings.Contains(got.noted(), "seeded store") {
			t.Errorf("%s: %+v, %s", tc.sev, got, outcome)
		}
	}
}

// "fix" inside one thread is not a yes to everything else in the change.
func TestAFirstReviewDuringAFixAsksBeforeTouchingTheRest(t *testing.T) {
	for _, tc := range []struct {
		sev      Severity
		own      bool
		accepted bool
		outcome  string
	}{{"P1", false, false, "converged"}, {"P1", true, true, "continue"}, {"P0", false, true, "continue"}} {
		ev := facts()
		ev.asked = true
		ev.own = map[string]map[int]bool{"a.go": {4: tc.own}}
		led, outcome := judge(policy, Ledger{}, ReviewReport{Findings: []Finding{claim(tc.sev, 4, "one()")}}, ev)
		if f := led.Findings[0]; f.Status != "open" || f.Accepted != tc.accepted || outcome != tc.outcome {
			t.Errorf("%s, own line %v: %+v, %s", tc.sev, tc.own, f, outcome)
		}
	}
}

func TestDecide(t *testing.T) {
	fresh := func() Ledger {
		return Ledger{Findings: []Finding{{ID: "F1", Severity: "P0", Status: "open"}, {ID: "F2", Severity: "P1", Status: "open"},
			{ID: "F3", Severity: "nit", Status: "open"}, {ID: "F4", Severity: "P0", Status: "declined"}, {ID: "F5", Severity: "P0", Status: "resolved"}}}
	}
	for _, tc := range []struct{ say, accepted, declined string }{
		{"fix", "F1 F2 F3", "F4"},
		{"please fix all", "F1 F2 F3", "F4"},
		{"can you please fix", "F1 F2 F3", "F4"},
		{"fix P0", "F1", "F4"},
		{"fix F1, F3 and F4", "F1 F3 F4", ""},
		{"fix F1; decline F2: callers check, see F1", "F1", "F2 F4"},
		{"fix F1 F2\n@paybot decline F3: house style", "F1 F2", "F3 F4"},
		{"decline F1 F2: on purpose", "", "F1 F2 F4"},
		{"decline F1: not now; fix later", "", "F1 F4"},
		{"decline F1: not now\nfix it next week", "", "F1 F4"},
		{"fix F5", "", "F4"},
		{"fix F1: the way F2 does it", "F1", "F4"},
		{"fix P0: keep the total; decline F2: fine as is", "F1", "F2 F4"},
	} {
		var ev Event
		command(&ev, tc.say, false)
		led := fresh()
		if err := led.decide(ev); err != nil {
			t.Fatal(err)
		}
		ids := func(fs []Finding) (s []string) {
			for _, f := range fs {
				s = append(s, f.ID)
			}
			return s
		}
		acc := strings.Join(ids(led.with(func(f Finding) bool { return f.Accepted })), " ")
		if dec := strings.Join(ids(led.status("declined")), " "); acc != tc.accepted || dec != tc.declined {
			t.Errorf("%q accepted %q and declined %q (%+v)", tc.say, acc, dec, ev)
		}
	}
	var ev Event
	command(&ev, "fix F9", false)
	if led := fresh(); led.decide(ev) == nil {
		t.Error("accepted a finding that does not exist")
	}
}

func TestANoteReachesTheImplementer(t *testing.T) {
	var ev Event
	command(&ev, "fix P0: keep the total; fix F2 F3: never send a negative part, see F1; decline F4: no", false)
	if ev.Request != "" || len(ev.Notes) != 3 || ev.Notes["F3"] != "never send a negative part, see F1" {
		t.Fatalf("event = %+v", ev)
	}
	ev.Actor = "dana"
	r := &Run{Event: ev, PR: &PullRequest{Number: 7}, Ledger: Ledger{Findings: []Finding{
		{ID: "F1", Severity: "P0", Status: "open"}, {ID: "F2", Severity: "P0", Status: "open"}, {ID: "F4", Severity: "P1", Status: "open"}}}}
	if err := r.Ledger.decide(ev); err == nil {
		t.Fatal("accepted a finding that does not exist")
	}
	r.Ledger.Findings = append(r.Ledger.Findings, Finding{ID: "F3", Severity: "P1", Status: "open"})
	if err := r.Ledger.decide(ev); err != nil {
		t.Fatal(err)
	}
	if _, err := doTriage(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"F1": "dana said about it, which goes before the suggestion above: keep the total", "F2": "never send", "F3": "never send"}
	if len(r.Plan.Steps) != len(want) {
		t.Errorf("steps = %+v", r.Plan.Steps)
	}
	for _, s := range r.Plan.Steps {
		if !strings.Contains(s.What, want[s.ID]) {
			t.Errorf("%s: %q", s.ID, s.What)
		}
	}
}

// A person picked F1 only. The bot fixes that, plus what it broke itself, and
// leaves the rest for them.
func TestJudgeWorksOnWhatWasPicked(t *testing.T) {
	led := Ledger{NextID: 2, SHA: "x", Findings: []Finding{
		{ID: "F1", Severity: "P0", File: "a.go", Status: "open", Accepted: true}, {ID: "F2", Severity: "P1", File: "a.go", Status: "open"}}}
	led, outcome := judge(policy, led, ReviewReport{Prior: []Prior{{ID: "F1", Status: "resolved"}}, Findings: []Finding{claim("P1", 5, "two()")}}, facts(5))
	if outcome != "continue" || len(led.todo(policy)) != 1 || led.todo(policy)[0].ID != "F3" {
		t.Fatalf("%s, todo %+v", outcome, led.todo(policy))
	}
	if led, outcome = judge(policy, led, ReviewReport{Prior: []Prior{{ID: "F3", Status: "resolved"}}}, facts(5)); outcome != "converged" || len(led.blocking(policy)) != 1 {
		t.Errorf("%s, blocking %+v", outcome, led.blocking(policy))
	}
}

func TestJudgeCorrectsLine(t *testing.T) {
	led, _ := judge(policy, Ledger{}, ReviewReport{Findings: []Finding{claim("P1", 1, "  three()")}}, facts())
	if got := led.Findings[0].Line; got != 6 {
		t.Errorf("line = %d, want 6", got)
	}
}

func TestJudgeCapsNits(t *testing.T) {
	rep := ReviewReport{Findings: []Finding{claim("nit", 1, "package x"), claim("nit", 4, "one()"), claim("nit", 7, "}")}}
	led, outcome := judge(policy, Ledger{}, rep, facts())
	if len(led.status("open")) != 2 || len(led.Dropped) != 1 || outcome != "converged" {
		t.Errorf("open %d, dropped %d, %s", len(led.status("open")), len(led.Dropped), outcome)
	}
}

// A reviewer that never lets go must still not keep the loop alive.
func TestJudgeAlwaysStops(t *testing.T) {
	for _, tc := range []struct {
		name string
		rep  func(round int) ReviewReport
		want int
	}{
		{"the same finding never gets fixed", func(round int) ReviewReport {
			if round > 1 {
				return ReviewReport{}
			}
			return ReviewReport{Findings: []Finding{claim("P0", 4, "one()")}}
		}, 3},
		{"every round finds a new P0", func(round int) ReviewReport {
			q := []string{"package x", "one()", "three()", "}"}[round-1]
			return ReviewReport{Prior: []Prior{{ID: "F1", Status: "resolved"}, {ID: "F2", Status: "resolved"}}, Findings: []Finding{claim("P0", 1, q)}}
		}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			led, outcome := Ledger{}, "continue"
			for outcome == "continue" {
				led, outcome = judge(policy, led, tc.rep(led.Round+1), facts(1, 2, 3, 4, 5, 6, 7))
			}
			if outcome != "escalate" || led.Round != tc.want {
				t.Errorf("%s after %d rounds, want escalate after %d", outcome, led.Round, tc.want)
			}
		})
	}
}

func TestJudgeFailingChecks(t *testing.T) {
	ev := facts()
	ev.verify = VerifyResult{Ran: true, Output: "FAIL"}
	led, outcome := judge(policy, Ledger{}, ReviewReport{}, ev)
	if outcome != "continue" || led.status("open")[0].Severity != "P0" {
		t.Fatalf("failing checks gave %s", outcome)
	}
	// The reviewer cannot talk the tests away.
	led, outcome = judge(policy, led, ReviewReport{Prior: []Prior{{ID: "F1", Status: "resolved"}}}, ev)
	if outcome != "continue" {
		t.Fatalf("the reviewer closed a failing check: %s", outcome)
	}
	ev.verify = VerifyResult{Ran: true, OK: true}
	if _, outcome = judge(policy, led, ReviewReport{}, ev); outcome != "converged" {
		t.Errorf("passing checks gave %s", outcome)
	}
}

func TestJudgeReviewRouteReportsOnce(t *testing.T) {
	ev := facts()
	ev.canEdit = false
	if _, outcome := judge(policy, Ledger{}, ReviewReport{Findings: []Finding{claim("P1", 4, "one()")}}, ev); outcome != "reported" {
		t.Errorf("outcome = %s", outcome)
	}
}

func TestDiffLines(t *testing.T) {
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,3 +1,3 @@ func\n one\n-two\n+++ two\n three\ndiff --git a/gone b/gone\n--- a/gone\n+++ /dev/null\n@@ -1 +0,0 @@\n-x\n"
	got := diffLines(diff)
	if len(got) != 1 || len(got["a.go"]) != 3 || got["a.go"][1] || !got["a.go"][2] || got["a.go"][3] {
		t.Errorf("diffLines = %v", got)
	}
}

// "Still open" has to say how, and both the fixer and the person get to read it.
func TestStillOpenSaysWhy(t *testing.T) {
	led := Ledger{Findings: []Finding{{ID: "F1", Severity: "P0", File: "a.go", Line: 5, Status: "open", Accepted: true}, {ID: "F2", Severity: "P0", File: "a.go", Line: 5, Status: "open", Accepted: true}}}
	led, outcome := judge(policy, led, ReviewReport{Prior: []Prior{{ID: "F1", Reason: "GET still pays", Status: "open"}, {ID: "F2", Reason: "line 9 stops it", Status: "resolved"}}}, facts(5))
	if outcome != "continue" || led.find("F1").Still != "GET still pays" || led.find("F2").Status != "resolved" || led.find("F2").Still != "" {
		t.Fatalf("%s: %+v", outcome, led.Findings)
	}
	if text := led.find("F1").text(); !strings.Contains(text, "Still there after my fix: GET still pays") {
		t.Errorf("a person does not see why: %s", text)
	}
	if got := unbiased(led.Findings); got[0].Still != "" || led.find("F1").Still == "" {
		t.Error("the next reader sees the last ruling, or the ledger lost it")
	}
}
