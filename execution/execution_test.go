package execution

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
)

func TestBindingHashDeterministic(t *testing.T) {
	a := BindingHash(map[string]eusocia.Value{
		"b": {Kind: eusocia.ValueInt, Int: 2},
		"a": {Kind: eusocia.ValueString, String: "hello"},
	})
	b := BindingHash(map[string]eusocia.Value{
		"a": {Kind: eusocia.ValueString, String: "hello"},
		"b": {Kind: eusocia.ValueInt, Int: 2},
	})
	if a != b || a == "" {
		t.Fatalf("BindingHash mismatch: a=%q b=%q", a, b)
	}
	c := BindingHash(map[string]eusocia.Value{
		"a": {Kind: eusocia.ValueString, String: "world"},
		"b": {Kind: eusocia.ValueInt, Int: 2},
	})
	if c == a {
		t.Fatalf("BindingHash collided for different params: %q", c)
	}
}

func TestWorkspaceDigestTracksEditsAndIgnoresTransients(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".eusocia", "history"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".eusocia", "history", "noise.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	d1, err := WorkspaceDigest(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Mutating transient .eusocia file keeps digest identical.
	if err := os.WriteFile(filepath.Join(dir, ".eusocia", "history", "noise.json"), []byte(`{"x":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	d2, err := WorkspaceDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if d1 != d2 {
		t.Fatalf("transient .eusocia edit changed WorkspaceDigest: %q vs %q", d1, d2)
	}

	// Editing actual workspace file changes digest.
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n// changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d3, err := WorkspaceDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if d3 == d1 {
		t.Fatalf("source edit did not change WorkspaceDigest: %q", d3)
	}
}

func TestEnvironmentAndStepKey(t *testing.T) {
	e1 := EnvironmentDigest(EnvIdentityInput{
		TargetOS:         "linux",
		TargetArch:       "amd64",
		ToolchainDigests: []string{"b", "a"},
	})
	e2 := EnvironmentDigest(EnvIdentityInput{
		TargetOS:         "linux",
		TargetArch:       "amd64",
		ToolchainDigests: []string{"a", "b"},
	})
	if e1 != e2 {
		t.Fatalf("EnvironmentDigest not order-independent: %q vs %q", e1, e2)
	}

	k1 := StepKey(StepKeyInput{Command: "go test ./...", EnvironmentDigest: e1})
	k2 := StepKey(StepKeyInput{Command: "go test ./...", EnvironmentDigest: e2})
	k3 := StepKey(StepKeyInput{Command: "go vet ./...", EnvironmentDigest: e2})
	if k1 != k2 || k1 == k3 {
		t.Fatalf("StepKey mismatch: k1=%q k2=%q k3=%q", k1, k2, k3)
	}
}

func TestWorkspaceDigestModesAndScopedPaths(t *testing.T) {
	// 1. Auto/none/stat on a non-git dir never reads file contents.
	nonGit := t.TempDir()
	secretFile := filepath.Join(nonGit, "huge.bin")
	if err := os.WriteFile(secretFile, []byte("unreadable-payload"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(secretFile, 0o644) })

	if d, err := WorkspaceDigestWithMode(nonGit, WorkspaceDigestNone); err != nil || d != "" {
		t.Fatalf("WorkspaceDigestNone = (%q, %v), want empty", d, err)
	}
	if d, err := WorkspaceDigestWithMode(nonGit, WorkspaceDigestAuto); err != nil || d != "" {
		t.Fatalf("WorkspaceDigestAuto non-git = (%q, %v), want empty (no walk)", d, err)
	}
	if d, err := WorkspaceDigestWithMode(nonGit, WorkspaceDigestStat); err != nil || d == "" {
		t.Fatalf("WorkspaceDigestStat = (%q, %v), want metadata digest without opening files", d, err)
	}

	// 2. ScopedPathsDigest tracks only declared paths and ignores unrelated unreadable files.
	inFile := filepath.Join(nonGit, "reads.fq")
	if err := os.WriteFile(inFile, []byte("ACGT"), 0o644); err != nil {
		t.Fatal(err)
	}
	sd1, err := ScopedPathsDigest(nonGit, []string{"reads.fq"}, "sha256")
	if err != nil || sd1 == "" {
		t.Fatalf("ScopedPathsDigest 1 = (%q, %v)", sd1, err)
	}
	if err := os.WriteFile(inFile, []byte("TGCA"), 0o644); err != nil {
		t.Fatal(err)
	}
	sd2, err := ScopedPathsDigest(nonGit, []string{"reads.fq"}, "sha256")
	if err != nil || sd2 == sd1 {
		t.Fatalf("ScopedPathsDigest did not track declared file change: %q vs %q (err=%v)", sd1, sd2, err)
	}

	// 3. Git mode hashes HEAD + dirty entries only without opening clean tracked files.
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary unavailable")
	}
	gitDir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", gitDir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	tracked := filepath.Join(gitDir, "tracked.txt")
	if err := os.WriteFile(tracked, []byte("clean-v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "tracked.txt")
	runGit("commit", "-m", "init")

	gd1, err := WorkspaceDigestWithMode(gitDir, WorkspaceDigestAuto)
	if err != nil || gd1 == "" {
		t.Fatalf("git auto digest 1 = (%q, %v)", gd1, err)
	}
	if err := os.WriteFile(tracked, []byte("dirty-v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	gd2, err := WorkspaceDigestWithMode(gitDir, WorkspaceDigestAuto)
	if err != nil || gd2 == gd1 {
		t.Fatalf("git dirty edit did not change digest: %q vs %q (err=%v)", gd1, gd2, err)
	}
}

func TestAdapterDigest(t *testing.T) {
	entry := eusocia.AdapterLockEntry{Name: "demo", Dialect: "fk", Command: "runner", Args: []string{"red", "blue"}, SHA256: "abc"}
	digest := AdapterDigest(entry, "/bin/runner", "schema")
	if digest == "" || digest != AdapterDigest(entry, "/bin/runner", "schema") {
		t.Fatal("unstable adapter digest")
	}
	for _, tc := range []struct {
		change string
		modify func(*eusocia.AdapterLockEntry)
	}{
		{"argument order", func(e *eusocia.AdapterLockEntry) { e.Args = []string{"blue", "red"} }},
		{"empty argument", func(e *eusocia.AdapterLockEntry) { e.Args = []string{"red", "blue", ""} }},
		{"pin", func(e *eusocia.AdapterLockEntry) { e.SHA256 = "def" }},
		{"sandbox", func(e *eusocia.AdapterLockEntry) { e.Sandbox = "isolated" }},
		{"schema file", func(e *eusocia.AdapterLockEntry) { e.Schema = "other.schema.json" }},
	} {
		changed := entry
		tc.modify(&changed)
		if digest == AdapterDigest(changed, "/bin/runner", "schema") {
			t.Errorf("ignored %s", tc.change)
		}
	}
	if digest == AdapterDigest(entry, "/usr/bin/runner", "schema") || digest == AdapterDigest(entry, "/bin/runner", "changed") {
		t.Error("ignored resolved command or compiled schema")
	}
}
