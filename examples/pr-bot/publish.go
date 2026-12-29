package main

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// action is one outgoing side effect. publish renders every action first and
// only then performs them, so a dry run shows exactly what a live run sends.
type action struct {
	Kind  string   `json:"kind"`
	To    string   `json:"to"`
	Title string   `json:"title,omitempty"`
	Body  string   `json:"body,omitempty"`
	Draft bool     `json:"draft,omitempty"`
	Reply int64    `json:"reply_to,omitempty"`
	Names []string `json:"names,omitempty"`
}

const ledgerMark = "<!-- pr-bot:ledger "

func doPublish(ctx context.Context, r *Run) (string, error) {
	acts, err := r.outbox(ctx)
	if err != nil {
		return "", err
	}
	for _, a := range acts {
		if name := leaked(a); name != "" {
			return "", fmt.Errorf("refusing to publish: a message contains the value of %s", name)
		}
	}
	if err := errors.Join(writeJSON(filepath.Join(r.dir, "outbox.json"), acts),
		os.WriteFile(filepath.Join(r.dir, "outbox.md"), []byte(preview(acts)), 0o600)); err != nil {
		return "", err
	}
	// A dry run leaves the comment behind, so the next dry run, the menu and the
	// brief can pick it up the way they would on GitHub.
	for _, a := range acts {
		if a.Kind == "github.sticky" && !r.Live {
			if err := os.WriteFile(filepath.Join(r.dir, "sticky.md"), []byte(a.Body), 0o600); err != nil {
				return "", err
			}
		}
	}
	word := "dry_run"
	if r.Live {
		if err := r.perform(ctx, newRemote(r.team), acts); err != nil {
			return "", err
		}
		word = "published"
	}
	if r.Failure != "" {
		return "", fmt.Errorf("run failed: %s", r.Failure)
	}
	return word, nil
}

// outbox decides what to say, and where, from the state of the run. All
// findings go into one comment that the bot keeps editing. Inline comments
// would leave a trail of dead threads for the reviewer to wade through.
func (r *Run) outbox(ctx context.Context) ([]action, error) {
	var acts []action
	notify := func(text string) { acts = append(acts, r.notify(text)...) }
	sticky := func(pr string) {
		acts = append(acts, action{Kind: "github.sticky", To: pr, Body: r.sticky()})
		if who := r.reviewers(); len(who) > 0 && r.clean() {
			acts = append(acts, action{Kind: "github.request_review", To: pr, Names: who})
		}
	}

	switch {
	case r.Failure != "":
		notify("I stopped before finishing: " + r.Failure + "\n\nNothing was pushed.")
	case r.Event.Route == "build" && len(r.Work) == 0:
		notify("I need answers before I build this:\n\n" + bullets(r.Plan.Questions) + "\n\nReply on the ticket and mention " + r.team.Bot.Handle + ".")
	case r.Event.Route == "build":
		title := r.Event.Ticket.Key + ": " + r.Event.Ticket.Title
		acts = append(acts, action{Kind: "git.push", To: r.Branch},
			action{Kind: "github.open_pr", To: r.Event.Repo, Title: title, Body: r.prBody(), Draft: !r.clean()})
		sticky("{pr}")
		if r.clean() {
			notify(fmt.Sprintf("Ready for review: %s. {pr_url}", title))
		} else {
			notify(fmt.Sprintf("I opened a draft for %s and need a person. %s {pr_url}", title, r.headline()))
		}
	case r.Event.Route == "review":
		sticky(r.prRef())
		if r.Event.Source == "slack" {
			notify(r.headline() + " {pr_url}")
		}
	case r.Event.Route == "fix":
		sha := ""
		if head, err := r.git(ctx, "rev-parse", "HEAD"); err != nil {
			return nil, err
		} else if head != r.StartSHA && r.pushable() {
			acts = append(acts, action{Kind: "git.push", To: r.Branch})
			sha = head[:7]
		} else if head != r.StartSHA && r.Held == "" {
			// From here on, talk about the branch as people see it.
			r.Held = "the team's checks fail with it"
			if bad := r.caused(); len(bad) > 0 {
				r.Held = "it would add a new problem: " + bad[0].Title
			}
			r.Ledger = r.unpushed()
		}
		acts = append(acts, r.replies(sha)...)
		sticky(r.prRef())
		if r.Event.Source == "slack" {
			notify(r.headline() + " {pr_url}")
		}
	}
	return acts, nil
}

