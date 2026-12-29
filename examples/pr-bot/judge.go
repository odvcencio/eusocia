package main

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// evidence is what judge checks a reviewer's claims against.
type evidence struct {
	diff    map[string]map[int]bool // the whole change
	since   map[string]map[int]bool // lines changed since the last review, nil on the first
	own     map[string]map[int]bool // the lines this run wrote
	asked   bool                    // a person has not accepted what is wrong outside those lines
	lines   func(file string) []string
	rules   map[string]string // the repository's agent guidance, by path
	verify  VerifyResult
	canEdit bool // the bot is fixing this change, not only reviewing it
}

// judge decides which findings count and whether the work is finished.
//
// Models propose and rule on findings, and plain code decides. That is what
// makes the loop end: after the first review a round can close findings, open
// new ones about lines that just changed, or admit a P0 that the first review
// missed. Everything else is listed without blocking, or dropped with a reason.
func judge(c Converge, led Ledger, rep ReviewReport, ev evidence) (Ledger, string) {
	led.Round++
	led.Findings = slices.Clone(led.Findings)
	led.Checked, led.Dropped = rep.Checked, nil

	// 1. Close what was checked and found fixed. Silence keeps a finding open.
	for _, p := range rep.Prior {
		if f := led.find(p.ID); f != nil && f.Status == "open" && f.File != "" {
			f.Still = p.Reason
			if p.Status == "resolved" {
				f.Status, f.Still = "resolved", ""
			}
		}
	}

	// 2. The tests speak for themselves.
	broken := slices.IndexFunc(led.Findings, func(f Finding) bool { return f.File == "" && f.Status == "open" })
	switch {
	case ev.verify.Ran && ev.verify.OK && broken >= 0:
		led.Findings[broken].Status = "resolved"
	case ev.verify.Ran && !ev.verify.OK && broken >= 0:
		led.Findings[broken].Detail = ev.verify.Output
	case ev.verify.Ran && !ev.verify.OK:
		led.add(Finding{Severity: "P0", Title: "The team's checks fail", Detail: ev.verify.Output, Accepted: ev.canEdit})
	}

	// 3. Admit new findings, worst first so the nit cap drops the least useful.
	claims, dropped := rep.ruled(led)
	led.Dropped = dropped
	slices.SortStableFunc(claims, func(a, b Finding) int { return b.Severity.rank() - a.Severity.rank() })
	nits := 0
	for _, f := range led.Findings {
		if f.Severity == "nit" && f.Status == "open" {
			nits++
		}
	}
	for _, f := range claims {
		why := ""
		if f.Line = locate(ev.lines(f.File), f.Quote, f.Line); f.Line == 0 {
			why = "the quoted code is not in the file"
		} else if ev.diff[f.File] == nil {
			why = "the file is not part of this change"
		} else if f.Severity == "nit" && !ev.backs(f) {
			why = "no rule in the repository's guidance backs this nit"
		}
		f.Late = ev.since != nil && !ev.since[f.File][f.Line]
		if f.Severity == "nit" && why == "" {
			if nits++; f.Late {
				why = "a nit about code that was already reviewed"
			} else if nits > c.MaxNits {
				why = fmt.Sprintf("more than %d nits", c.MaxNits)
			}
		}
		if why != "" {
			f.Status, f.Why = "dropped", why
			led.Dropped = append(led.Dropped, f)
			continue
		}
		// The bot cleans up after itself without asking, and it never leaves a
		// P0 for a person to find. Anything else in reviewed code can wait.
		// So can a problem that nothing in the code leads to today: chasing those
		// adds code, and the new code brings the next ones. Never a P0, though.
		wait := (f.Late || f.Remote) && f.Severity.rank() < c.LateSeverity.rank()
		if !wait {
			f.Why = ""
		}
		f.Own = ev.own[f.File][f.Line]
		theirs := ev.asked && !f.Own && f.Severity != "P0"
		f.Accepted = ev.canEdit && !wait && !theirs && f.Severity.rank() > c.StopAt.rank()
		led.add(f)
		if wait {
			led.Findings[len(led.Findings)-1].Status = "noted"
		}
	}

	// 4. Decide.
	todo := led.todo(c)
	stuck := slices.ContainsFunc(todo, func(f Finding) bool { return f.Attempts >= c.MaxAttempts })
	switch {
	case !ev.canEdit && len(led.blocking(c)) > 0:
		return led, "reported"
	case !ev.canEdit || len(todo) == 0:
		return led, "converged"
	case stuck || led.Round >= c.MaxRounds:
		return led, "escalate"
	}
	for _, f := range todo {
		led.find(f.ID).Attempts++
	}
	return led, "continue"
}

