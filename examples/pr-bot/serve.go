package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// door is one webhook endpoint: which secret signs it, how, and which header
// identifies a delivery so a retry does not start a second run.
type door struct {
	secretEnv string
	delivery  string
	signed    func(h http.Header, body []byte, secret string, now time.Time) bool
}

var doors = map[string]door{
	"github": {"GITHUB_WEBHOOK_SECRET", "X-GitHub-Delivery", hubSigned("X-Hub-Signature-256")},
	"jira":   {"JIRA_WEBHOOK_SECRET", "X-Atlassian-Webhook-Identifier", hubSigned("X-Hub-Signature")},
	"slack":  {"SLACK_SIGNING_SECRET", "", slackSigned},
}

func hubSigned(header string) func(http.Header, []byte, string, time.Time) bool {
	return func(h http.Header, body []byte, secret string, _ time.Time) bool {
		return hmac.Equal([]byte(h.Get(header)), []byte("sha256="+sign(secret, body)))
	}
}

func slackSigned(h http.Header, body []byte, secret string, now time.Time) bool {
	ts := h.Get("X-Slack-Request-Timestamp")
	sent, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || now.Sub(time.Unix(sent, 0)).Abs() > 5*time.Minute {
		return false
	}
	return hmac.Equal([]byte(h.Get("X-Slack-Signature")), []byte("v0="+sign(secret, []byte("v0:"+ts+":"+string(body)))))
}

func sign(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

// server accepts webhooks, answers at once and runs the recipe one event at a
// time. The inbox directory is the queue, so a restart loses nothing.
type server struct {
	team  *Team
	inbox string
	wake  chan struct{}
	run   func(ctx context.Context, source, event, work string) error
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	for source, d := range doors {
		mux.HandleFunc("POST /"+source, func(w http.ResponseWriter, req *http.Request) { s.receive(w, req, source, d) })
	}
	return mux
}

func (s *server) receive(w http.ResponseWriter, req *http.Request, source string, d door) {
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 5<<20))
	if err != nil {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	secret := os.Getenv(d.secretEnv)
	if secret == "" {
		http.Error(w, d.secretEnv+" is not set", http.StatusServiceUnavailable)
		return
	}
	if !d.signed(req.Header, body, secret, time.Now()) {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	id := req.Header.Get(d.delivery)
	if source == "slack" {
		var p struct {
			Type      string `json:"type"`
			Challenge string `json:"challenge"`
			EventID   string `json:"event_id"`
		}
		if json.Unmarshal(body, &p) == nil && p.Type == "url_verification" {
			fmt.Fprint(w, p.Challenge)
			return
		}
		id = p.EventID
	}
	ev, err := classify(s.team, source, body)
	if err != nil {
		http.Error(w, "unreadable event", http.StatusBadRequest)
		return
	}
	if ev.Route == "ignore" {
		fmt.Fprintln(w, "ignored: "+ev.Reason)
		return
	}
	if id == "" {
		id = sign("id", body)[:16]
	}
	name := filepath.Join(s.inbox, source+"-"+unsafeName.ReplaceAllString(id, "_")+".json")
	for _, seen := range []string{name, name + ".done"} {
		if _, err := os.Stat(seen); err == nil {
			fmt.Fprintln(w, "duplicate delivery")
			return
		}
	}
	if err = os.WriteFile(name+".tmp", body, 0o600); err == nil {
		err = os.Rename(name+".tmp", name)
	}
	if err != nil {
		http.Error(w, "cannot queue", http.StatusInternalServerError)
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
	w.WriteHeader(http.StatusAccepted)
	fmt.Fprintln(w, ev.Route)
}

// drain runs queued events, oldest first, until ctx ends.
func (s *server) drain(ctx context.Context) {
	for {
		for {
			next := s.oldest()
			if next == "" || ctx.Err() != nil {
				break
			}
			base := strings.TrimSuffix(filepath.Base(next), ".json")
			source, _, _ := strings.Cut(base, "-")
			if err := s.run(ctx, source, next, filepath.Join(filepath.Dir(s.inbox), "runs", base)); err != nil {
				log.Printf("%s: %v", base, err)
			}
			if ctx.Err() != nil {
				return // leave it queued for the next start
			}
			if err := os.Rename(next, next+".done"); err != nil {
				log.Printf("%s: %v", base, err)
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		}
	}
}

func (s *server) oldest() (path string) {
	names, _ := filepath.Glob(filepath.Join(s.inbox, "*.json"))
	var first time.Time
	for _, n := range names {
		if info, err := os.Stat(n); err == nil && (path == "" || info.ModTime().Before(first)) {
			path, first = n, info.ModTime()
		}
	}
	return path
}

func serve(ctx context.Context, teamDir, addr, recipe, state, runner, live string) error {
	team, err := LoadTeam(teamDir)
	if err != nil {
		return err
	}
	inbox := filepath.Join(state, "inbox")
	if err := errors.Join(os.MkdirAll(inbox, 0o700), os.MkdirAll(filepath.Join(state, "runs"), 0o700)); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	s := &server{team: team, inbox: inbox, wake: make(chan struct{}, 1)}
	s.run = func(ctx context.Context, source, event, work string) error {
		argv := append(strings.Fields(runner), "run", "--no-cache")
		for k, v := range map[string]string{"team": teamDir, "source": source, "event": event, "work": work, "live": live, "bin": self} {
			argv = append(argv, "--param", k+"="+v)
		}
		cmd := exec.CommandContext(ctx, argv[0], append(argv[1:], recipe)...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return cmd.Run()
	}
	go s.drain(ctx)
	srv := &http.Server{Addr: addr, Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Shutdown(context.WithoutCancel(ctx))
	}()
	log.Printf("%s listens on %s for /github, /jira and /slack", team.Bot.Handle, addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
