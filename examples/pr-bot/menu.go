package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// desk is what a person works on locally: one reviewed pull request, read from
// GitHub or from the directory of a dry run.
type desk struct {
	team   *Team
	ledger Ledger
	repo   string
	pr     int
	remote *remote // nil for a dry run
}

var prName = regexp.MustCompile(`^([\w.-]+/[\w.-]+)#(\d+)$`)

func openDesk(ctx context.Context, teamDir, pr, work string) (*desk, error) {
	if pr == "" {
		r, err := openRun(work)
		if err != nil {
			return nil, err
		}
		return &desk{team: r.team, ledger: r.Ledger, repo: r.Event.Repo, pr: r.Event.PR}, nil
	}
	m := prName.FindStringSubmatch(pr)
	if m == nil {
		return nil, fmt.Errorf("--pr wants owner/name#number, not %q", pr)
	}
	team, err := LoadTeam(teamDir)
	if err != nil {
		return nil, err
	}
	d := &desk{team: team, repo: m[1], remote: newRemote(team)}
	d.pr, _ = strconv.Atoi(m[2])
	_, body, err := d.remote.sticky(ctx, team, d.repo, d.pr)
	if err != nil {
		return nil, err
	}
	if body == "" {
		return nil, fmt.Errorf("%s has not reviewed %s yet; comment %s review", team.Bot.Login, pr, team.Bot.Handle)
	}
	d.ledger, err = unpack(body)
	return d, err
}

// menu lets a person accept or decline what the bot found. The answer is an
// ordinary comment in their own name, so the pull request keeps the record and
// the bot needs no second way in.
//
//	--json       print the findings, for an assistant to discuss and present
//	--say TEXT   send a decision made elsewhere, such as "fix F1; decline F2: why"
func menu(ctx context.Context, d *desk, asData bool, say, out string, in io.Reader, w io.Writer) error {
	open := d.ledger.status("open")
	slices.SortStableFunc(open, func(a, b Finding) int { return b.Severity.rank() - a.Severity.rank() })
	if asData {
		_, err := fmt.Fprintln(w, asJSON(map[string]any{"repo": d.repo, "pr": d.pr, "reviewed_commit": d.ledger.SHA, "findings": open}))
		return err
	}
	if len(open) == 0 {
		_, err := fmt.Fprintln(w, "Nothing to decide.")
		return err
	}
	if say == "" {
		var err error
		if say, err = choose(open, fmt.Sprintf("%s#%d", d.repo, d.pr), in, w); err != nil || say == "" {
			return err
		}
	}
	body := d.team.Bot.Handle + " " + say

	// Read it back the way the bot will, so a typo fails here and not there.
	var ev Event
	command(&ev, say, false)
	check := d.ledger
	check.Findings = slices.Clone(check.Findings)
	if err := check.decide(ev); err != nil {
		return err
	}
	if len(ev.Fix) == 0 && !ev.FixAll && len(ev.Decline) == 0 {
		return fmt.Errorf("%q accepts and declines nothing", say)
	}
	if d.remote == nil {
		payload := map[string]any{"action": "created", "repository": map[string]any{"full_name": d.repo},
			"issue":   map[string]any{"number": d.pr, "pull_request": map[string]any{}},
			"comment": map[string]any{"body": body, "author_association": "MEMBER", "user": map[string]any{"login": "you", "type": "User"}}}
		if err := writeJSON(out, payload); err != nil {
			return err
		}
		_, err := fmt.Fprintf(w, "%s\n\nSaved as %s.\n", body, out)
		return err
	}
	if err := d.remote.gh(ctx, "POST", fmt.Sprintf("/repos/%s/issues/%d/comments", d.repo, d.pr), map[string]any{"body": body}, nil); err != nil {
		return err
	}
	_, err := fmt.Fprintf(w, "%s\n\nPosted on %s#%d.\n", body, d.repo, d.pr)
	return err
}

