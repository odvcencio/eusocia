package main

import (
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	prURL     = regexp.MustCompile(`github\.com/([\w.-]+/[\w.-]+)/pull/(\d+)`)
	ticketKey = regexp.MustCompile(`\b[A-Z][A-Z0-9]+-\d+\b`)
	verbs     = regexp.MustCompile(`(?im)(?:^|;)[ \t]*(?:@\S+[ \t]+)?(?:(?:can|could)[ \t]+you[ \t]+)?(?:please[ \t]+)?(review|fix|address|decline|dismiss)\b[ \t:,.!]*`)
	pick      = regexp.MustCompile(`\b(?:F\d+|P[0-2])\b`)
	pickList  = regexp.MustCompile(`^(?:(?:F\d+|P[0-2])\b(?:\s*,\s*|\s+and\s+|\s*))+`)
	mention   = regexp.MustCompile(`<@[A-Z0-9]+>`)
	slackLink = regexp.MustCompile(`<?https?://[^\s>]+>?`)
)

func ignore(source, reason string) Event {
	return Event{Source: source, Route: "ignore", Reason: reason}
}

// classify turns a raw webhook payload into an Event. It never calls a model
// or the network, so an unauthorized trigger costs nothing.
func classify(t *Team, source string, payload []byte) (Event, error) {
	if source == "auto" || source == "" {
		var probe map[string]json.RawMessage
		if err := json.Unmarshal(payload, &probe); err != nil {
			return Event{}, err
		}
		switch {
		case probe["webhookEvent"] != nil:
			source = "jira"
		case probe["event"] != nil:
			source = "slack"
		case probe["repository"] != nil:
			source = "github"
		}
	}
	switch source {
	case "jira":
		return fromJira(t, payload)
	case "github":
		return fromGitHub(t, payload)
	case "slack":
		return fromSlack(t, payload)
	}
	return Event{}, errors.New("cannot tell which door this event came through; pass --source")
}

func fromJira(t *Team, payload []byte) (Event, error) {
	var p struct {
		WebhookEvent string `json:"webhookEvent"`
		User         struct {
			DisplayName string `json:"displayName"`
		} `json:"user"`
		Issue     jiraIssue `json:"issue"`
		Changelog struct {
			Items []struct {
				Field string `json:"field"`
				From  string `json:"fromString"`
				To    string `json:"toString"`
			} `json:"items"`
		} `json:"changelog"`
		Comment struct {
			Body json.RawMessage `json:"body"`
		} `json:"comment"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return Event{}, err
	}
	cfg := t.Intake.Jira
	project, _, _ := strings.Cut(p.Issue.Key, "-")
	if !slices.Contains(cfg.Projects, project) {
		return ignore("jira", "project "+project+" is not in intake.jira.projects"), nil
	}
	label := func(s string) bool {
		return cfg.TriggerLabel != "" && slices.Contains(strings.Fields(s), cfg.TriggerLabel)
	}
	reason, request := "", ""
	switch p.WebhookEvent {
	case "jira:issue_created":
		if label(strings.Join(p.Issue.Fields.Labels, " ")) {
			reason = "created with label " + cfg.TriggerLabel
		}
	case "jira:issue_updated":
		// Only the change counts: editing a ticket that already carries the
		// label must not start a second build.
		for _, c := range p.Changelog.Items {
			if c.Field == "labels" && label(c.To) && !label(c.From) {
				reason = "label " + cfg.TriggerLabel + " added"
			}
			if c.Field == "status" && cfg.TriggerStatus != "" && c.To == cfg.TriggerStatus {
				reason = "moved to " + c.To
			}
		}
	case "comment_created":
		if body := jiraText(p.Comment.Body); strings.Contains(body, t.Bot.Handle) {
			reason, request = "mentioned in a comment", body
		}
	}
	if reason == "" {
		return ignore("jira", "nothing in this event triggers the bot"), nil
	}
	return Event{Source: "jira", Route: "build", Reason: reason, Actor: p.User.DisplayName,
		Repo: p.Issue.repo(t), Ticket: p.Issue.ticket(), Request: request}, nil
}

func fromGitHub(t *Team, payload []byte) (Event, error) {
	type user struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	}
	type note struct {
		Body  string `json:"body"`
		User  user   `json:"user"`
		Assoc string `json:"author_association"`
		State string `json:"state"`
	}
	var p struct {
		Action     string `json:"action"`
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
		Issue *struct {
			Number int              `json:"number"`
			PR     *json.RawMessage `json:"pull_request"`
		} `json:"issue"`
		PullRequest *struct {
			Number int  `json:"number"`
			User   user `json:"user"`
		} `json:"pull_request"`
		Comment *note `json:"comment"`
		Review  *note `json:"review"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return Event{}, err
	}
	n, review := p.Comment, false
	if n == nil {
		n, review = p.Review, true
	}
	if n == nil || (p.Action != "created" && p.Action != "submitted") {
		return ignore("github", "not a new comment or review"), nil
	}
	// The bot must never answer itself, or two bots will talk all night.
	if n.User.Login == t.Bot.Login || n.User.Type == "Bot" {
		return ignore("github", "written by a bot"), nil
	}
	if !slices.Contains(t.Intake.GitHub.Allow, n.Assoc) {
		return ignore("github", n.User.Login+" is "+n.Assoc+", which intake.github.allow does not list"), nil
	}
	ev := Event{Source: "github", Actor: n.User.Login, Repo: p.Repository.FullName}
	switch {
	case p.PullRequest != nil:
		ev.PR = p.PullRequest.Number
	case p.Issue != nil && p.Issue.PR != nil:
		ev.PR = p.Issue.Number
	default:
		return ignore("github", "a comment on an issue, not a pull request"), nil
	}
	_, ask, called := strings.Cut(n.Body, t.Bot.Handle)
	switch {
	case called:
		// GitHub sends pull_request with comments made inside a review thread.
		command(&ev, ask, p.PullRequest != nil && !review)
	case review && t.Intake.GitHub.AutoAddress && p.PullRequest.User.Login == t.Bot.Login && n.State != "approved":
		ev.Route, ev.Reason, ev.Threads = "fix", "review on a pull request the bot opened", true
		ev.Request = strings.TrimSpace(n.Body)
	default:
		return ignore("github", "the bot was not mentioned"), nil
	}
	return ev, nil
}

