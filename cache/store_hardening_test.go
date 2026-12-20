package cache

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestRestoredOutputMutationDoesNotChangeCASBlob(t *testing.T) {
	for _, mutate := range []string{"restored output", "source output"} {
		t.Run(mutate, func(t *testing.T) {
			cacheDir := filepath.Join(t.TempDir(), "cache")
			c, err := NewActionCache(cacheDir)
			if err != nil {
				t.Fatal(err)
			}
			workDir := t.TempDir()
			const original = "immutable cached content"
			outputPath := filepath.Join(workDir, "out.bin")
			if err := os.WriteFile(outputPath, []byte(original), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := c.Put("action", CachedResult{}, workDir, []string{"out.bin"}); err != nil {
				t.Fatal(err)
			}
			res, hit, err := c.Get("action")
			if err != nil || !hit || len(res.Artifacts) != 1 {
				t.Fatalf("Get = (hit=%v, err=%v, artifacts=%d)", hit, err, len(res.Artifacts))
			}
			blobPath, err := c.blobPathChecked(res.Artifacts[0].Digest)
			if err != nil {
				t.Fatal(err)
			}
			if mutate == "restored output" {
				if err := os.Remove(outputPath); err != nil {
					t.Fatal(err)
				}
				if err := c.Restore(res, workDir); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(outputPath, []byte("mutated"), 0o644); err != nil {
				t.Fatal(err)
			}
			blob, err := os.ReadFile(blobPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(blob) != original {
				t.Fatalf("CAS blob changed to %q", blob)
			}
			if !c.verifyBlob(res.Artifacts[0].Digest) {
				t.Fatal("CAS blob no longer matches its digest")
			}
		})
	}
}

func TestCASActionUploadRequiresValidPresentBlobs(t *testing.T) {
	validMissing := sha256.Sum256([]byte("not uploaded"))
	for _, tc := range []struct {
		name       string
		digest     string
		wantStatus int
	}{
		{name: "invalid digest", digest: "sha256:not-a-digest", wantStatus: http.StatusBadRequest},
		{name: "missing blob", digest: "sha256:" + hex.EncodeToString(validMissing[:]), wantStatus: http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local, err := NewActionCache(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			const key = "action"
			payload, err := json.Marshal(CachedResult{
				Key:       key,
				Artifacts: []OutputArtifact{{RelPath: "out.bin", Digest: tc.digest}},
			})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPut, "/v1/actions/"+key, bytes.NewReader(payload))
			recorder := httptest.NewRecorder()
			NewCASHandler(local, CASServerOptions{}).ServeHTTP(recorder, req)
			if recorder.Code != tc.wantStatus {
				t.Fatalf("upload status = %d, want %d (%s)", recorder.Code, tc.wantStatus, recorder.Body.String())
			}
			if _, found, err := local.getLocalOnly(key); err != nil || found {
				t.Fatalf("invalid upload persisted action: found=%v err=%v", found, err)
			}
		})
	}
}
