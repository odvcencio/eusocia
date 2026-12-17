package runui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestControlAPIHardeningCSRFAndTrailingJSON(t *testing.T) {
	dir := t.TempDir()
	wf := filepath.Join(dir, "ok.eus")
	src := `pipeline "ok" {
  exec "say" {
    argv = ["echo", "hi"]
  }
}`
	if err := os.WriteFile(wf, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	cc, err := NewControlCenter(t.Context(), ControlOptions{Dir: dir, HistoryBackend: "json"})
	if err != nil {
		t.Fatalf("NewControlCenter: %v", err)
	}
	h := Surface{Role: "operator"}.Handler(cc, "127.0.0.1:9090", "/ui/")

	reqCSRF := httptest.NewRequest("POST", "/ui/api/check", strings.NewReader(`{"mode":"workspace","environment":"ok.eus"}`))
	reqCSRF.Host = "127.0.0.1:9090"
	reqCSRF.Header.Set("Sec-Fetch-Site", "Cross-Site")
	recCSRF := httptest.NewRecorder()
	h.ServeHTTP(recCSRF, reqCSRF)
	if recCSRF.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for Sec-Fetch-Site: Cross-Site, got %d", recCSRF.Code)
	}

	reqTrail := httptest.NewRequest("POST", "/ui/api/check", strings.NewReader(`{"mode":"workspace","environment":"ok.eus"}{"extra":1}`))
	reqTrail.Host = "127.0.0.1:9090"
	recTrail := httptest.NewRecorder()
	h.ServeHTTP(recTrail, reqTrail)
	if recTrail.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for trailing JSON object, got %d: %s", recTrail.Code, recTrail.Body.String())
	}
}