// clean reports whether a person can start reviewing: nothing above the
// team's stopping point is open, and nothing went wrong.
func (r *Run) clean() bool {
	return r.Failure == "" && r.Outcome != "escalate" && len(r.Ledger.blocking(r.team.Converge)) == 0
}

// pushable reports whether the fix leaves the branch better than it was. An
// unfinished fix still goes out, unless the checks fail or it would add a P0.
func (r *Run) pushable() bool {
	return r.Held == "" && (r.Outcome == "converged" || (!r.Verify.Ran || r.Verify.OK) && len(r.caused()) == 0)
}

// caused lists the open P0s in code that this run wrote.
func (r *Run) caused() []Finding {
	return r.Ledger.with(func(f Finding) bool { return f.Status == "open" && f.Severity == "P0" && f.Own })
}

// unpushed is the ledger for a branch that did not change after all: what this
// run fixed is still wrong there, and what it broke never arrived.
func (r *Run) unpushed() Ledger {
	l := r.Ledger
	l.SHA = r.StartSHA
	l.Findings = l.with(func(f Finding) bool { return !f.Own && f.File != "" })
	for i := range l.Findings {
		if f := &l.Findings[i]; f.Status == "resolved" && !slices.Contains(r.Settled, f.ID) {
			f.Status, f.Attempts = "open", 0
		}
		l.Findings[i].Still = "" // that was about the fix
	}
	return l
}

// reviewers lists the people to ask. GitHub refuses a request to the author.
func (r *Run) reviewers() []string {
	return slices.DeleteFunc(slices.Clone(r.team.Publish.Reviewers), func(n string) bool { return r.PR != nil && r.PR.Author == n })
}

// replies answers every triaged thread. A fix is reported from what the
// implementer did, not from what triage hoped for.
func (r *Run) replies(sha string) (acts []action) {
	if r.Triage == nil {
		return nil
	}
	items := map[string]WorkItem{}
	if len(r.Work) > 0 {
		for _, it := range r.Work[0].Items {
			items[it.ID] = it
		}
	}
	for _, v := range r.Triage.Threads {
		body := v.Reply
		if v.Action == "fix" {
			body = outcome(items[fmt.Sprint(v.ID)], sha)
		}
		if v.ID == 0 { // not a review thread, so quote it to show what this answers
			quote := "> " + strings.ReplaceAll(r.Event.Request, "\n", "\n> ")
			acts = append(acts, action{Kind: "github.comment", To: r.prRef(), Body: quote + "\n\n" + body})
			continue
		}
		acts = append(acts, action{Kind: "github.reply", To: r.prRef(), Reply: v.ID, Body: body})
	}
	return acts
}

func outcome(it WorkItem, sha string) string {
	switch {
	case it.Done && sha != "":
		return "Fixed in " + sha + ". " + it.Note
	case it.Done:
		return "I have a fix, but I did not push it. My summary comment says why."
	case it.Note != "":
		return "I did not change this. " + it.Note
	}
	return "I did not get to this one. It needs a person."
}

// notify reports back through the door the request came in, and tells the
// team channel when there is one.
func (r *Run) notify(text string) (acts []action) {
	ev := r.Event
	if ev.Source == "slack" {
		acts = append(acts, action{Kind: "slack.message", To: ev.Channel + "/" + ev.Thread, Body: text})
	} else if ch := r.team.Publish.SlackChannel; ch != "" {
		acts = append(acts, action{Kind: "slack.message", To: ch, Body: text})
	}
	if ev.Ticket.Key != "" && r.team.Publish.JiraComment {
		acts = append(acts, action{Kind: "jira.comment", To: ev.Ticket.Key, Body: text})
	}
	if ev.PR != 0 && r.Failure != "" {
		acts = append(acts, action{Kind: "github.comment", To: r.prRef(), Body: text})
	}
	return acts
}

