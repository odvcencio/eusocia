package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// remote talks to GitHub, Jira and Slack. The base URLs are fields so tests
// can point them at a local server.
type remote struct {
	github, slack, jira string
	client              *http.Client
}

func newRemote(t *Team) *remote {
	return &remote{github: "https://api.github.com", slack: "https://slack.com/api",
		jira: strings.TrimRight(t.Intake.Jira.URL, "/"), client: &http.Client{Timeout: 30 * time.Second}}
}

func (c *remote) call(ctx context.Context, method, u string, auth func(*http.Request), in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Accept", "application/json")
	auth(req)
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: %s: %s", method, req.URL.Path, resp.Status, clip(string(b), 300))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

func (c *remote) gh(ctx context.Context, method, path string, in, out any) error {
	return c.call(ctx, method, c.github+path, bearer("GITHUB_TOKEN"), in, out)
}

func (c *remote) jiraCall(ctx context.Context, method, path string, in, out any) error {
	return c.call(ctx, method, c.jira+path, func(r *http.Request) {
		r.SetBasicAuth(os.Getenv("JIRA_EMAIL"), os.Getenv("JIRA_API_TOKEN"))
	}, in, out)
}

// slackPost sends one message. Slack reports errors in the body with a 200.
func (c *remote) slackPost(ctx context.Context, channel, thread, text string) error {
	var res struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	msg := map[string]any{"channel": channel, "text": text, "unfurl_links": false}
	if thread != "" {
		msg["thread_ts"] = thread
	}
	if err := c.call(ctx, "POST", c.slack+"/chat.postMessage", bearer("SLACK_BOT_TOKEN"), msg, &res); err != nil {
		return err
	}
	if !res.OK {
		return fmt.Errorf("slack: %s", res.Error)
	}
	return nil
}

func bearer(env string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+os.Getenv(env)) }
}

const threadsQuery = `query($owner:String!,$name:String!,$pr:Int!){repository(owner:$owner,name:$name){pullRequest(number:$pr){
reviewThreads(first:100){nodes{isResolved path line comments(first:50){nodes{databaseId body author{login}}}}}}}}`

// hydrate fills in what the event did not carry: the ticket for a Slack
// request, and the pull request with its open threads and saved ledger.
func (r *Run) hydrate(ctx context.Context, c *remote) error {
	ev := &r.Event
	if r.Fixtures != "" {
		if ev.PR != 0 {
			r.PR = &PullRequest{}
			if err := readJSON(filepath.Join(r.Fixtures, "pr.json"), r.PR); err != nil {
				return err
			}
			last, err := os.ReadFile(filepath.Join(r.Fixtures, "sticky.md"))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			r.PR.StickyRaw = string(last)
		}
		if ev.Ticket.Key != "" && ev.Ticket.Title == "" {
			var i jiraIssue
			if err := readJSON(filepath.Join(r.Fixtures, "ticket.json"), &i); err != nil {
				return err
			}
			ev.Ticket, ev.Repo = i.ticket(), i.repo(r.team)
		}
		return r.restoreLedger()
	}
	if ev.Ticket.Key != "" && ev.Ticket.Title == "" {
		var i jiraIssue
		if err := c.jiraCall(ctx, "GET", "/rest/api/3/issue/"+url.PathEscape(ev.Ticket.Key)+"?fields=summary,description,components", nil, &i); err != nil {
			return err
		}
		ev.Ticket, ev.Repo = i.ticket(), i.repo(r.team)
	}
	if ev.PR == 0 {
		return nil
	}
	var pr struct {
		Title, Body string
		User        struct{ Login string }
		Base, Head  struct {
			Ref  string
			Repo struct {
				FullName string `json:"full_name"`
			}
		}
	}
	path := fmt.Sprintf("/repos/%s/pulls/%d", ev.Repo, ev.PR)
	if err := c.gh(ctx, "GET", path, nil, &pr); err != nil {
		return err
	}
	r.PR = &PullRequest{Number: ev.PR, Title: pr.Title, Body: pr.Body, Author: pr.User.Login,
		Base: pr.Base.Ref, Head: pr.Head.Ref, Fork: pr.Head.Repo.FullName != pr.Base.Repo.FullName}

	owner, name, _ := strings.Cut(ev.Repo, "/")
	var q struct {
		Data struct {
			Repository struct {
				PullRequest struct {
					ReviewThreads struct {
						Nodes []struct {
							IsResolved bool
							Path       string
							Line       int
							Comments   struct {
								Nodes []struct {
									DatabaseID int64 `json:"databaseId"`
									Body       string
									Author     struct{ Login string }
								}
							}
						}
					}
				}
			}
		}
		Errors []struct{ Message string }
	}
	vars := map[string]any{"query": threadsQuery, "variables": map[string]any{"owner": owner, "name": name, "pr": ev.PR}}
	if err := c.gh(ctx, "POST", "/graphql", vars, &q); err != nil {
		return err
	}
	if len(q.Errors) > 0 {
		return fmt.Errorf("github: %s", q.Errors[0].Message)
	}
	bot := strings.TrimSuffix(r.team.Bot.Login, "[bot]")
	for _, n := range q.Data.Repository.PullRequest.ReviewThreads.Nodes {
		cs := n.Comments.Nodes
		// The bot already had the last word here, so wait for a person.
		if n.IsResolved || len(cs) == 0 || cs[len(cs)-1].Author.Login == bot {
			continue
		}
		t := Thread{ID: cs[0].DatabaseID, Path: n.Path, Line: n.Line}
		for _, m := range cs {
			t.Comments = append(t.Comments, m.Author.Login+": "+m.Body)
		}
		r.PR.Threads = append(r.PR.Threads, t)
	}

	var err error
	if r.PR.StickyID, r.PR.StickyRaw, err = c.sticky(ctx, r.team, ev.Repo, ev.PR); err != nil {
		return err
	}
	return r.restoreLedger()
}

// sticky finds the bot's summary comment. Anyone can paste a ledger marker, so
// only the bot's own comment counts.
func (c *remote) sticky(ctx context.Context, t *Team, repo string, pr int) (id int64, body string, err error) {
	for page := 1; ; page++ {
		var comments []struct {
			ID   int64
			Body string
			User struct{ Login string }
		}
		if err := c.gh(ctx, "GET", fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=100&page=%d", repo, pr, page), nil, &comments); err != nil {
			return 0, "", err
		}
		for _, m := range comments {
			if m.User.Login == t.Bot.Login && strings.Contains(m.Body, ledgerMark) {
				id, body = m.ID, m.Body
			}
		}
		if len(comments) < 100 {
			return id, body, nil
		}
	}
}