// choose runs the terminal menu and returns the decision as a command.
func choose(open []Finding, title string, in io.Reader, w io.Writer) (string, error) {
	declined := map[int]string{} // index to reason; everything else is accepted
	lines := bufio.NewScanner(in)
	for {
		fmt.Fprintf(w, "\n%s: %s\n\n", title, count(open))
		for i, f := range open {
			mark, why := "x", ""
			if reason, no := declined[i]; no {
				mark, why = " ", "  (no: "+reason+")"
			}
			fmt.Fprintf(w, " %2d [%s] %-3s %s  %s%s\n", i+1, mark, f.Severity, f.Title, strings.Trim(f.where(), "`"), why)
		}
		fmt.Fprint(w, "\nChecked ones get fixed together. Type a number to change it, a number and a\nreason to decline it, ?number to read it, Enter to send, or q to quit.\n> ")
		if !lines.Scan() {
			return "", errors.Join(lines.Err(), errors.New("stopped; nothing was sent"))
		}
		line := strings.TrimSpace(lines.Text())
		switch line {
		case "":
			return decision(open, declined), nil
		case "q":
			fmt.Fprintln(w, "Nothing was sent.")
			return "", nil
		}
		num, reason, _ := strings.Cut(strings.TrimPrefix(line, "?"), " ")
		n, err := strconv.Atoi(num)
		if err != nil || n < 1 || n > len(open) {
			fmt.Fprintf(w, "\nThere is no %q in the list.\n", num)
			continue
		}
		_, no := declined[n-1]
		switch {
		case line[0] == '?':
			fmt.Fprintf(w, "\n%s", open[n-1].text())
		case no && reason == "":
			delete(declined, n-1)
		default:
			declined[n-1] = strings.TrimSpace(reason)
			if declined[n-1] == "" {
				declined[n-1] = "no reason given"
			}
		}
	}
}

func decision(open []Finding, declined map[int]string) string {
	fix, rest := "", ""
	for i, f := range open {
		if why, no := declined[i]; no {
			rest += "\ndecline " + f.ID + ": " + why
		} else {
			fix += " " + f.ID
		}
	}
	if fix != "" {
		fix = "fix" + fix
	}
	return strings.TrimSpace(fix + rest)
}

// brief tells the reviewer, or the assistant next to them, what has been dealt
// with, so their time goes to what is left.
func (d *desk) brief() string {
	var b strings.Builder
	l := d.ledger
	fmt.Fprintf(&b, "# What is already done on %s#%d\n\nReviewed up to commit %s.", d.repo, d.pr, l.SHA[:min(len(l.SHA), 7)])
	if open := l.blocking(d.team.Converge); len(open) > 0 {
		fmt.Fprintf(&b, " **Not ready for a reviewer:** %s still open. Settle them first with `prbot menu --pr %s#%d`.", count(open), d.repo, d.pr)
	} else {
		b.WriteString(" No P0, P1 or P2 is open.")
	}
	b.WriteString("\n")
	section := func(title, note string, fs []Finding, line func(Finding) string) {
		if len(fs) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n## %s\n\n%s\n\n", title, note)
		for _, f := range fs {
			fmt.Fprintf(&b, "- %s %s %s: %s%s\n", f.ID, f.Severity, f.where(), f.Title, line(f))
		}
	}
	none := func(Finding) string { return "" }
	section("Declined by a person", "Settled. Bring one up again only with something the reason does not cover.", l.status("declined"), func(f Finding) string { return ". Reason: " + f.Why })
	section("Found and fixed", "Line numbers are from when each was found. A quick look at the fix is enough.", l.status("resolved"), none)
	section("Still open", "Nobody has decided on these yet.", l.status("open"), none)
	section("Noted, not blocking", "The bot left these alone. Decide whether any of them matters here.", l.status("noted"), func(f Finding) string { return ". " + f.noted() })
	if len(l.Checked) > 0 {
		fmt.Fprintf(&b, "\n## Cases the last review tried\n\nStart where this list is thin.\n\n%s\n", bullets(l.Checked))
	}
	return b.String()
}
