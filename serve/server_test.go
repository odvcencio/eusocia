package serve

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/odvcencio/eusocia/runui"
)

func signPayload(secret, method, path, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	if timestamp != "" {
		_, _ = mac.Write([]byte(timestamp + "\n"))
	}
	_, _ = mac.Write([]byte(method + "\n" + path + "\n"))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func setupServeFixture(t *testing.T, optsFn func(*Options)) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	wf1 := filepath.Join(dir, "fast.eus")
	wf1Src := `param msg: string = "hi"

pipeline "fast" {
  exec "say" {
    argv = ["echo", msg]
  }
}`
	wf2 := filepath.Join(dir, "signal.eus")
	wf2Src := `pipeline "sigpipe" {
  pause "wait_sig" {
    signal = "go"
    message = "waiting for go signal"
  }
  exec "after_sig" {
    after wait_sig
    argv = ["touch", "signaled.ok"]
  }
}`
	wfSlow := filepath.Join(dir, "slow.eus")
	wfSlowSrc := `pipeline "slow" {
  exec "sleepy" {
    argv = ["sleep", "0.25"]
  }
}`
	for path, content := range map[string]string{wf1: wf1Src, wf2: wf2Src, wfSlow: wfSlowSrc} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	opts := Options{
		Dir:            dir,
		HistoryBackend: "json",
		WebhookSecret:  "topsecret",
		MaxConcurrent:  4,
	}
	if optsFn != nil {
		optsFn(&opts)
	}
	srv, err := New(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	// A run that is still writing would make removing the directory fail.
	t.Cleanup(srv.center.Wait)
	return srv, dir
}

func waitServeRun(t *testing.T, srv *Server, runID, wantStatus string) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for {
		ov, err := srv.ControlCenter().Overview()
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range ov.Runs {
			if r.RunID == runID && r.Status == wantStatus {
				if wantStatus == "running" || ov.ActiveRuns == 0 {
					return
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for run %s status=%s", runID, wantStatus)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestServerFailClosedWithoutSecret(t *testing.T) {
	_, err := New(t.Context(), Options{
		Dir:         t.TempDir(),
		WebhookAddr: "127.0.0.1:0",
	})
	if err == nil {
		t.Fatal("expected New to fail closed when WebhookAddr is set without WebhookSecret")
	}
}

func TestServerHMACReplayAndTimestamp(t *testing.T) {
	srv, _ := setupServeFixture(t, nil)
	h := srv.Handler()
	body := []byte(`{}`)
	req := httptest.NewRequest("POST", "/hooks/fast.eus", strings.NewReader(string(body)))
	req.Header.Set("X-Eusocia-Signature", signPayload("topsecret", "POST", "/hooks/slow.eus", "", body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("cross-path replay status = %d, want 401", rec.Code)
	}
	stale := time.Now().Add(-6 * time.Minute).UTC().Format(time.RFC3339)
	req = httptest.NewRequest("POST", "/hooks/fast.eus", strings.NewReader(string(body)))
	req.Header.Set("X-Eusocia-Timestamp", stale)
	req.Header.Set("X-Eusocia-Signature", signPayload("topsecret", "POST", "/hooks/fast.eus", stale, body))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("stale timestamp status = %d, want 401", rec.Code)
	}
}

func TestServerBindFailureDoesNotStartUI(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	srv, _ := setupServeFixture(t, func(o *Options) {
		o.WebhookAddr = listener.Addr().String()
		o.UIEnabled = true
	})
	if err := srv.Run(t.Context(), nil); err == nil {
		t.Fatal("Run succeeded despite occupied webhook address")
	}
}

func TestServerWebhookHMACHealthAndConcurrency(t *testing.T) {
	srv, _ := setupServeFixture(t, func(o *Options) {
		o.MaxConcurrent = 1
	})
	h := srv.Handler()

	// Missing signature rejected with 401.
	reqBad := httptest.NewRequest("POST", "/hooks/fast.eus", strings.NewReader(`{}`))
	recBad := httptest.NewRecorder()
	h.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for missing signature, got %d", recBad.Code)
	}

	// Wrong signature rejected with 401.
	body := []byte(`{"params":{"msg":"webhook"}}`)
	reqWrong := httptest.NewRequest("POST", "/hooks/fast.eus", strings.NewReader(string(body)))
	reqWrong.Header.Set("X-Eusocia-Signature", signPayload("wrong", "POST", "/hooks/fast.eus", "", body))
	recWrong := httptest.NewRecorder()
	h.ServeHTTP(recWrong, reqWrong)
	if recWrong.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid signature, got %d", recWrong.Code)
	}

	// Timestamp-less valid HMAC rejected with 401.
	ts := time.Now().UTC().Format(time.RFC3339)
	reqNoTS := httptest.NewRequest("POST", "/hooks/fast.eus", strings.NewReader(string(body)))
	reqNoTS.Header.Set("X-Eusocia-Signature", signPayload("topsecret", "POST", "/hooks/fast.eus", "", body))
	recNoTS := httptest.NewRecorder()
	h.ServeHTTP(recNoTS, reqNoTS)
	if recNoTS.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for missing timestamp, got %d", recNoTS.Code)
	}

	// Signed launch of slow.eus fills MaxConcurrent=1.
	reqSlow := httptest.NewRequest("POST", "/hooks/slow.eus", strings.NewReader(`{}`))
	reqSlow.Header.Set("X-Eusocia-Timestamp", ts)
	reqSlow.Header.Set("X-Eusocia-Signature", signPayload("topsecret", "POST", "/hooks/slow.eus", ts, []byte(`{}`)))
	recSlow := httptest.NewRecorder()
	h.ServeHTTP(recSlow, reqSlow)
	if recSlow.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for slow.eus, got %d: %s", recSlow.Code, recSlow.Body.String())
	}

	// Concurrent second hook rejected with 429 Retry-After: 5.
	reqBusy := httptest.NewRequest("POST", "/hooks/fast.eus", strings.NewReader(string(body)))
	reqBusy.Header.Set("X-Eusocia-Timestamp", ts)
	reqBusy.Header.Set("X-Eusocia-Signature", signPayload("topsecret", "POST", "/hooks/fast.eus", ts, body))
	recBusy := httptest.NewRecorder()
	h.ServeHTTP(recBusy, reqBusy)
	if recBusy.Code != http.StatusTooManyRequests || recBusy.Header().Get("Retry-After") != "5" {
		t.Fatalf("expected 429 with Retry-After=5, got %d (%q)", recBusy.Code, recBusy.Header().Get("Retry-After"))
	}

	var launched runui.LaunchResponse
	_ = json.Unmarshal(recSlow.Body.Bytes(), &launched)
	waitServeRun(t, srv, launched.RunID, "ok")

	// After completion, signed hook with fresh timestamp succeeds.
	ts2 := time.Now().UTC().Add(time.Second).Format(time.RFC3339)
	reqOK := httptest.NewRequest("POST", "/hooks/fast.eus", strings.NewReader(string(body)))
	reqOK.Header.Set("X-Eusocia-Timestamp", ts2)
	reqOK.Header.Set("X-Eusocia-Signature", signPayload("topsecret", "POST", "/hooks/fast.eus", ts2, body))
	recOK := httptest.NewRecorder()
	h.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusAccepted {
		t.Fatalf("expected 202 after slot freed, got %d: %s", recOK.Code, recOK.Body.String())
	}
	var launchedFast runui.LaunchResponse
	_ = json.Unmarshal(recOK.Body.Bytes(), &launchedFast)
	waitServeRun(t, srv, launchedFast.RunID, "ok")

	// Health check reports counters cleanly.
	recHealth := httptest.NewRecorder()
	h.ServeHTTP(recHealth, httptest.NewRequest("GET", "/healthz", nil))
	if recHealth.Code != http.StatusOK || !strings.Contains(recHealth.Body.String(), `"dispatched_total":2`) {
		t.Fatalf("unexpected /healthz (%d): %s", recHealth.Code, recHealth.Body.String())
	}
}

