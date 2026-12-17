package serve

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/runui"
	"github.com/odvcencio/eusocia/target/local"
)

type WatchRule struct {
	Path     string
	Workflow string
}

type Options struct {
	Dir                   string
	Files                 []string
	RunsDir               string
	HistoryDir            string
	HistoryBackend        string
	LocalOpts             local.LocalOptions
	Visibility            runui.Visibility
	WebhookAddr           string
	WebhookSecret         string
	AllowUnsignedLoopback bool
	MaxConcurrent         int
	RecoverInterval       time.Duration
	AutoRecoverCrashed    bool
	Watches               []WatchRule
	UIEnabled             bool
	UIPort                int
}

type watchMeta struct {
	exists          bool
	size            int64
	modTimeUnixNano int64
	initialized     bool
}

type Server struct {
	center         *runui.ControlCenter
	store          *journal.Store
	opts           Options
	dispatchMu     sync.Mutex
	maxConcurrent  int
	dispatched     atomic.Int64
	recovered      atomic.Int64
	watchTriggered atomic.Int64
	watchState     map[string]watchMeta
	replayMu       sync.Mutex
	replaySeen     map[string]time.Time
	handlerOnce    sync.Once
	handler        http.Handler
}

func New(ctx context.Context, opts Options) (*Server, error) {
	if opts.MaxConcurrent <= 0 {
		opts.MaxConcurrent = 4
	}
	if opts.RecoverInterval <= 0 {
		opts.RecoverInterval = 5 * time.Second
	}
	if opts.WebhookAddr != "" && strings.TrimSpace(opts.WebhookSecret) == "" && !opts.AllowUnsignedLoopback {
		return nil, errors.New("serve: webhook secret is required")
	}
	center, err := runui.NewControlCenter(ctx, runui.ControlOptions{
		Dir: opts.Dir, Files: opts.Files, RunsDir: opts.RunsDir,
		HistoryDir: opts.HistoryDir, HistoryBackend: opts.HistoryBackend,
		LocalOpts: opts.LocalOpts, Visibility: opts.Visibility,
	})
	if err != nil {
		return nil, err
	}
	store, err := journal.NewStore(center.RunsDir())
	if err != nil {
		return nil, err
	}
	return &Server{center: center, store: store, opts: opts, maxConcurrent: opts.MaxConcurrent, watchState: make(map[string]watchMeta), replaySeen: make(map[string]time.Time)}, nil
}

func (s *Server) ControlCenter() *runui.ControlCenter { return s.center }

func (s *Server) RecoverOnce(ctx context.Context) (int, error) {
	candidates, err := s.store.ScanRecoverable(time.Now().UTC(), journal.ProcessAlive)
	if err != nil {
		return 0, err
	}
	resumed := 0
	for _, c := range candidates {
		switch c.Reason {
		case journal.ReasonTimerDue, journal.ReasonApprovalDecide, journal.ReasonSignalReceived:
		case journal.ReasonCrashedPID:
			if !s.opts.AutoRecoverCrashed {
				continue
			}
		default:
			continue
		}
		if err := ctx.Err(); err != nil {
			return resumed, err
		}
		if err := s.center.ResumeRun(c.RunID); err == nil {
			resumed++
			s.recovered.Add(1)
		}
	}
	return resumed, nil
}

func (s *Server) PollWatchesOnce() int {
	triggered := 0
	for _, rule := range s.opts.Watches {
		path := rule.Path
		if !filepath.IsAbs(path) {
			path = filepath.Join(s.opts.Dir, path)
		}
		info, err := os.Stat(path)
		meta := watchMeta{initialized: true}
		if err == nil {
			meta.exists, meta.size, meta.modTimeUnixNano = true, info.Size(), info.ModTime().UnixNano()
		}
		prev, ok := s.watchState[rule.Path]
		s.watchState[rule.Path] = meta
		if !ok || !prev.initialized {
			continue
		}
		if prev.exists == meta.exists && prev.size == meta.size && prev.modTimeUnixNano == meta.modTimeUnixNano {
			continue
		}
		if !meta.exists {
			continue
		}
		if s.launchWorkflow(rule.Workflow) {
			triggered++
			s.watchTriggered.Add(1)
		}
	}
	return triggered
}

