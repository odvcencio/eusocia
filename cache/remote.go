package cache

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultRemoteTimeout      = 30 * time.Second
	defaultMaxRemoteBlobBytes = int64(512 << 20)
	maxRemoteActionBytes      = int64(4 << 20)
)

// RemoteStore abstracts a shared content-addressed action and blob cache.
type RemoteStore interface {
	GetAction(ctx context.Context, key string) (CachedResult, bool, error)
	PutAction(ctx context.Context, res CachedResult) error
	HasBlob(ctx context.Context, digest string) (bool, error)
	GetBlob(ctx context.Context, digest string) (io.ReadCloser, error)
	PutBlob(ctx context.Context, digest string, r io.Reader, size int64) error
}

// HTTPRemoteOptions configures an HTTP client talking to a Eusocia CAS server.
type HTTPRemoteOptions struct {
	Token        string
	ReadOnly     bool
	Client       *http.Client
	MaxBlobBytes int64
}

// HTTPRemote implements RemoteStore over HTTP/HTTPS against a CAS server
// exposing /v1/actions/{key} and /v1/blobs/{scheme}/{hex}.
type HTTPRemote struct {
	baseURL      string
	token        string
	readOnly     bool
	client       *http.Client
	maxBlobBytes int64
}

// NewHTTPRemote constructs an HTTPRemote pointing at baseURL.
func NewHTTPRemote(baseURL string, opts HTTPRemoteOptions) (*HTTPRemote, error) {
	trimmed := strings.TrimSpace(baseURL)
	if trimmed == "" {
		return nil, fmt.Errorf("cache: remote base URL is required")
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("cache: invalid remote base URL %q", baseURL)
	}
	client := opts.Client
	if client == nil {
		client = &http.Client{Timeout: defaultRemoteTimeout}
	}
	maxBlob := opts.MaxBlobBytes
	if maxBlob <= 0 {
		maxBlob = defaultMaxRemoteBlobBytes
	}
	return &HTTPRemote{
		baseURL:      strings.TrimRight(u.String(), "/"),
		token:        strings.TrimSpace(opts.Token),
		readOnly:     opts.ReadOnly,
		client:       client,
		maxBlobBytes: maxBlob,
	}, nil
}

func validateActionKey(key string) (string, error) {
	k := strings.TrimSpace(key)
	if k == "" || len(k) > 256 || k == "." || k == ".." || strings.Contains(k, "..") {
		return "", fmt.Errorf("cache: invalid action key %q", key)
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == ':'
		if !ok {
			return "", fmt.Errorf("cache: invalid action key %q", key)
		}
	}
	return k, nil
}