func TestServerSignalAndWatchTrigger(t *testing.T) {
	srv, dir := setupServeFixture(t, func(o *Options) {
		o.Watches = []WatchRule{{Path: "trigger.txt", Workflow: "fast.eus"}}
	})
	watchFile := filepath.Join(dir, "trigger.txt")
	if err := os.WriteFile(watchFile, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}

	// First poll seeds baseline without firing.
	if got := srv.PollWatchesOnce(); got != 0 {
		t.Fatalf("expected baseline poll=0, got %d", got)
	}
	time.Sleep(15 * time.Millisecond)
	if err := os.WriteFile(watchFile, []byte("v2-changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := srv.PollWatchesOnce(); got != 1 {
		t.Fatalf("expected changed watch poll=1, got %d", got)
	}

	// Launch signal-paused workflow and wake it via signed POST /signals/{run_id}/{signal}.
	h := srv.Handler()
	ts := time.Now().UTC().Format(time.RFC3339)
	reqSig := httptest.NewRequest("POST", "/hooks/signal.eus", strings.NewReader(`{}`))
	reqSig.Header.Set("X-Eusocia-Timestamp", ts)
	reqSig.Header.Set("X-Eusocia-Signature", signPayload("topsecret", "POST", "/hooks/signal.eus", ts, []byte(`{}`)))
	recSig := httptest.NewRecorder()
	h.ServeHTTP(recSig, reqSig)
	if recSig.Code != http.StatusAccepted {
		t.Fatalf("expected 202 launching signal.eus, got %d", recSig.Code)
	}
	var launched runui.LaunchResponse
	_ = json.Unmarshal(recSig.Body.Bytes(), &launched)
	waitServeRun(t, srv, launched.RunID, "waiting")

	sigBody := []byte(`{"payload":"approved"}`)
	reqWake := httptest.NewRequest("POST", "/signals/"+launched.RunID+"/go", strings.NewReader(string(sigBody)))
	reqWake.Header.Set("X-Eusocia-Timestamp", ts)
	reqWake.Header.Set("X-Eusocia-Signature", signPayload("topsecret", "POST", "/signals/"+launched.RunID+"/go", ts, sigBody))
	recWake := httptest.NewRecorder()
	h.ServeHTTP(recWake, reqWake)
	if recWake.Code != http.StatusAccepted {
		t.Fatalf("expected 202 on signal wake, got %d: %s", recWake.Code, recWake.Body.String())
	}
	waitServeRun(t, srv, launched.RunID, "ok")
	if _, err := os.Stat(filepath.Join(dir, "signaled.ok")); err != nil {
		t.Fatalf("expected downstream signaled step output: %v", err)
	}
}

func TestWebhookSecurityHeadersAndReplayDedup(t *testing.T) {
	srv, _ := setupServeFixture(t, nil)
	h := srv.Handler()

	recHealth := httptest.NewRecorder()
	h.ServeHTTP(recHealth, httptest.NewRequest("GET", "/healthz", nil))
	if recHealth.Code != http.StatusOK {
		t.Fatalf("expected /healthz 200, got %d", recHealth.Code)
	}
	for hdr, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"Cache-Control":          "no-store",
		"Referrer-Policy":        "no-referrer",
	} {
		if got := recHealth.Header().Get(hdr); got != want {
			t.Fatalf("header %s = %q, want %q", hdr, got, want)
		}
	}

	ts := time.Now().UTC().Format(time.RFC3339)
	body := []byte(`{"params":{"msg":"once"}}`)
	sig := signPayload("topsecret", "POST", "/hooks/fast.eus", ts, body)

	req1 := httptest.NewRequest("POST", "/hooks/fast.eus", strings.NewReader(string(body)))
	req1.Header.Set("X-Eusocia-Timestamp", ts)
	req1.Header.Set("X-Eusocia-Signature", sig)
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusAccepted {
		t.Fatalf("expected first signed webhook 202, got %d: %s", rec1.Code, rec1.Body.String())
	}

	req2 := httptest.NewRequest("POST", "/hooks/fast.eus", strings.NewReader(string(body)))
	req2.Header.Set("X-Eusocia-Timestamp", ts)
	req2.Header.Set("X-Eusocia-Signature", sig)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("expected replayed timestamped webhook 401, got %d", rec2.Code)
	}
	if rec2.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected nosniff security header on rejected response")
	}

	upperSig := "sha256=" + strings.ToUpper(strings.TrimPrefix(sig, "sha256="))
	req3 := httptest.NewRequest("POST", "/hooks/fast.eus", strings.NewReader(string(body)))
	req3.Header.Set("X-Eusocia-Timestamp", ts)
	req3.Header.Set("X-Eusocia-Signature", upperSig)
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusUnauthorized {
		t.Fatalf("expected uppercase hex replayed webhook 401, got %d", rec3.Code)
	}
}

func TestHTTPServerTimeoutsAndMaxHeaders(t *testing.T) {
	srv, _ := setupServeFixture(t, nil)
	httpSrv := srv.newHTTPServer()
	if httpSrv.ReadHeaderTimeout != 5*time.Second || httpSrv.ReadTimeout != 10*time.Second || httpSrv.WriteTimeout != 30*time.Second {
		t.Fatalf("unexpected server read/write timeouts: %+v", httpSrv)
	}
	if httpSrv.IdleTimeout != 60*time.Second {
		t.Fatalf("IdleTimeout = %v, want 60s", httpSrv.IdleTimeout)
	}
	if httpSrv.MaxHeaderBytes != 1<<20 {
		t.Fatalf("MaxHeaderBytes = %d, want %d", httpSrv.MaxHeaderBytes, 1<<20)
	}
}
