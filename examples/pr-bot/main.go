// Command prbot is the step helper behind pr-bot.eus. Each subcommand reads
// the run from --work, does one thing, and prints one word for the recipe to
// route on.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

const usage = `usage: prbot <command> [flags]

  menu    --pr OWNER/REPO#N          accept or decline what the bot found
  brief   --pr OWNER/REPO#N          what a reviewer no longer has to look for
  check   --team DIR                 validate a team and print its resolved policy
  serve   --team DIR [--live true]   listen for GitHub, Jira and Slack webhooks

menu and brief also take --work DIR, to read a dry run instead of GitHub.

Steps, called by pr-bot.eus:
  intake prepare plan triage implement verify review confirm judge revise publish
`

var steps = map[string]func(context.Context, *Run) (string, error){
	"prepare": doPrepare, "plan": doPlan, "triage": doTriage, "implement": doImplement,
	"verify": doVerify, "review": doReview, "confirm": doConfirm, "judge": doJudge, "revise": doRevise, "publish": doPublish,
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	word, err := run(ctx, os.Args[1:])
	fmt.Print(word)
	if err != nil {
		fmt.Fprintln(os.Stderr, "prbot:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) (string, error) {
	if len(args) == 0 {
		return usage, nil
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	team := fs.String("team", "teams/base", "team directory")
	work := fs.String("work", ".prbot/run", "directory for this run's state")
	repo := fs.String("repo", "", "checkout to work in; empty clones the event's repository")
	source := fs.String("source", "auto", "jira, github, slack or auto")
	event := fs.String("event", "", "file with the webhook payload")
	fixtures := fs.String("fixtures", "", "directory with pr.json and ticket.json, used instead of the network")
	live := fs.String("live", "false", "true performs the outbox; anything else only writes it")
	addr := fs.String("addr", "127.0.0.1:8787", "listen address")
	recipe := fs.String("recipe", "pr-bot.eus", "recipe that serve runs")
	state := fs.String("state", ".prbot", "directory for serve's inbox and runs")
	runner := fs.String("runner", "eusocia", `command that runs recipes: "eusocia" or "buckley eusocia"`)
	pr := fs.String("pr", "", "pull request, as owner/name#number")
	asData := fs.Bool("json", false, "menu: print the findings as JSON and stop")
	say := fs.String("say", "", `menu: send this decision, such as "fix F1 F2; decline F3: reason"`)
	out := fs.String("out", "decision.json", "menu on a dry run: where to save the comment")
	if err := fs.Parse(args[1:]); err != nil {
		return "", err
	}

	switch args[0] {
	case "check":
		return check(*team)
	case "menu", "brief":
		d, err := openDesk(ctx, *team, *pr, *work)
		if err != nil {
			return "", err
		}
		if args[0] == "brief" {
			return d.brief(), nil
		}
		return "", menu(ctx, d, *asData, *say, *out, os.Stdin, os.Stdout)
	case "serve":
		return "", serve(ctx, *team, *addr, *recipe, *state, *runner, *live)
	case "intake":
		return intake(ctx, *team, *work, *repo, *source, *event, *fixtures, *live == "true")
	}
	step, ok := steps[args[0]]
	if !ok {
		return "", fmt.Errorf("unknown command %q\n\n%s", args[0], usage)
	}
	r, err := openRun(*work)
	if err != nil {
		return "", err
	}
	if r.Failure != "" && args[0] != "publish" {
		return "failed", nil // an earlier step failed; only publish is left to run
	}
	word, err := step(ctx, r)
	if err != nil && args[0] != "publish" {
		// A failed step is an outcome to report, not a crash: record it and
		// let the recipe carry on to publish, which tells whoever asked.
		fmt.Fprintf(os.Stderr, "prbot: %s: %v\n", args[0], err)
		r.Failure, word, err = err.Error(), "failed", nil
	}
	return word, errors.Join(err, r.save())
}

func intake(ctx context.Context, teamDir, work, repo, source, event, fixtures string, live bool) (string, error) {
	team, err := LoadTeam(teamDir)
	if err != nil {
		return "", err
	}
	payload, err := os.ReadFile(event)
	if err != nil {
		return "", err
	}
	ev, err := classify(team, source, payload)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(os.Stderr, "prbot: %s -> %s: %s\n", ev.Source, ev.Route, ev.Reason)
	if ev.Route == "ignore" {
		return "ignore", nil
	}
	if fixtures != "" && live {
		return "", errors.New("--fixtures and --live true do not mix")
	}
	dir, err := newWorkDir(work)
	if err != nil {
		return "", err
	}
	abs := func(p string) string {
		if p != "" {
			p, _ = filepath.Abs(p)
		}
		return p
	}
	r := &Run{TeamDir: abs(teamDir), RepoDir: abs(repo), Fixtures: abs(fixtures), Live: live, Event: ev, dir: dir, team: team}
	if err := r.hydrate(ctx, newRemote(team)); err != nil {
		r.Failure = err.Error()
	} else if r.Event.Repo == "" {
		r.Failure = "no repository is configured for " + r.Event.Ticket.Key
	}
	return r.Event.Route, r.save()
}

func check(dir string) (string, error) {
	t, err := LoadTeam(dir)
	if err != nil {
		return "", err
	}
	out := fmt.Sprintf("%s: ok\n\nA change is clean when nothing above %s is open. One run takes at most %d rounds and $%.2f.\nLenses: %s, then up to %d passes for gaps.\n\n",
		t.Name, t.Converge.StopAt, t.Converge.MaxRounds, t.Engine.RunBudgetUSD, strings.Join(t.lenses(), ", "), t.Review.MaxPasses-1)
	for _, row := range []struct {
		name string
		a    Agent
	}{{"plan", t.Agents.Plan}, {"triage", t.Agents.Triage}, {"implement", t.Agents.Implement}, {"review", t.Agents.Review}, {"confirm", t.Agents.Confirm}} {
		engine, model, _ := t.model(row.a)
		out += fmt.Sprintf("  %-10s %s %s, %s effort, up to $%.2f\n", row.name, engine, model, row.a.Effort, row.a.BudgetUSD)
	}
	return out, nil
}