func (r *Run) prRef() string { return fmt.Sprintf("%s#%d", r.Event.Repo, r.Event.PR) }

func (r *Run) headline() string {
	open, blocking := r.Ledger.status("open"), r.Ledger.blocking(r.team.Converge)
	switch {
	case r.Held != "":
		return fmt.Sprintf("I have a fix, but I did not push it, because %s. The branch is unchanged. Still open: %s.", r.Held, count(open))
	case r.Outcome == "escalate":
		return fmt.Sprintf("Not clean yet. I could not close %s, so this needs you before a reviewer.", count(r.Ledger.todo(r.team.Converge)))
	case r.Event.Route == "fix" && len(r.Ledger.todo(r.team.Converge)) > 0:
		return fmt.Sprintf("I changed nothing. Still open: %s.", count(open))
	case r.Event.Route == "fix" && len(blocking) > 0:
		return fmt.Sprintf("Fixed what you picked. Still to decide: %s.", count(open))
	case len(blocking) > 0:
		return fmt.Sprintf("%s to decide on.", count(open))
	case len(open) > 0:
		return fmt.Sprintf("Clean, with %s left to take or leave. Ready for a person to review.", count(open))
	}
	return "Clean. Ready for a person to review."
}

func count(fs []Finding) string {
	n := map[Severity]int{}
	for _, f := range fs {
		n[f.Severity]++
	}
	var parts []string
	for _, s := range []Severity{"P0", "P1", "P2", "nit"} {
		switch {
		case n[s] == 1:
			parts = append(parts, "1 "+string(s))
		case n[s] > 1:
			parts = append(parts, fmt.Sprintf("%d %ss", n[s], s))
		}
	}
	return strings.Join(parts, ", ")
}

func (f Finding) where() string {
	if f.File == "" {
		return "the team's checks"
	}
	return fmt.Sprintf("`%s:%d`", f.File, f.Line)
}

// sticky is the one comment the bot keeps editing. It carries the ledger, so
// the next run, the local menu and the reviewer's brief all continue from it.
func (r *Run) sticky() string {
	var b, details strings.Builder
	fmt.Fprintf(&b, "**%s**\n", r.headline())
	open := r.Ledger.status("open")
	if len(open) > 0 {
		b.WriteString("\n| | Severity | Where | Finding |\n| --- | --- | --- | --- |\n")
		for _, f := range open {
			fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", f.ID, f.Severity, f.where(), strings.ReplaceAll(f.Title, "|", "\\|"))
		}
		for _, f := range open {
			details.WriteString(f.text())
		}
		// GitHub caps a comment at 65,536 characters, and the ledger needs
		// 24,000 of them. The menu still has the details.
		if details.Len() < 30_000 {
			b.WriteString("\n<details><summary>What goes wrong, and how to fix it</summary>\n\n" + details.String() + "</details>\n")
		}
	}
	list := func(title string, fs []Finding, line func(Finding) string) {
		if len(fs) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n%s\n\n", title)
		for _, f := range fs {
			fmt.Fprintf(&b, "- %s %s: %s%s\n", f.ID, f.Severity, f.Title, line(f))
		}
	}
	list("Fixed:", r.Ledger.status("resolved"), func(f Finding) string { return "" })
	list("Declined:", r.Ledger.status("declined"), func(f Finding) string { return " (" + f.Why + ")" })
	list("Noted, not blocking:", r.Ledger.status("noted"), func(f Finding) string { return ", " + f.where() + ". " + f.noted() })
	if h := r.team.Bot.Handle; len(open) > 0 {
		fmt.Fprintf(&b, "\nPick locally with `prbot menu --pr %s`, or answer here: `%s fix` for all of it, `%s fix F1 F3` for some, `%s decline F2: reason` to say no.\n", r.prRef(), h, h, h)
	}
	b.WriteString("\n" + ledgerMark + r.Ledger.pack() + " -->")
	return b.String()
}