// ruled applies the confirm step to the claims. Two claims are the same only
// when confirm says so: bugs crowd together, so two findings on one line are
// often two bugs. A claim without a ruling stays, because silence refutes
// nothing. So does a repeat of something already fixed, because that is a
// regression.
func (rep ReviewReport) ruled(led Ledger) (kept, dropped []Finding) {
	rulings := map[string]Ruling{}
	for _, r := range rep.Rulings {
		rulings[r.ID] = r
	}
	raise := map[string]Severity{}
	for _, f := range rep.Findings {
		r, ok := rulings[f.ID]
		target, known := rulings[r.Of], led.find(r.Of)
		repeats := target.Verdict == "real" || target.Verdict == "remote" || known != nil && known.Status != "resolved"
		switch {
		case !ok:
			kept = append(kept, f)
		case r.Verdict == "wrong":
			f.Status, f.Why = "dropped", "refuted: "+r.Reason
			dropped = append(dropped, f)
		case r.Verdict == "duplicate" && r.Of != f.ID && repeats:
			f.Status, f.Why = "dropped", "same as "+r.Of
			if r.Severity.rank() > raise[r.Of].rank() {
				raise[r.Of] = r.Severity
			}
			dropped = append(dropped, f)
		default:
			if r.Severity != "" {
				f.Severity = r.Severity
			}
			if f.Remote = r.Verdict == "remote"; f.Remote {
				f.Why = r.Reason
			}
			kept = append(kept, f)
		}
	}
	for i := range kept {
		if s := raise[kept[i].ID]; s.rank() > kept[i].Severity.rank() {
			kept[i].Severity = s
		}
	}
	return kept, dropped
}

// backs reports whether a guidance file that covers the finding's file really
// contains the rule the finding quotes.
func (ev evidence) backs(f Finding) bool {
	rule := squash(f.Rule)
	dir := path.Dir(f.RuleFile)
	return len(rule) >= 8 && strings.Contains(squash(ev.rules[f.RuleFile]), rule) &&
		(dir == "." || strings.HasPrefix(f.File, dir+"/"))
}

func (l *Ledger) add(f Finding) {
	l.NextID++
	f.ID, f.Status, f.Round = fmt.Sprintf("F%d", l.NextID), "open", l.Round
	l.Findings = append(l.Findings, f)
}

func (l *Ledger) find(id string) *Finding {
	for i := range l.Findings {
		if l.Findings[i].ID == id {
			return &l.Findings[i]
		}
	}
	return nil
}

func (l Ledger) with(keep func(Finding) bool) []Finding {
	return slices.DeleteFunc(slices.Clone(l.Findings), func(f Finding) bool { return !keep(f) })
}

func (l Ledger) status(s string) []Finding {
	return l.with(func(f Finding) bool { return f.Status == s })
}

// blocking lists open findings above the team's stopping point.
func (l Ledger) blocking(c Converge) []Finding {
	return l.with(func(f Finding) bool { return f.Status == "open" && f.Severity.rank() > c.StopAt.rank() })
}

// todo lists the blocking findings the bot was told to fix, or caused.
func (l Ledger) todo(c Converge) []Finding {
	return slices.DeleteFunc(l.blocking(c), func(f Finding) bool { return !f.Accepted })
}

// decide records what a person accepted and declined.
func (l *Ledger) decide(ev Event) error {
	for id, why := range ev.Decline {
		f := l.find(id)
		if f == nil {
			return fmt.Errorf("there is no finding %s", id)
		}
		if f.Status != "resolved" {
			f.Status, f.Accepted, f.Why = "declined", false, strings.TrimSpace(ev.Actor+": "+why)
		}
	}
	for _, pick := range ev.Fix {
		if _, ok := severityRank[Severity(pick)]; ok {
			for i := range l.Findings {
				if f := &l.Findings[i]; f.Status == "open" && f.Severity == Severity(pick) {
					f.Accepted = true
				}
			}
			continue
		}
		f := l.find(pick)
		if f == nil {
			return fmt.Errorf("there is no finding %s", pick)
		}
		if f.Status != "resolved" { // picking a declined finding is a change of mind
			f.Status, f.Accepted, f.Why = "open", true, ""
		}
	}
	for i := range l.Findings {
		if f := &l.Findings[i]; ev.FixAll && f.Status == "open" {
			f.Accepted = true
		}
	}
	return nil
}

// locate finds the quoted code in the file and returns the matching line
// nearest to the one claimed, or 0. Models miscount lines but rarely misquote
// code they have really read.
func locate(lines []string, quote string, claimed int) int {
	first := ""
	for l := range strings.SplitSeq(quote, "\n") {
		if first = squash(l); first != "" {
			break
		}
	}
	if first == "" {
		return 0
	}
	best := 0
	for i, l := range lines {
		if n := i + 1; strings.Contains(squash(l), first) && (best == 0 || abs(n-claimed) < abs(best-claimed)) {
			best = n
		}
	}
	return best
}

func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

func abs(n int) int { return max(n, -n) }
