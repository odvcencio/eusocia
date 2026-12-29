package main

import (
	"os"
	"strings"
	"testing"
)

func payments(t *testing.T) *Team {
	t.Helper()
	team, err := LoadTeam("teams/payments")
	if err != nil {
		t.Fatal(err)
	}
	return team
}

func TestClassifyFixtures(t *testing.T) {
	for file, want := range map[string]Event{
		"jira-label":            {Source: "jira", Route: "build", Repo: "acme/ledger", Ticket: Ticket{Key: "PAY-142"}},
		"github-review-comment": {Source: "github", Route: "review", Repo: "acme/ledger", PR: 57},
		"github-fix-comment":    {Source: "github", Route: "fix", Repo: "acme/ledger", PR: 57},
		"slack-review":          {Source: "slack", Route: "review", Repo: "acme/ledger", PR: 57, Thread: "1797980400.000100"},
		"slack-build":           {Source: "slack", Route: "build", Ticket: Ticket{Key: "PAY-142"}, Thread: "1797980450.000150"},
	} {
		t.Run(file, func(t *testing.T) {
			body, err := os.ReadFile("testdata/events/" + file + ".json")
			if err != nil {
				t.Fatal(err)
			}
			got, err := classify(payments(t), "auto", body)
			if err != nil {
				t.Fatal(err)
			}
			if got.Source != want.Source || got.Route != want.Route || got.Repo != want.Repo || got.PR != want.PR || got.Ticket.Key != want.Ticket.Key || got.Thread != want.Thread {
				t.Errorf("got %+v", got)
			}
		})
	}
}

func TestClassifyGitHub(t *testing.T) {
	comment := func(body, assoc, login, kind string) string {
		return `{"action":"created","repository":{"full_name":"acme/ledger"},"issue":{"number":7,"pull_request":{}},"comment":{"body":"` + body + `","author_association":"` + assoc + `","user":{"login":"` + login + `","type":"` + kind + `"}}}`
	}
	thread := strings.Replace(comment("@paybot can you handle this?", "MEMBER", "sam", "User"), `"issue":{"number":7,"pull_request":{}}`, `"pull_request":{"number":7,"user":{"login":"sam"}}`, 1)
	review := func(author, state string) string {
		return `{"action":"submitted","repository":{"full_name":"acme/ledger"},"pull_request":{"number":7,"user":{"login":"` + author + `"}},"review":{"state":"` + state + `","body":"see threads","author_association":"MEMBER","user":{"login":"sam","type":"User"}}}`
	}
	for _, tc := range []struct{ name, payload, route, request string }{
		{"review with a focus", comment("@paybot review the rounding", "MEMBER", "sam", "User"), "review", "the rounding"},
		{"fix with words", comment("@paybot fix: handle zero", "MEMBER", "sam", "User"), "fix", "handle zero"},
		{"no mention", comment("nice", "MEMBER", "sam", "User"), "ignore", ""},
		{"a stranger", comment("@paybot review", "NONE", "eve", "User"), "ignore", ""},
		{"the bot itself", comment("@paybot review", "MEMBER", "paybot[bot]", "Bot"), "ignore", ""},
		{"another bot", comment("@paybot review", "MEMBER", "other", "Bot"), "ignore", ""},
		{"inside a thread", thread, "fix", ""},
		{"a review on the bot's PR", review("paybot[bot]", "changes_requested"), "fix", "see threads"},
		{"an approval on the bot's PR", review("paybot[bot]", "approved"), "ignore", ""},
		{"a review on a person's PR", review("sam", "changes_requested"), "ignore", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := classify(payments(t), "auto", []byte(tc.payload))
			if err != nil || got.Route != tc.route || got.Request != tc.request {
				t.Errorf("got %+v, %v", got, err)
			}
		})
	}
}

func TestDeclineKeepsReason(t *testing.T) {
	ev := Event{}
	command(&ev, " decline F2 F10: intentional; see the ticket", false)
	if ev.Route != "review" || len(ev.Decline) != 2 || ev.Decline["F10"] != "intentional; see the ticket" {
		t.Errorf("got %+v", ev)
	}
}

func TestJiraIgnoresUnrelatedEdits(t *testing.T) {
	for name, payload := range map[string]string{
		"label already there": `{"webhookEvent":"jira:issue_updated","issue":{"key":"PAY-1"},"changelog":{"items":[{"field":"labels","fromString":"bot","toString":"bot urgent"}]}}`,
		"other project":       `{"webhookEvent":"jira:issue_created","issue":{"key":"HR-1","fields":{"labels":["bot"]}}}`,
	} {
		if got, err := classify(payments(t), "auto", []byte(payload)); err != nil || got.Route != "ignore" {
			t.Errorf("%s: got %+v, %v", name, got, err)
		}
	}
}

func TestJiraDocumentFormat(t *testing.T) {
	adf := `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Add "},{"type":"text","text":"it."}]},{"type":"bulletList","content":[{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"one"}]}]}]}]}`
	if got := jiraText([]byte(adf)); got != "Add it.\n- one" {
		t.Errorf("got %q", got)
	}
}