// noted says why a finding does not hold up the change.
func (f Finding) noted() string {
	if f.Remote {
		return "Can wait: " + f.Why
	}
	return "In code that was already reviewed."
}

func (f Finding) text() string {
	s := fmt.Sprintf("**%s %s: %s** (%s)\n\n%s\n\n", f.ID, f.Severity, f.Title, f.where(), f.Detail)
	if f.Suggestion != "" {
		s += "Fix: " + f.Suggestion + "\n\n"
	}
	if f.Still != "" {
		s += "Still there after my fix: " + f.Still + "\n\n"
	}
	if f.Why != "" {
		s += "Why I left it: " + f.Why + "\n\n"
	}
	if f.Rule != "" {
		s += fmt.Sprintf("Rule in `%s`: %s\n\n", f.RuleFile, f.Rule)
	}
	return s
}

// pack squeezes the ledger into a comment, which GitHub caps at 65,536
// characters. A very long review gives up its details before its memory.
func (l Ledger) pack() string {
	for {
		raw, _ := json.Marshal(l)
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		_, _ = z.Write(raw)
		_ = z.Close()
		s := base64.StdEncoding.EncodeToString(b.Bytes())
		if len(s) < 24_000 || l.Checked == nil {
			return s
		}
		l.Checked, l.Findings = nil, slices.Clone(l.Findings)
		for i := range l.Findings {
			l.Findings[i].Detail, l.Findings[i].Suggestion = "", ""
		}
	}
}

// unpack reads the ledger from the bot's comment. A comment without one is a
// pull request the bot has not reviewed.
func unpack(comment string) (l Ledger, err error) {
	_, rest, ok := strings.Cut(comment, ledgerMark)
	if !ok {
		return l, nil
	}
	enc, _, _ := strings.Cut(rest, " ")
	z, err := gzip.NewReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(enc)))
	if err == nil {
		err = json.NewDecoder(io.LimitReader(z, 16<<20)).Decode(&l)
	}
	if err != nil {
		return l, fmt.Errorf("the saved ledger on the pull request is damaged: %w", err)
	}
	return l, nil
}

func (r *Run) restoreLedger() (err error) {
	if r.PR == nil {
		return nil
	}
	if r.Ledger, err = unpack(r.PR.StickyRaw); err != nil {
		return err
	}
	if r.Event.Route == "fix" {
		// A fresh set of rounds for a fresh request, with the same memory.
		r.Ledger.Round = 0
		for i := range r.Ledger.Findings {
			f := &r.Ledger.Findings[i]
			f.Round, f.Attempts, f.Late, f.Accepted = 0, 0, false, false
		}
	}
	return r.Ledger.decide(r.Event)
}

func (r *Run) prBody() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n## What changed\n\n", r.Work[0].Summary)
	for _, it := range r.Work[0].Items {
		mark := "x"
		if !it.Done {
			mark = " "
		}
		fmt.Fprintf(&b, "- [%s] %s\n", mark, it.Note)
	}
	b.WriteString("\n## Evidence\n\n")
	if r.Verify.Ran {
		result := "passed"
		if !r.Verify.OK {
			result = "**failed**"
		}
		for _, c := range r.team.Verify.Commands {
			fmt.Fprintf(&b, "- `%s` %s\n", strings.Join(c, " "), result)
		}
	} else {
		b.WriteString("- No checks are configured for this team.\n")
	}
	fmt.Fprintf(&b, "- Reviews before this was opened: %d. Found and fixed: %s.\n", r.Ledger.Round, cmp.Or(count(r.Ledger.status("resolved")), "nothing"))
	if len(r.Plan.Risks) > 0 {
		b.WriteString("\n## Look here first\n\n" + bullets(r.Plan.Risks) + "\n")
	}
	return b.String()
}