func (s *Server) launchWorkflow(workflow string) bool {
	s.dispatchMu.Lock()
	defer s.dispatchMu.Unlock()
	ov, err := s.center.Overview()
	if err != nil || ov.ActiveRuns >= s.maxConcurrent {
		return false
	}
	_, err = s.center.Launch(runui.DispatchRequest{Mode: "workspace", Environment: workflow})
	if err != nil {
		return false
	}
	s.dispatched.Add(1)
	return true
}

type webhookRequest struct {
	Params      map[string]string `json:"params"`
	TargetNodes []string          `json:"target_nodes"`
	FromNodes   []string          `json:"from_nodes"`
	NoCache     bool              `json:"no_cache"`
}

type signalRequest struct {
	Payload string `json:"payload"`
}

func (s *Server) Handler() http.Handler {
	s.handlerOnce.Do(func() {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ov, err := s.center.Overview()
		if err != nil {
			http.Error(w, "cannot read control center", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "ok", "active_runs": ov.ActiveRuns, "workflows": ov.WorkflowCount,
			"dispatched_total": s.dispatched.Load(), "recovered_total": s.recovered.Load(),
			"watch_triggered_total": s.watchTriggered.Load(),
		})
		})
		mux.HandleFunc("POST /hooks/{workflow...}", s.handleHook)
		mux.HandleFunc("POST /signals/{run_id}/{signal_name}", s.handleSignal)
		s.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			mux.ServeHTTP(w, r)
		})
	})
	return s.handler
}

func (s *Server) handleHook(w http.ResponseWriter, r *http.Request) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	if !s.verifySignature(r, body) {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var req webhookRequest
	if len(strings.TrimSpace(string(body))) != 0 {
		if err := decodeStrict(body, &req); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
	}
	workflow := strings.Trim(strings.TrimPrefix(r.URL.Path, "/hooks/"), "/")
	if workflow == "" {
		http.NotFound(w, r)
		return
	}
	s.dispatchMu.Lock()
	defer s.dispatchMu.Unlock()
	ov, err := s.center.Overview()
	if err != nil {
		http.Error(w, "cannot read control center", http.StatusServiceUnavailable)
		return
	}
	if ov.ActiveRuns >= s.maxConcurrent {
		w.Header().Set("Retry-After", "5")
		http.Error(w, "too many active runs", http.StatusTooManyRequests)
		return
	}
	res, err := s.center.Launch(runui.DispatchRequest{Mode: "workspace", Environment: workflow, Params: req.Params, TargetNodes: req.TargetNodes, FromNodes: req.FromNodes, NoCache: req.NoCache})
	if err != nil {
		http.Error(w, "workflow could not be launched", http.StatusBadRequest)
		return
	}
	s.dispatched.Add(1)
	writeJSON(w, http.StatusAccepted, res)
}

func (s *Server) handleSignal(w http.ResponseWriter, r *http.Request) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	if !s.verifySignature(r, body) {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var req signalRequest
	if len(strings.TrimSpace(string(body))) != 0 {
		if err := decodeStrict(body, &req); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
	}
	runID, signalName := r.PathValue("run_id"), r.PathValue("signal_name")
	if strings.TrimSpace(runID) == "" || strings.TrimSpace(signalName) == "" {
		http.NotFound(w, r)
		return
	}
	if err := s.center.RecordSignal(runID, signalName, req.Payload); err != nil {
		http.Error(w, "signal could not be recorded", http.StatusNotFound)
		return
	}
	_, _ = s.RecoverOnce(r.Context())
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true, "run_id": runID, "signal": signalName})
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 65537))
	if err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return nil, false
	}
	if len(body) > 65536 {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return nil, false
	}
	return body, true
}

func decodeStrict(body []byte, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("unexpected trailing JSON")
	}
	return nil
}

