package cache

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
)

func TestRemoteCASShareVerifyAndFailClosed(t *testing.T) {
	serverCache, err := NewActionCache(filepath.Join(t.TempDir(), "server-cas"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(NewCASHandler(serverCache, CASServerOptions{Token: "secret-token"}))
	defer srv.Close()

	// Rejects missing or wrong Bearer token.
	unauthRemote, err := NewHTTPRemote(srv.URL, HTTPRemoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := unauthRemote.GetAction(context.Background(), "sha256:0123"); err == nil {
		t.Fatal("expected unauthenticated remote call to fail")
	}

	// Machine A writes build artifact to shared remote CAS.
	remoteA, err := NewHTTPRemote(srv.URL, HTTPRemoteOptions{Token: "secret-token"})
	if err != nil {
		t.Fatal(err)
	}
	cacheA, err := NewActionCacheWithOptions(filepath.Join(t.TempDir(), "cache-a"), Options{
		Remote:      remoteA,
		RemoteWrite: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	wsA := filepath.Join(t.TempDir(), "ws-a")
	if err := os.MkdirAll(wsA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsA, "out.bin"), []byte("built-artifact-v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	const actionKey = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if err := cacheA.Put(actionKey, CachedResult{
		NodeID:  "build",
		Outputs: map[string]eusocia.Value{"ok": {Kind: eusocia.ValueBool, Bool: true}},
	}, wsA, []string{"out.bin"}); err != nil {
		t.Fatalf("cacheA.Put: %v", err)
	}

	// Machine B (cold local cache) fetches action + verified artifact from shared remote CAS.
	remoteB, err := NewHTTPRemote(srv.URL, HTTPRemoteOptions{Token: "secret-token", ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	cacheB, err := NewActionCacheWithOptions(filepath.Join(t.TempDir(), "cache-b"), Options{
		Remote: remoteB,
	})
	if err != nil {
		t.Fatal(err)
	}
	gotRes, hit, err := cacheB.Get(actionKey)
	if err != nil || !hit {
		t.Fatalf("cacheB.Get(%s) = (hit=%v, err=%v), want hit", actionKey, hit, err)
	}
	wsB := filepath.Join(t.TempDir(), "ws-b")
	if err := cacheB.Restore(gotRes, wsB); err != nil {
		t.Fatalf("cacheB.Restore: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(wsB, "out.bin")); err != nil || string(data) != "built-artifact-v1" {
		t.Fatalf("restored artifact = (%q, %v), want built-artifact-v1", string(data), err)
	}

	// Tampered blob on remote server fails closed as cache miss on a fresh cache C.
	blobPath, perr := serverCache.blobPathChecked(gotRes.Artifacts[0].Digest)
	if perr != nil {
		t.Fatal(perr)
	}
	if err := os.WriteFile(blobPath, []byte("corrupted"), 0o644); err != nil {
		t.Fatal(err)
	}
	cacheC, err := NewActionCacheWithOptions(filepath.Join(t.TempDir(), "cache-c"), Options{Remote: remoteB})
	if err != nil {
		t.Fatal(err)
	}
	if _, hitC, err := cacheC.Get(actionKey); err != nil || hitC {
		t.Fatalf("expected cache miss on tampered remote blob, got hit=%v err=%v", hitC, err)
	}
}

func TestCASHandlerReadOnlyAndInvalidDigests(t *testing.T) {
	local, err := NewActionCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	roSrv := httptest.NewServer(NewCASHandler(local, CASServerOptions{ReadOnly: true}))
	defer roSrv.Close()

	req, _ := http.NewRequest(http.MethodPut, roSrv.URL+"/v1/blobs/sha256/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", bytes.NewReader([]byte("x")))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("read-only PUT status = %d, want 403", resp.StatusCode)
	}

	reqBad, _ := http.NewRequest(http.MethodGet, roSrv.URL+"/v1/blobs/sha256/../../etc/passwd", nil)
	respBad, err := http.DefaultClient.Do(reqBad)
	if err != nil {
		t.Fatal(err)
	}
	respBad.Body.Close()
	if respBad.StatusCode != http.StatusBadRequest && respBad.StatusCode != http.StatusNotFound {
		t.Fatalf("traversal digest status = %d, want 400 or 404", respBad.StatusCode)
	}
}