func fromSlack(t *Team, payload []byte) (Event, error) {
	var p struct {
		Event struct {
			Type    string `json:"type"`
			User    string `json:"user"`
			BotID   string `json:"bot_id"`
			Text    string `json:"text"`
			Channel string `json:"channel"`
			TS      string `json:"ts"`
			Thread  string `json:"thread_ts"`
		} `json:"event"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return Event{}, err
	}
	e := p.Event
	if e.Type != "app_mention" || e.BotID != "" {
		return ignore("slack", "not a mention by a person"), nil
	}
	if !slices.Contains(t.Intake.Slack.Channels, e.Channel) {
		return ignore("slack", "channel "+e.Channel+" is not in intake.slack.channels"), nil
	}
	text := strings.TrimSpace(mention.ReplaceAllString(e.Text, ""))
	ev := Event{Source: "slack", Actor: e.User, Channel: e.Channel, Thread: e.Thread}
	if ev.Thread == "" {
		ev.Thread = e.TS
	}
	if m := prURL.FindStringSubmatch(text); m != nil {
		ev.Repo = m[1]
		ev.PR, _ = strconv.Atoi(m[2])
		command(&ev, slackLink.ReplaceAllString(text, ""), false)
		return ev, nil
	}
	if key := ticketKey.FindString(text); key != "" {
		project, _, _ := strings.Cut(key, "-")
		if !slices.Contains(t.Intake.Jira.Projects, project) {
			return ignore("slack", "project "+project+" is not in intake.jira.projects"), nil
		}
		ev.Route, ev.Reason, ev.Ticket.Key, ev.Request = "build", "asked to build "+key, key, text
		return ev, nil
	}
	return ignore("slack", "no pull request link or ticket key in the message"), nil
}

// command reads what a person wrote after the bot's name. One comment can hold
// several instructions, on their own lines or separated by semicolons:
//
//	fix                      every open finding and review thread
//	fix F1 F3, fix P0        only those
//	fix F1: how              the same, with a word on how to do it
//	decline F2: the reason   settle a finding without changing code
//	review                   look at the change
//
// Without a verb, a mention inside a review thread means "deal with this", and
// anywhere else it means "take a look".
func command(ev *Event, ask string, inThread bool) {
	ask = strings.TrimSpace(strings.TrimLeft(ask, " ,:"))
	ev.Route = "review"
	at := verbs.FindAllStringSubmatchIndex(ask, -1)
	// "decline F2: not now; fix later" is one instruction. A later verb only
	// starts another when it names findings.
	at = slices.DeleteFunc(at, func(m []int) bool { return m[0] > 0 && !pickList.MatchString(ask[m[1]:]) })
	if len(at) == 0 || at[0][0] > 0 {
		if inThread {
			ev.Route, ev.Threads = "fix", true
		} else { // inside a thread, the thread already carries the words
			ev.Request = ask
		}
		ev.Reason = "asked to " + ev.Route
		return
	}
	var said []string
	for i, m := range at {
		end := len(ask)
		if i+1 < len(at) {
			end = at[i+1][0]
		}
		words := strings.TrimSpace(ask[m[1]:end])
		picks := pick.FindAllString(words, -1)
		rest := strings.TrimSpace(pickList.ReplaceAllString(words, ""))
		note := strings.HasPrefix(rest, ":")
		rest = strings.Trim(rest, " .,:;!")
		switch strings.ToLower(ask[m[2]:m[3]]) {
		case "decline", "dismiss":
			if ev.Decline == nil {
				ev.Decline = map[string]string{}
			}
			for _, id := range picks {
				ev.Decline[id] = rest
			}
		case "fix", "address":
			ev.Route = "fix"
			switch {
			case inThread:
				ev.Threads = true
				continue
			case note && pickList.MatchString(words):
				picks = pick.FindAllString(pickList.FindString(words), -1) // the note may name others
				if ev.Notes == nil {
					ev.Notes = map[string]string{}
				}
				for _, id := range picks {
					ev.Notes[id] = rest
				}
				ev.Fix, rest = append(ev.Fix, picks...), ""
			case len(picks) > 0:
				ev.Fix = append(ev.Fix, picks...)
			case rest == "" || strings.EqualFold(rest, "all"):
				ev.FixAll, rest = true, ""
			}
			said = append(said, rest)
		default:
			said = append(said, rest)
		}
	}
	ev.Request = strings.TrimSpace(strings.Join(said, "\n"))
	ev.Reason = "asked to " + ev.Route
	if ev.Route == "review" && len(ev.Decline) > 0 {
		ev.Reason = "told to decline " + strings.Join(slices.Sorted(maps.Keys(ev.Decline)), ", ")
	}
}

type jiraIssue struct {
	Key    string `json:"key"`
	Fields struct {
		Summary     string          `json:"summary"`
		Description json.RawMessage `json:"description"`
		Labels      []string        `json:"labels"`
		Components  []struct {
			Name string `json:"name"`
		} `json:"components"`
	} `json:"fields"`
}

func (i jiraIssue) ticket() Ticket {
	return Ticket{Key: i.Key, Title: i.Fields.Summary, Body: jiraText(i.Fields.Description)}
}

func (i jiraIssue) repo(t *Team) string {
	for _, c := range i.Fields.Components {
		if repo := t.Intake.Jira.Components[c.Name]; repo != "" {
			return repo
		}
	}
	return t.Repo.Default
}

// jiraText reads both shapes Jira sends: a plain string, or an Atlassian
// Document Format tree.
func jiraText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	type node struct {
		Type    string          `json:"type"`
		Text    string          `json:"text"`
		Content json.RawMessage `json:"content"`
	}
	var b strings.Builder
	var walk func(json.RawMessage)
	walk = func(raw json.RawMessage) {
		var nodes []node
		if json.Unmarshal(raw, &nodes) != nil {
			return
		}
		for _, n := range nodes {
			if n.Type == "listItem" {
				b.WriteString("- ")
			}
			b.WriteString(n.Text)
			walk(n.Content)
			if n.Type == "paragraph" || n.Type == "heading" || n.Type == "hardBreak" {
				b.WriteString("\n")
			}
		}
	}
	var root node
	if json.Unmarshal(raw, &root) == nil {
		walk(root.Content)
	}
	return strings.TrimSpace(b.String())
}
