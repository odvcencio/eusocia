package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	planSchema = `{"type":"object","additionalProperties":false,"required":["summary","ready","steps","questions","risks"],"properties":{
"summary":{"type":"string"},"ready":{"type":"boolean"},
"steps":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["id","what","files"],"properties":{"id":{"type":"string"},"what":{"type":"string"},"files":{"type":"array","items":{"type":"string"}}}}},
"questions":{"type":"array","items":{"type":"string"}},"risks":{"type":"array","items":{"type":"string"}}}}`

	triageSchema = `{"type":"object","additionalProperties":false,"required":["threads"],"properties":{
"threads":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["id","action","change","reply"],"properties":{
"id":{"type":"integer"},"action":{"enum":["fix","answer","decline"]},"change":{"type":"string"},"reply":{"type":"string"}}}}}}`

	workSchema = `{"type":"object","additionalProperties":false,"required":["summary","items"],"properties":{
"summary":{"type":"string"},
"items":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["id","done","note"],"properties":{"id":{"type":"string"},"done":{"type":"boolean"},"note":{"type":"string"}}}}}}`

	reviewSchema = `{"type":"object","additionalProperties":false,"required":["findings","checked"],"properties":{
"checked":{"type":"array","items":{"type":"string"}},
"findings":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["severity","file","line","quote","title","detail","suggestion","rule_file","rule"],"properties":{
"severity":{"enum":["P0","P1","P2","nit"]},"file":{"type":"string"},"line":{"type":"integer"},"quote":{"type":"string"},
"title":{"type":"string"},"detail":{"type":"string"},"suggestion":{"type":"string"},"rule_file":{"type":"string"},"rule":{"type":"string"}}}}}}`

	confirmSchema = `{"type":"object","additionalProperties":false,"required":["rulings","prior","tried"],"properties":{
"tried":{"type":"array","maxItems":10,"items":{"type":"string"}},
"rulings":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["id","verdict","of","severity","reason"],"properties":{
"id":{"type":"string"},"verdict":{"enum":["real","remote","duplicate","wrong"]},"of":{"type":"string"},"severity":{"enum":["P0","P1","P2","nit"]},"reason":{"type":"string"}}}},
"prior":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["id","reason","status"],"properties":{"id":{"type":"string"},"reason":{"type":"string"},"status":{"enum":["resolved","open"]}}}}}}`
)

// doPrepare puts the checkout on the right branch and records where the
// change starts.
func doPrepare(ctx context.Context, r *Run) (string, error) {
	if r.RepoDir == "" {
		r.RepoDir = filepath.Join(r.dir, "checkout")
		if out, err := exec.CommandContext(ctx, "git", "clone", "--quiet", "https://github.com/"+r.Event.Repo+".git", r.RepoDir).CombinedOutput(); err != nil {
			return "", fmt.Errorf("clone %s: %w: %s", r.Event.Repo, err, clip(string(out), 400))
		}
	}
	if s, err := r.git(ctx, "status", "--porcelain"); err != nil {
		return "", err
	} else if s != "" {
		return "", errors.New("the checkout has uncommitted changes")
	}
	base := r.team.Repo.Base
	if r.PR != nil {
		base = r.PR.Base
	}
	if r.Fixtures == "" {
		if _, err := r.git(ctx, "fetch", "--quiet", "origin", base); err != nil {
			return "", err
		}
		base = "origin/" + base
	}
	switch {
	case r.PR == nil:
		r.Branch = strings.ReplaceAll(r.team.Repo.Branch, "{key}", strings.ToLower(r.Event.Ticket.Key))
		if _, err := r.git(ctx, "switch", "--quiet", "-C", r.Branch, base); err != nil {
			return "", err
		}
	case r.Event.Route == "fix" && r.PR.Fork:
		return "", errors.New("the pull request comes from a fork, so the bot cannot push fixes to it")
	case r.Fixtures != "":
		r.Branch = r.PR.Head
		if _, err := r.git(ctx, "switch", "--quiet", r.Branch); err != nil {
			return "", err
		}
	default:
		r.Branch = r.PR.Head
		if _, err := r.git(ctx, "fetch", "--quiet", "origin", fmt.Sprintf("pull/%d/head", r.PR.Number)); err != nil {
			return "", err
		}
		if _, err := r.git(ctx, "switch", "--quiet", "-C", fmt.Sprintf("pr-bot/%d", r.PR.Number), "FETCH_HEAD"); err != nil {
			return "", err
		}
	}
	var err error
	if r.BaseSHA, err = r.git(ctx, "merge-base", base, "HEAD"); err != nil {
		return "", err
	}
	r.Reviewed = r.Ledger.SHA
	for _, f := range r.Ledger.status("resolved") {
		r.Settled = append(r.Settled, f.ID)
	}
	if r.StartSHA, err = r.git(ctx, "rev-parse", "HEAD"); err != nil {
		return "", err
	}
	if r.Guidance, err = r.guidance(ctx); err != nil {
		return "", err
	}
	// The same code gets the same answer. Looking again would only roll the
	// dice, and a declined finding needs no model either.
	if r.Event.Route == "review" && (len(r.Event.Decline) > 0 || r.StartSHA == r.Ledger.SHA) {
		return "settled", nil
	}
	return "ready", nil
}

