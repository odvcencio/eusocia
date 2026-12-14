package stdio

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
)

// ErrSHA256Mismatch reports that a command on disk does not hash to the
// SHA-256 pinned in its lockfile entry.
var ErrSHA256Mismatch = errors.New("sha256 mismatch")

// ErrEmptySHA256 reports a lockfile entry with no pinned SHA-256 where
// one is required (strict verification).
var ErrEmptySHA256 = errors.New("missing sha256")

// LoadLockfile reads a eusocia.adapters.lock JSON file.
func LoadLockfile(path string) (eusocia.AdapterLockfile, error) {
	f, err := os.Open(path)
	if err != nil {
		return eusocia.AdapterLockfile{}, fmt.Errorf("eusocia stdio: load lockfile %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	lf, err := DecodeLockfile(f)
	if err != nil {
		return eusocia.AdapterLockfile{}, fmt.Errorf("eusocia stdio: load lockfile %q: %w", path, err)
	}
	return lf, nil
}

// DecodeLockfile reads one adapter lockfile from r.
func DecodeLockfile(r io.Reader) (eusocia.AdapterLockfile, error) {
	if r == nil {
		return eusocia.AdapterLockfile{}, fmt.Errorf("eusocia stdio: decode lockfile: nil reader")
	}
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var lf eusocia.AdapterLockfile
	if err := dec.Decode(&lf); err != nil {
		return eusocia.AdapterLockfile{}, fmt.Errorf("eusocia stdio: decode lockfile: %w", err)
	}
	if err := ensureNoTrailing(dec, "lockfile"); err != nil {
		return eusocia.AdapterLockfile{}, err
	}
	return lf, nil
}

// LookupByDialect returns the first lockfile entry pinned for dialect.
// (A package-level function rather than a method: Go does not permit
// defining methods on eusocia.AdapterLockfile from this package.)
func LookupByDialect(lf eusocia.AdapterLockfile, dialect string) (eusocia.AdapterLockEntry, bool) {
	want := strings.TrimSpace(dialect)
	if want == "" {
		return eusocia.AdapterLockEntry{}, false
	}
	for _, e := range lf.Adapters {
		if strings.TrimSpace(e.Dialect) == want {
			return e, true
		}
	}
	return eusocia.AdapterLockEntry{}, false
}

// SHA256File hashes the file at path and returns its lowercase hex
// SHA-256 digest.
func SHA256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("eusocia stdio: hash %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("eusocia stdio: hash %q: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifyEntrySHA256 hashes entry.Command on disk and compares it with
// the digest pinned in entry.SHA256. The comparison is over lowercase
// hex digests (an optional "sha256:" prefix and upper-case hex in the
// pinned value are normalised). A bare command name (no path separator)
// is resolved with exec.LookPath first. Mismatches wrap
// ErrSHA256Mismatch; a missing/unreadable file wraps the OS error; an
// empty pinned digest wraps ErrEmptySHA256.
func VerifyEntrySHA256(entry eusocia.AdapterLockEntry) error {
	name := adapterDisplayName(entry)
	command := strings.TrimSpace(entry.Command)
	if command == "" {
		return fmt.Errorf("eusocia stdio: verify adapter %q: empty command", name)
	}
	expected := normalizeSHA256(entry.SHA256)
	if expected == "" {
		return fmt.Errorf("eusocia stdio: verify adapter %q (%s): %w", name, command, ErrEmptySHA256)
	}

	resolved := command
	if !strings.Contains(command, "/") {
		if p, err := exec.LookPath(command); err == nil {
			resolved = p
		}
	}
	actual, err := SHA256File(resolved)
	if err != nil {
		return fmt.Errorf("eusocia stdio: verify adapter %q (%s): %w", name, command, err)
	}
	if actual != expected {
		return fmt.Errorf("eusocia stdio: verify adapter %q (%s): sha256 mismatch: got %s want %s: %w", name, command, actual, expected, ErrSHA256Mismatch)
	}
	return nil
}

func normalizeSHA256(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "sha256:")
	return strings.TrimSpace(s)
}

// adapterDisplayName is the human-readable identity of a lock entry,
// preferring Name, then Dialect, then Command.
func adapterDisplayName(entry eusocia.AdapterLockEntry) string {
	for _, s := range []string{entry.Name, entry.Dialect, entry.Command} {
		if v := strings.TrimSpace(s); v != "" {
			return v
		}
	}
	return "unknown"
}