func (r *HTTPRemote) doReq(ctx context.Context, method, path string, body io.Reader, size int64, contentType string) (*http.Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, method, r.baseURL+path, body)
	if err != nil {
		return nil, err
	}
	if size >= 0 {
		req.ContentLength = size
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if r.token != "" {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
	return r.client.Do(req)
}

// GetAction fetches an action metadata record by key from the remote CAS.
func (r *HTTPRemote) GetAction(ctx context.Context, key string) (CachedResult, bool, error) {
	cleanKey, err := validateActionKey(key)
	if err != nil {
		return CachedResult{}, false, err
	}
	resp, err := r.doReq(ctx, http.MethodGet, "/v1/actions/"+url.PathEscape(cleanKey), nil, -1, "")
	if err != nil {
		return CachedResult{}, false, fmt.Errorf("cache: remote get action %q: %w", cleanKey, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return CachedResult{}, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return CachedResult{}, false, fmt.Errorf("cache: remote get action %q: status %d", cleanKey, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRemoteActionBytes+1))
	if err != nil {
		return CachedResult{}, false, fmt.Errorf("cache: remote read action %q: %w", cleanKey, err)
	}
	if int64(len(raw)) > maxRemoteActionBytes {
		return CachedResult{}, false, fmt.Errorf("cache: remote action %q exceeds limit %d bytes", cleanKey, maxRemoteActionBytes)
	}
	var res CachedResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return CachedResult{}, false, fmt.Errorf("cache: remote decode action %q: %w", cleanKey, err)
	}
	if res.Key != cleanKey {
		return CachedResult{}, false, fmt.Errorf("cache: remote action key mismatch %q != %q", res.Key, cleanKey)
	}
	return res, true, nil
}

// PutAction uploads an action metadata record unless this remote is read-only.
func (r *HTTPRemote) PutAction(ctx context.Context, res CachedResult) error {
	if r == nil || r.readOnly {
		return nil
	}
	cleanKey, err := validateActionKey(res.Key)
	if err != nil {
		return err
	}
	data, err := json.Marshal(res)
	if err != nil {
		return fmt.Errorf("cache: remote marshal action %q: %w", cleanKey, err)
	}
	resp, err := r.doReq(ctx, http.MethodPut, "/v1/actions/"+url.PathEscape(cleanKey), bytes.NewReader(data), int64(len(data)), "application/json")
	if err != nil {
		return fmt.Errorf("cache: remote put action %q: %w", cleanKey, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("cache: remote put action %q: status %d", cleanKey, resp.StatusCode)
	}
	return nil
}

// HasBlob checks whether the remote CAS currently holds digest.
func (r *HTTPRemote) HasBlob(ctx context.Context, digest string) (bool, error) {
	scheme, hexPart, ok := splitDigest(digest)
	if !ok {
		return false, fmt.Errorf("cache: invalid digest %q", digest)
	}
	resp, err := r.doReq(ctx, http.MethodHead, "/v1/blobs/"+scheme+"/"+hexPart, nil, -1, "")
	if err != nil {
		return false, fmt.Errorf("cache: remote head blob %s: %w", digest, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	default:
		return false, fmt.Errorf("cache: remote head blob %s: status %d", digest, resp.StatusCode)
	}
}

// GetBlob streams a blob from the remote CAS, bounded by MaxBlobBytes.
func (r *HTTPRemote) GetBlob(ctx context.Context, digest string) (io.ReadCloser, error) {
	scheme, hexPart, ok := splitDigest(digest)
	if !ok {
		return nil, fmt.Errorf("cache: invalid digest %q", digest)
	}
	resp, err := r.doReq(ctx, http.MethodGet, "/v1/blobs/"+scheme+"/"+hexPart, nil, -1, "")
	if err != nil {
		return nil, fmt.Errorf("cache: remote get blob %s: %w", digest, err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("cache: remote get blob %s: status %d", digest, resp.StatusCode)
	}
	return &limitedReadCloser{
		r: io.LimitReader(resp.Body, r.maxBlobBytes+1),
		c: resp.Body,
	}, nil
}

// PutBlob uploads a content-addressed blob unless this remote is read-only.
func (r *HTTPRemote) PutBlob(ctx context.Context, digest string, body io.Reader, size int64) error {
	if r == nil || r.readOnly {
		return nil
	}
	scheme, hexPart, ok := splitDigest(digest)
	if !ok {
		return fmt.Errorf("cache: invalid digest %q", digest)
	}
	if size > r.maxBlobBytes {
		return fmt.Errorf("cache: blob %s size %d exceeds limit %d", digest, size, r.maxBlobBytes)
	}
	resp, err := r.doReq(ctx, http.MethodPut, "/v1/blobs/"+scheme+"/"+hexPart, body, size, "application/octet-stream")
	if err != nil {
		return fmt.Errorf("cache: remote put blob %s: %w", digest, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("cache: remote put blob %s: status %d", digest, resp.StatusCode)
	}
	return nil
}

type limitedReadCloser struct {
	r io.Reader
	c io.Closer
}

func (l *limitedReadCloser) Read(p []byte) (int, error) { return l.r.Read(p) }
func (l *limitedReadCloser) Close() error               { return l.c.Close() }

// CASServerOptions configures the HTTP handler returned by NewCASHandler.
type CASServerOptions struct {
	Token        string
	ReadOnly     bool
	MaxBlobBytes int64
}

// NewCASHandler exposes a local ActionCache over HTTP at /v1/actions/{key}
// and /v1/blobs/{scheme}/{hex}, enforcing digest integrity on uploads and
// constant-time Bearer token checks when Token is configured.
func NewCASHandler(local *ActionCache, opts CASServerOptions) http.Handler {
	token := strings.TrimSpace(opts.Token)
	maxBlob := opts.MaxBlobBytes
	if maxBlob <= 0 {
		maxBlob = defaultMaxRemoteBlobBytes
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if local == nil {
			http.Error(w, "cache unavailable", http.StatusServiceUnavailable)
			return
		}
		if token != "" && !bearerAuthorized(r.Header.Get("Authorization"), token) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="eusocia-cas"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if opts.ReadOnly && r.Method == http.MethodPut {
			http.Error(w, "read-only cache", http.StatusForbidden)
			return
		}

		path := r.URL.Path
		switch {
		case strings.HasPrefix(path, "/v1/actions/"):
			rawKey := strings.TrimPrefix(path, "/v1/actions/")
			if rawKey == "" || strings.ContainsRune(rawKey, '/') {
				http.Error(w, "invalid action key", http.StatusBadRequest)
				return
			}
			cleanKey, err := validateActionKey(rawKey)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			handleCASAction(w, r, local, cleanKey)
		case strings.HasPrefix(path, "/v1/blobs/"):
			rest := strings.TrimPrefix(path, "/v1/blobs/")
			scheme, hexPart, ok := strings.Cut(rest, "/")
			if !ok || strings.ContainsRune(hexPart, '/') {
				http.Error(w, "invalid blob path", http.StatusBadRequest)
				return
			}
			digest := scheme + ":" + hexPart
			if !isValidDigest(digest) {
				http.Error(w, "invalid blob digest", http.StatusBadRequest)
				return
			}
			handleCASBlob(w, r, local, digest, maxBlob)
		default:
			http.NotFound(w, r)
		}
	})
}

func bearerAuthorized(header, expected string) bool {
	if !strings.HasPrefix(header, "Bearer ") {
		return false
	}
	got := strings.TrimPrefix(header, "Bearer ")
	if len(got) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

func handleCASAction(w http.ResponseWriter, r *http.Request, local *ActionCache, key string) {
	switch r.Method {
	case http.MethodGet:
		res, ok, err := local.getLocalOnly(key)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		data, err := json.Marshal(res)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case http.MethodPut:
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxRemoteActionBytes+1))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if int64(len(raw)) > maxRemoteActionBytes {
			http.Error(w, "action payload too large", http.StatusRequestEntityTooLarge)
			return
		}
		var res CachedResult
		if err := json.Unmarshal(raw, &res); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		if res.Key != key {
			http.Error(w, "action key mismatch", http.StatusBadRequest)
			return
		}
		for _, art := range res.Artifacts {
			if !isValidDigest(art.Digest) {
				http.Error(w, "invalid artifact digest", http.StatusBadRequest)
				return
			}
			if !local.verifyBlob(art.Digest) {
				http.Error(w, "artifact blob missing or invalid", http.StatusUnprocessableEntity)
				return
			}
		}
		data, err := json.MarshalIndent(res, "", "  ")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := os.MkdirAll(local.actionsDir(), 0o755); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := writeAtomic(local.actionPath(key), data, 0o644); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func handleCASBlob(w http.ResponseWriter, r *http.Request, local *ActionCache, digest string, maxBlob int64) {
	blobPath, err := local.blobPathChecked(digest)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	switch r.Method {
	case http.MethodHead:
		if !local.verifyBlob(digest) {
			http.NotFound(w, r)
			return
		}
		if fi, serr := os.Stat(blobPath); serr == nil {
			w.Header().Set("Content-Length", fmt.Sprintf("%d", fi.Size()))
		}
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		if !local.verifyBlob(digest) {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(blobPath)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		if fi, serr := f.Stat(); serr == nil {
			w.Header().Set("Content-Length", fmt.Sprintf("%d", fi.Size()))
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.Copy(w, f)
	case http.MethodPut:
		if err := storeVerifiedBlobReader(blobPath, digest, r.Body, maxBlob); err != nil {
			if strings.Contains(err.Error(), "exceeds limit") {
				http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func storeVerifiedBlobReader(dstPath, digest string, r io.Reader, maxBlob int64) error {
	scheme, _, ok := splitDigest(digest)
	if !ok {
		return fmt.Errorf("cache: invalid digest %q", digest)
	}
	if maxBlob <= 0 {
		maxBlob = defaultMaxRemoteBlobBytes
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return fmt.Errorf("cache: create blob dir: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dstPath), ".tmp-blob-*")
	if err != nil {
		return fmt.Errorf("cache: create temp blob: %w", err)
	}
	tmpName := tmp.Name()
	n, copyErr := io.Copy(tmp, io.LimitReader(r, maxBlob+1))
	closeErr := tmp.Close()
	if copyErr != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("cache: write temp blob: %w", copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("cache: close temp blob: %w", closeErr)
	}
	if n > maxBlob {
		_ = os.Remove(tmpName)
		return fmt.Errorf("cache: blob %s size exceeds limit %d bytes", digest, maxBlob)
	}
	computed, _, derr := digestFileWithMode(tmpName, DigestMode(scheme))
	if derr != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("cache: hash temp blob %s: %w", digest, derr)
	}
	if computed != digest {
		_ = os.Remove(tmpName)
		return fmt.Errorf("cache: blob digest mismatch: got %s, want %s", computed, digest)
	}
	_ = os.Chmod(tmpName, 0o644)
	if err := os.Rename(tmpName, dstPath); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("cache: store blob %s: %w", digest, err)
	}
	return nil
}