// guidance reads the repository's own agent guidance. It comes from the base
// commit, so a pull request cannot rewrite the rules it is judged by.
func (r *Run) guidance(ctx context.Context) (map[string]string, error) {
	names, err := r.git(ctx, "ls-tree", "-r", "--name-only", r.BaseSHA)
	if err != nil {
		return nil, err
	}
	rules := map[string]string{}
	for name := range strings.SplitSeq(names, "\n") {
		if name != "" && matchAny(r.team.Review.Guidance, name) {
			if rules[name], err = r.git(ctx, "show", r.BaseSHA+":"+name); err != nil {
				return nil, err
			}
		}
	}
	return rules, nil
}

func doPlan(ctx context.Context, r *Run) (string, error) {
	r.Plan = &Plan{}
	err := r.ask(ctx, job{step: "plan", agent: r.team.Agents.Plan, schema: planSchema, user: r.goal(), out: r.Plan})
	if err != nil {
		return "", err
	}
	if !r.Plan.Ready || len(r.Plan.Steps) == 0 {
		return "needs_human", nil
	}
	return "ready", nil
}

func doTriage(ctx context.Context, r *Run) (string, error) {
	r.Triage = &Triage{}
	threads := r.threads()
	if len(threads) > 0 {
		if err := r.triageThreads(ctx, threads); err != nil {
			return "", err
		}
	}
	plan := &Plan{Summary: fmt.Sprintf("Fix review findings on #%d", r.PR.Number), Ready: true}
	for _, v := range r.Triage.Threads {
		if v.Action == "fix" {
			i := slices.IndexFunc(threads, func(t Thread) bool { return t.ID == v.ID })
			plan.Steps = append(plan.Steps, PlanStep{ID: fmt.Sprint(v.ID), What: v.Change, Files: []string{threads[i].Path}})
		}
	}
	for _, f := range r.Ledger.with(func(f Finding) bool { return f.Status == "open" && f.Accepted }) {
		what := []string{f.Title, f.Detail, f.Suggestion}
		if note := cmp.Or(r.Event.Notes[f.ID], r.Event.Notes[string(f.Severity)]); note != "" {
			what = append(what, "What "+r.Event.Actor+" said about it, which goes before the suggestion above: "+note)
		}
		plan.Steps = append(plan.Steps, PlanStep{ID: f.ID, What: strings.Join(what, "\n"), Files: []string{f.File}})
	}
	if len(plan.Steps) == 0 {
		return "nothing", nil
	}
	r.Plan = plan
	return "ready", nil
}

// threads lists what people said: the open review threads, unless they picked
// single findings, and as thread 0 whatever they wrote in the comment or
// review that started this run.
func (r *Run) threads() []Thread {
	var ts []Thread
	if r.Event.FixAll || r.Event.Threads {
		ts = slices.Clone(r.PR.Threads)
	}
	if r.Event.Request != "" {
		ts = append(ts, Thread{Comments: []string{r.Event.Actor + ": " + r.Event.Request}})
	}
	return ts
}

