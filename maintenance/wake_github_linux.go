//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type githubPollState struct {
	LastSuccess time.Time `json:"last_success"`
	Initialized bool      `json:"initialized"`
	Watermark   time.Time `json:"watermark"`
	NextRequest time.Time `json:"next_request"`
	Page        int       `json:"page"`
	BatchMax    time.Time `json:"batch_max"`
	Failures    int       `json:"failures"`
}

type githubIssue struct {
	Number    int64           `json:"number"`
	Title     string          `json:"title"`
	PR        json.RawMessage `json:"pull_request"`
	State     string          `json:"state"`
	Body      string          `json:"body"`
	UpdatedAt time.Time       `json:"updated_at"`
}

func watchGitHub(ctx context.Context) {
	for ctx.Err() == nil {
		next, err := pollGitHub(ctx, time.Now())
		if err != nil {
			log.Printf("GitHub hooks: %v", err)
		}
		wait := 5 * time.Minute
		if d := time.Until(next); d > 0 && d < wait {
			wait = d
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func pollGitHub(ctx context.Context, now time.Time) (time.Time, error) {
	cfg, err := readHooks()
	if err != nil {
		return now.Add(time.Minute), err
	}
	if !cfg.GitHub || cfg.Sources["github"] == "" {
		return now.Add(30 * time.Second), nil
	}

	path := wakeDir + "/github.json"
	var st githubPollState
	if err := readJSON(path, &st); err != nil {
		if !os.IsNotExist(err) {
			return now.Add(time.Minute), err
		}
	}
	if !st.Initialized {
		st.Initialized, st.Watermark = true, now.UTC().Truncate(time.Second)
	}
	if now.Before(st.NextRequest) {
		return st.NextRequest, nil
	}

	if st.Page < 1 {
		st.Page = 1
	}
	st.NextRequest = now.Add(5 * time.Minute)
	if err := durableWrite(path, st); err != nil {
		return now.Add(time.Minute), err
	}
	fail := func(cause error) (time.Time, error) {
		st.Failures++
		shift := st.Failures
		if shift > 4 {
			shift = 4
		}
		st.NextRequest = now.Add(5 * time.Minute * time.Duration(1<<shift))
		_ = durableWrite(path, st)
		return st.NextRequest, cause
	}

	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	since := st.Watermark.Add(-time.Second).UTC().Format(time.RFC3339)
	u, _ := url.Parse("https://api.github.com/repos/odvcencio/eusocia/issues")
	q := u.Query()
	q.Set("state", "all")
	q.Set("sort", "updated")
	q.Set("direction", "asc")
	q.Set("per_page", "100")
	q.Set("page", strconv.Itoa(st.Page))
	q.Set("since", since)
	u.RawQuery = q.Encode()
	cmd := exec.CommandContext(ctx, "gh", "api", "--hostname", "github.com", "--method", "GET", u.RequestURI())
	data, err := cmd.Output()
	if err != nil {
		return fail(fmt.Errorf("read GitHub issue updates: %w", err))
	}
	var issues []githubIssue
	if err := json.Unmarshal(data, &issues); err != nil {
		return fail(err)
	}
	for _, issue := range issues {
		updated := issue.UpdatedAt.UTC()
		if issue.Number <= 0 || updated.IsZero() || updated.Before(st.Watermark) {
			continue
		}
		id := strconv.FormatInt(issue.Number, 10) + ":" + updated.Format(time.RFC3339Nano)
		kind := "issue"
		if len(issue.PR) > 0 && string(issue.PR) != "null" {
			kind = "pull request"
		}
		body := clipHookText(fmt.Sprintf("GitHub %s %s #%d\nTitle: %s\n\n%s", issue.State, kind, issue.Number, issue.Title, issue.Body), 4096)
		if err := submitHook("github", id, strings.NewReader(body)); err != nil {
			return fail(err)
		}
		if updated.After(st.BatchMax) {
			st.BatchMax = updated
		}
	}
	st.Failures = 0
	st.LastSuccess = now.UTC()
	// Seek by timestamp instead of using moving offsets. Page only
	// when more than a full page shares the same timestamp.
	if len(issues) == 100 && !st.BatchMax.After(st.Watermark) {
		st.Page++
	} else {
		if st.BatchMax.Before(st.Watermark) {
			st.BatchMax = st.Watermark
		}
		st.Watermark = st.BatchMax
		st.BatchMax = time.Time{}
		st.Page = 0
	}
	if err := durableWrite(path, st); err != nil {
		return st.NextRequest, err
	}
	return st.NextRequest, nil
}

func clipHookText(s string, limit int) string {
	for len(s) > limit {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}