// leaked names the credential whose value appears in an action, if any.
func leaked(a action) string {
	text := asJSON(a)
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if len(v) >= 12 && (strings.Contains(k, "TOKEN") || strings.Contains(k, "SECRET") || strings.Contains(k, "KEY")) && strings.Contains(text, v) {
			return k
		}
	}
	return ""
}

func (r *Run) perform(ctx context.Context, c *remote, acts []action) error {
	repo, pr := "/repos/"+r.Event.Repo, r.Event.PR
	link := func(s string) string {
		return strings.ReplaceAll(s, "{pr_url}", fmt.Sprintf("https://github.com/%s/pull/%d", r.Event.Repo, pr))
	}
	for _, a := range acts {
		var err error
		switch a.Kind {
		case "git.push":
			// Never forced: if someone else pushed meanwhile, the bot loses.
			_, err = r.git(ctx, "push", "--quiet", "origin", "HEAD:refs/heads/"+a.To)
		case "github.open_pr":
			var made struct{ Number int }
			err = c.gh(ctx, "POST", repo+"/pulls", map[string]any{"title": a.Title, "body": a.Body, "draft": a.Draft,
				"head": r.Branch, "base": r.team.Repo.Base}, &made)
			pr = made.Number
			if err == nil && len(r.team.Publish.Labels) > 0 {
				err = c.gh(ctx, "POST", fmt.Sprintf("%s/issues/%d/labels", repo, pr), map[string]any{"labels": r.team.Publish.Labels}, nil)
			}
		case "github.request_review":
			err = c.gh(ctx, "POST", fmt.Sprintf("%s/pulls/%d/requested_reviewers", repo, pr), map[string]any{"reviewers": a.Names}, nil)
		case "github.reply":
			err = c.gh(ctx, "POST", fmt.Sprintf("%s/pulls/%d/comments/%d/replies", repo, pr, a.Reply), map[string]any{"body": a.Body}, nil)
		case "github.comment":
			err = c.gh(ctx, "POST", fmt.Sprintf("%s/issues/%d/comments", repo, pr), map[string]any{"body": a.Body}, nil)
		case "github.sticky":
			if r.PR != nil && r.PR.StickyID != 0 {
				err = c.gh(ctx, "PATCH", fmt.Sprintf("%s/issues/comments/%d", repo, r.PR.StickyID), map[string]any{"body": a.Body}, nil)
			} else {
				err = c.gh(ctx, "POST", fmt.Sprintf("%s/issues/%d/comments", repo, pr), map[string]any{"body": a.Body}, nil)
			}
		case "jira.comment":
			err = c.jiraCall(ctx, "POST", "/rest/api/2/issue/"+a.To+"/comment", map[string]any{"body": link(a.Body)}, nil)
		case "slack.message":
			channel, thread, _ := strings.Cut(a.To, "/")
			err = c.slackPost(ctx, channel, thread, link(a.Body))
		}
		if err != nil {
			return fmt.Errorf("%s: %w", a.Kind, err)
		}
	}
	return nil
}

func preview(acts []action) string {
	var b strings.Builder
	for _, a := range acts {
		fmt.Fprintf(&b, "=== %s -> %s", a.Kind, a.To)
		if a.Reply != 0 {
			fmt.Fprintf(&b, " (reply to %d)", a.Reply)
		}
		if a.Draft {
			b.WriteString(" (draft)")
		}
		b.WriteString("\n")
		if a.Title != "" {
			b.WriteString("# " + a.Title + "\n\n")
		}
		if a.Body != "" {
			b.WriteString(a.Body + "\n")
		}
		if len(a.Names) > 0 {
			b.WriteString(strings.Join(a.Names, ", ") + "\n")
		}
		b.WriteString("\n")
	}
	return b.String()
}

func bullets(items []string) string {
	if len(items) == 0 {
		return "- (none given)"
	}
	return "- " + strings.Join(items, "\n- ")
}