func (r *Run) triageThreads(ctx context.Context, threads []Thread) error {
	diff, err := r.diff(ctx, r.BaseSHA)
	if err != nil {
		return err
	}
	user := r.goal() + tag("review_threads", asJSON(threads)) + tag("diff", diff)
	if err := r.ask(ctx, job{step: "triage", agent: r.team.Agents.Triage, schema: triageSchema, user: user, out: r.Triage}); err != nil {
		return err
	}
	// Only threads that exist can be answered, and each at most once.
	seen := map[int64]bool{}
	r.Triage.Threads = slices.DeleteFunc(r.Triage.Threads, func(v Verdict) bool {
		real := slices.ContainsFunc(threads, func(t Thread) bool { return t.ID == v.ID })
		dup := seen[v.ID]
		seen[v.ID] = true
		return !real || dup
	})
	return nil
}

func doImplement(ctx context.Context, r *Run) (string, error) {
	user := r.goal() + tag("plan", asJSON(r.Plan)) + "\n\nCarry out every step of the plan. Report one item per step, using the step's id."
	word, err := r.work(ctx, "implement", user)
	if err != nil || word == "changed" {
		return word, err
	}
	if r.Event.Route == "build" {
		return "", errors.New("the implementer changed nothing")
	}
	// Whatever it says, nothing changed, so no thread may claim a fix.
	for i := range r.Work[0].Items {
		r.Work[0].Items[i].Done = false
	}
	return word, nil
}

func doRevise(ctx context.Context, r *Run) (string, error) {
	user := r.goal() + tag("findings", asJSON(r.Ledger.todo(r.team.Converge))) +
		"\n\nFix these review findings and nothing else. Where a finding has a still field, an earlier fix missed that part." +
		"  Report one item per finding, using the finding's id. If a finding is wrong, leave the code alone, set done to false and say why in the note."
	// If nothing changes, the next review sees the same code, attempts run
	// out, and the loop escalates instead of spinning.
	return r.work(ctx, "revise", user)
}

func (r *Run) work(ctx context.Context, step, user string) (string, error) {
	var rep WorkReport
	if err := r.ask(ctx, job{step: step, agent: r.team.Agents.Implement, schema: workSchema, user: user, write: true, out: &rep}); err != nil {
		return "", err
	}
	r.Work = append(r.Work, rep)
	for _, it := range rep.Items {
		if f := r.Ledger.find(it.ID); f != nil {
			f.Why = ""
			if !it.Done {
				f.Why = it.Note
			}
		}
	}
	subject := r.Plan.Summary
	if t := r.Event.Ticket; t.Key != "" {
		subject = t.Key + ": " + t.Title
	}
	if step == "revise" {
		subject += fmt.Sprintf(" (review round %d)", r.Ledger.Round)
	}
	changed, err := r.commit(ctx, subject+"\n\n"+rep.Summary)
	if err != nil {
		return "", err
	}
	if !changed {
		return "unchanged", nil
	}
	return "changed", nil
}

func doVerify(ctx context.Context, r *Run) (string, error) {
	r.Verify = VerifyResult{}
	// Running a pull request's tests runs its code, so that is opt-in.
	if r.Event.Route == "review" && !r.team.Verify.OnReview || len(r.team.Verify.Commands) == 0 {
		return "skipped", nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(r.team.Verify.Timeout))
	defer cancel()
	r.Verify = VerifyResult{Ran: true, OK: true}
	for _, argv := range r.team.Verify.Commands {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Dir, cmd.Env = r.RepoDir, r.scrubbedEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			s := string(out)
			r.Verify.OK = false
			r.Verify.Output = fmt.Sprintf("$ %s\n%s\n%v", strings.Join(argv, " "), s[max(0, len(s)-3000):], err)
			return "fail", nil
		}
	}
	return "pass", nil
}