func (s *Server) verifySignature(r *http.Request, body []byte) bool {
	secret := strings.TrimSpace(s.opts.WebhookSecret)
	if secret == "" && s.opts.AllowUnsignedLoopback {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		ip := net.ParseIP(host)
		return err == nil && ip != nil && ip.IsLoopback()
	}
	provided := r.Header.Get("X-Eusocia-Signature")
	if !strings.HasPrefix(provided, "sha256=") || secret == "" {
		return false
	}
	supplied, err := hex.DecodeString(strings.TrimPrefix(provided, "sha256="))
	if err != nil || len(supplied) != sha256.Size {
		return false
	}
	timestamp := r.Header.Get("X-Eusocia-Timestamp")
	if timestamp != "" {
		parsed, err := time.Parse(time.RFC3339, timestamp)
		if err != nil || time.Since(parsed) > 5*time.Minute || time.Until(parsed) > 5*time.Minute {
			return false
		}
	}
	mac := hmac.New(sha256.New, []byte(secret))
	if timestamp != "" {
		_, _ = mac.Write([]byte(timestamp + "\n"))
	}
	_, _ = mac.Write([]byte(r.Method + "\n" + r.URL.Path + "\n"))
	_, _ = mac.Write(body)
	if subtle.ConstantTimeCompare(supplied, mac.Sum(nil)) != 1 {
		return false
	}
	if timestamp != "" {
		return s.recordSignedRequest(timestamp + "\x00" + r.Method + "\x00" + r.URL.Path + "\x00" + hex.EncodeToString(supplied))
	}
	return true
}

const (
	webhookReplayWindow     = 5 * time.Minute
	webhookReplayCacheLimit = 4096
)

func (s *Server) recordSignedRequest(key string) bool {
	now := time.Now().UTC()
	s.replayMu.Lock()
	defer s.replayMu.Unlock()
	if s.replaySeen == nil {
		s.replaySeen = make(map[string]time.Time)
	}
	for k, exp := range s.replaySeen {
		if !exp.After(now) {
			delete(s.replaySeen, k)
		}
	}
	if exp, exists := s.replaySeen[key]; exists && exp.After(now) {
		return false
	}
	for len(s.replaySeen) >= webhookReplayCacheLimit {
		var oldestKey string
		var oldestExp time.Time
		for k, exp := range s.replaySeen {
			if oldestKey == "" || exp.Before(oldestExp) {
				oldestKey = k
				oldestExp = exp
			}
		}
		if oldestKey == "" {
			break
		}
		delete(s.replaySeen, oldestKey)
	}
	s.replaySeen[key] = now.Add(webhookReplayWindow)
	return true
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (s *Server) newHTTPServer() *http.Server {
	return &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
}

func (s *Server) Run(ctx context.Context, out io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if out == nil {
		out = io.Discard
	}
	errCh := make(chan error, 2)
	var wg sync.WaitGroup
	recovery := time.NewTicker(s.opts.RecoverInterval)
	defer recovery.Stop()
	var watches *time.Ticker
	if len(s.opts.Watches) > 0 {
		watches = time.NewTicker(time.Second)
		defer watches.Stop()
	}
	var listener net.Listener
	var err error
	if s.opts.WebhookAddr != "" {
		listener, err = net.Listen("tcp", s.opts.WebhookAddr)
		if err != nil {
			return err
		}
	}
	uiCtx, cancelUI := context.WithCancel(ctx)
	defer cancelUI()
	if s.opts.UIEnabled {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := runui.Listen(uiCtx, s.center, s.opts.UIPort, out); err != nil && uiCtx.Err() == nil {
				errCh <- err
			}
		}()
	}
	var httpServer *http.Server
	if listener != nil {
		httpServer = s.newHTTPServer()
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}()
	}
	var runErr error
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case err := <-errCh:
			runErr = err
			break loop
		case <-recovery.C:
			_, _ = s.RecoverOnce(ctx)
		case <-watchChannel(watches):
			s.PollWatchesOnce()
		}
	}
	if httpServer != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = httpServer.Shutdown(shutdownCtx)
		cancel()
	}
	cancelUI()
	wg.Wait()
	if ctx.Err() != nil && runErr == nil {
		return nil
	}
	return runErr
}

func watchChannel(t *time.Ticker) <-chan time.Time {
	if t == nil {
		return nil
	}
	return t.C
}

var _ http.Handler = (*Server)(nil)

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.Handler().ServeHTTP(w, r) }
