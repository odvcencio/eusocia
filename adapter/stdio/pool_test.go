package stdio

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	eusocia "github.com/odvcencio/eusocia"
)

func writePoolTestAdapter(t *testing.T, dir, tag string) string {
	t.Helper()
	script := filepath.Join(dir, "pool-adapter.sh")
	body := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"type":"prepare"'*)
      printf '{"type":"prepare","payload":{"ready":true,"runtime_version":"pool-1"}}\n'
      ;;
    *'"type":"invoke"'*)
      case "$line" in
        *'"infra"'*'"bool":true'*)
          printf '{"type":"result","result":{"status":"infra_error","error":"fatal"}}\n'
          ;;
        *)
          printf '{"type":"result","result":{"status":"ok","outputs":{"pid":{"kind":"int","int":%s},"tag":{"kind":"string","string":"` + tag + `"}}}}\n' "$$"
          ;;
      esac
      ;;
  esac
done
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func TestSessionPoolReuseDiscardAndTamper(t *testing.T) {
	dir := t.TempDir()
	script := writePoolTestAdapter(t, dir, "v1")
	digest, err := SHA256File(script)
	if err != nil {
		t.Fatal(err)
	}
	entry := eusocia.AdapterLockEntry{
		Name:    "pool-test",
		Dialect: "pt",
		Command: script,
		SHA256:  digest,
	}
	pool := NewSessionPool()
	defer pool.Close()

	ctx := context.Background()
	r1, _, err := pool.Run(ctx, entry, dir, nil, eusocia.AdapterInvokeRequest{NodeID: "n1", Kind: "op"}, nil, nil)
	if err != nil || r1.Status != eusocia.AdapterStatusOK {
		t.Fatalf("r1 = (%+v, %v)", r1, err)
	}
	r2, _, err := pool.Run(ctx, entry, dir, nil, eusocia.AdapterInvokeRequest{NodeID: "n2", Kind: "op"}, nil, nil)
	if err != nil || r2.Status != eusocia.AdapterStatusOK {
		t.Fatalf("r2 = (%+v, %v)", r2, err)
	}
	pid1, pid2 := r1.Outputs["pid"].Int, r2.Outputs["pid"].Int
	if pid1 == 0 || pid1 != pid2 {
		t.Fatalf("expected warm session reuse (same PID), got pid1=%d pid2=%d", pid1, pid2)
	}

	// infra_error must discard the poisoned session so the next call gets a fresh PID.
	rErr, _, err := pool.Run(ctx, entry, dir, nil, eusocia.AdapterInvokeRequest{
		NodeID: "n3",
		Kind:   "op",
		Config: map[string]eusocia.Value{"infra": {Kind: eusocia.ValueBool, Bool: true}},
	}, nil, nil)
	if err == nil || rErr.Status != eusocia.AdapterStatusInfraError {
		t.Fatalf("expected infra_error, got (%+v, %v)", rErr, err)
	}
	r3, _, err := pool.Run(ctx, entry, dir, nil, eusocia.AdapterInvokeRequest{NodeID: "n4", Kind: "op"}, nil, nil)
	if err != nil || r3.Status != eusocia.AdapterStatusOK {
		t.Fatalf("r3 = (%+v, %v)", r3, err)
	}
	if r3.Outputs["pid"].Int == pid1 {
		t.Fatalf("expected fresh PID after infra_error discard, still got %d", pid1)
	}

	// Modifying the binary on disk must bust the verify-once cache and fail SHA-256 verification.
	time.Sleep(10 * time.Millisecond)
	_ = writePoolTestAdapter(t, dir, "v2-tampered-longer")
	_, _, err = pool.Run(ctx, entry, dir, nil, eusocia.AdapterInvokeRequest{NodeID: "n5", Kind: "op"}, nil, nil)
	if err == nil {
		t.Fatalf("expected SHA-256 mismatch error after binary tamper")
	}
}

// Only a step that asks for a secret may see it, so adapters do not inherit
// the variables that secrets are read from.
func TestAdaptersDoNotInheritSecrets(t *testing.T) {
	t.Setenv("EUSOCIA_SECRET_DEPLOY_TOKEN", "s3cr3t-value")
	t.Setenv("ORDINARY", "yes")
	dir := t.TempDir()
	script := writePoolTestAdapter(t, dir, "$ORDINARY$EUSOCIA_SECRET_DEPLOY_TOKEN")
	body, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	// Let the shell expand the variables in the reply.
	body = []byte(strings.Replace(string(body), `"string":"$ORDINARY$EUSOCIA_SECRET_DEPLOY_TOKEN"}}}}\n' "$$"`,
		`"string":"%s"}}}}\n' "$$" "$ORDINARY$EUSOCIA_SECRET_DEPLOY_TOKEN"`, 1))
	if err := os.WriteFile(script, body, 0o755); err != nil {
		t.Fatal(err)
	}
	digest, err := SHA256File(script)
	if err != nil {
		t.Fatal(err)
	}
	entry := eusocia.AdapterLockEntry{Name: "pool-test", Dialect: "pt", Command: script, SHA256: digest}
	req := eusocia.AdapterInvokeRequest{NodeID: "n1", Kind: "op"}
	pool := NewSessionPool()
	defer pool.Close()
	pooled, _, err := pool.Run(t.Context(), entry, dir, nil, req, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	plain, _, err := NewRunner(entry).Run(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	extra, _, err := NewRunner(entry, WithEnv("X=1")).Run(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	for name, res := range map[string]eusocia.AdapterResult{"pool": pooled, "runner": plain, "runner with env": extra} {
		if got := res.Outputs["tag"].String; got != "yes" {
			t.Errorf("%s: the adapter saw %q, want only the ordinary variable", name, got)
		}
	}
}