// doReview looks for everything at once, because whatever it misses, a person
// finds later. Each lens reads the whole change in its own fresh session, side
// by side. Then a reader who has seen all their findings looks for what they
// missed, until such a pass brings no new P0 or P1.
func doReview(ctx context.Context, r *Run) (string, error) {
	user, err := r.reviewContext(ctx)
	if err != nil {
		return "", err
	}
	type report struct {
		Findings []Finding `json:"findings"`
		Checked  []string  `json:"checked"`
	}
	r.Review = &ReviewReport{Passes: 1}
	look := func(name, what string) (rep report, err error) {
		err = r.ask(ctx, job{step: "review:" + name, agent: r.team.Agents.Review, schema: reviewSchema, user: user + what, out: &rep})
		return rep, err
	}
	keep := func(rep report) {
		for _, f := range rep.Findings {
			f.ID = fmt.Sprintf("C%d", len(r.Review.Findings)+1)
			r.Review.Findings = append(r.Review.Findings, f)
		}
		r.Review.Checked = append(r.Review.Checked, rep.Checked...)
	}

	names := r.team.lenses()
	reps, errs := make([]report, len(names)), make([]error, len(names))
	var wg sync.WaitGroup
	slots := make(chan struct{}, r.team.Engine.Parallel)
	for i, name := range names {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			reps[i], errs[i] = look(name, "\n\nYour lens is "+name+": "+r.team.Review.Lenses[name]+"\n\nOther reviewers cover the other lenses. Report what you see outside yours too, but spend your time inside it.")
		})
	}
	wg.Wait()
	// A review with a lens missing is not a full review, so it does not count.
	if err := errors.Join(errs...); err != nil {
		return "", err
	}
	for _, rep := range reps {
		keep(rep)
	}
	for r.Review.Passes < r.team.Review.MaxPasses {
		r.Review.Passes++
		rep, err := look("gaps", tag("already_found", asJSON(r.Review.Findings))+
			"\n\nOther reviewers found the problems in <already_found>. Find what they missed: go through every changed function again. Report what is wrong in the code as it stands, not what a fix might break. Do not repeat them in other words. If nothing is missing, answer with an empty findings list.")
		if err != nil {
			return "", err
		}
		keep(rep)
		if !slices.ContainsFunc(rep.Findings, func(f Finding) bool { return f.Severity.rank() >= Severity("P1").rank() }) {
			break
		}
	}
	return "reviewed", nil
}

// doConfirm has a second reader rule on every claim, so a person only sees
// findings that two sessions agree on, and says which open findings are fixed.
func doConfirm(ctx context.Context, r *Run) (string, error) {
	open := r.Ledger.with(func(f Finding) bool { return f.Status == "open" && f.File != "" })
	if len(r.Review.Findings) == 0 && len(open) == 0 {
		return "confirmed", nil
	}
	user, err := r.reviewContext(ctx)
	if err != nil {
		return "", err
	}
	user += tag("claims", asJSON(r.Review.Findings)) + tag("open_findings", asJSON(unbiased(open))) + tag("checked", asJSON(r.Review.Checked)) +
		"\n\nRule on every claim, and report every open finding in prior. Keep each reason under 40 words." +
		"\n\nIn tried, sum up <checked> for the person who reviews next: at most ten lines, one per function or topic, that name the cases someone went through. Leave out how they worked and what they concluded."
	var rep struct {
		Rulings []Ruling `json:"rulings"`
		Prior   []Prior  `json:"prior"`
		Tried   []string `json:"tried"`
	}
	if err := r.ask(ctx, job{step: "confirm", agent: r.team.Agents.Confirm, schema: confirmSchema, user: user, out: &rep}); err != nil {
		return "", err
	}
	r.Review.Rulings, r.Review.Prior = rep.Rulings, rep.Prior
	if len(rep.Tried) > 0 {
		r.Review.Checked = rep.Tried
	}
	return "confirmed", nil
}

// unbiased leaves out how the last reader ruled, so that the next one reads the
// code instead of repeating a mistake.
func unbiased(fs []Finding) []Finding {
	fs = slices.Clone(fs)
	for i := range fs {
		fs[i].Still = ""
	}
	return fs
}

// reviewContext is what every reviewer sees: the goal, the diff and what is
// already on record, never the implementer's reasoning.
func (r *Run) reviewContext(ctx context.Context) (string, error) {
	diff, err := r.diff(ctx, r.BaseSHA)
	if err != nil {
		return "", err
	}
	if limit := r.team.Paths.MaxDiffBytes; len(diff) > limit {
		return "", fmt.Errorf("the diff is %d bytes and paths.max_diff_bytes is %d; split the change", len(diff), limit)
	}
	user := r.goal()
	if r.Triage != nil && len(r.Triage.Threads) > 0 {
		user += tag("review_threads", asJSON(r.threads())) + tag("triage", asJSON(r.Triage))
	}
	if r.Verify.Ran {
		user += fmt.Sprintf("\n\nThe team's checks passed: %v.", r.Verify.OK)
	}
	user += tag("diff", diff)
	if known := r.Ledger.Findings; len(known) > 0 {
		user += tag("known_findings", asJSON(unbiased(known))) +
			"\n\nThe findings in <known_findings> are on record. Do not report them again, whatever their status. A declined one was a person's decision. If a resolved one is broken again, report that as new."
	}
	if r.Ledger.SHA != "" {
		if since, err := r.diff(ctx, r.Ledger.SHA); err == nil {
			user += tag("changed_since_last_review", since) + "\n\nEverything outside <changed_since_last_review> was reviewed before. Look at the new code first, and at what it changes for the rest."
		}
	}
	return user, nil
}

func doJudge(ctx context.Context, r *Run) (string, error) {
	diff, err := r.diff(ctx, r.BaseSHA)
	if err != nil {
		return "", err
	}
	ev := evidence{diff: diffLines(diff), rules: r.Guidance, verify: r.Verify, canEdit: r.Event.Route != "review",
		lines: func(file string) []string {
			body, err := r.git(ctx, "show", "HEAD:"+file)
			if err != nil {
				return nil
			}
			return strings.Split(body, "\n")
		}}
	if r.Event.Route == "fix" {
		own, err := r.diff(ctx, r.StartSHA)
		if err != nil {
			return "", err
		}
		ev.own = diffLines(own)
		// Someone who asks for one thing has not accepted what a first review
		// turns up in the rest of their change. A plain "fix" does accept it.
		ev.asked = !r.Event.FixAll && r.Reviewed == ""
	}
	if r.Ledger.SHA != "" {
		// A force push can remove the last reviewed commit. Then every line
		// counts as new, which costs an extra round but hides nothing.
		if since, err := r.diff(ctx, r.Ledger.SHA); err == nil {
			ev.since = diffLines(since)
			for _, lines := range ev.since {
				for n, added := range lines {
					if !added {
						delete(lines, n)
					}
				}
			}
		}
	}
	r.Ledger, r.Outcome = judge(r.team.Converge, r.Ledger, *r.Review, ev)
	if r.Ledger.SHA, err = r.git(ctx, "rev-parse", "HEAD"); err != nil {
		return "", err
	}
	// Keep each round readable after the fact, dropped findings included.
	name := fmt.Sprintf("round-%d.json", r.Ledger.Round)
	return r.Outcome, writeJSON(filepath.Join(r.dir, name), map[string]any{
		"outcome": r.Outcome, "verify": r.Verify, "claimed": r.Review, "ledger": r.Ledger, "dropped": r.Ledger.Dropped})
}

// goal is the shared opening of every prompt: what was asked for, in tags that
// the system prompt says to treat as data.
func (r *Run) goal() string {
	var b strings.Builder
	if t := r.Event.Ticket; t.Key != "" {
		b.WriteString(tag("ticket", t.Key+": "+t.Title+"\n\n"+t.Body))
	}
	if r.PR != nil {
		b.WriteString(tag("pull_request", fmt.Sprintf("#%d %s\n\n%s", r.PR.Number, r.PR.Title, r.PR.Body)))
	}
	if r.Event.Request != "" && r.Event.Route != "fix" { // there it is thread 0
		b.WriteString(tag("request", r.Event.Request))
	}
	for _, name := range slices.Sorted(maps.Keys(r.Guidance)) {
		b.WriteString(tag("repo_guidance", "File: "+name+"\n\n"+r.Guidance[name]))
	}
	return b.String()
}

// tag fences untrusted text. A closing tag inside the text is defused so the
// text cannot break out of its fence.
func tag(name, body string) string {
	return "\n\n<" + name + ">\n" + strings.ReplaceAll(body, "</"+name, "<\\/"+name) + "\n</" + name + ">"
}

func asJSON(v any) string {
	b, _ := json.MarshalIndent(v, "", " ")
	return string(b)
}

func newWorkDir(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(dir, "run.json")); err == nil {
		return "", fmt.Errorf("%s already holds a run; choose another --work directory", dir)
	}
	return dir, os.MkdirAll(dir, 0o700)
}
