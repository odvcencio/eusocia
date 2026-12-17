package history

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	eusocia "github.com/odvcencio/eusocia"
)

type inboxOpKind string

const (
	opRecordRun  inboxOpKind = "record_run"
	opResolution inboxOpKind = "resolution"
)

type inboxOp struct {
	OpID       string                 `json:"op_id"`
	Kind       inboxOpKind            `json:"kind"`
	CreatedAt  string                 `json:"created_at"`
	Run        *eusocia.RunDiagnostic `json:"run,omitempty"`
	Resolution *ResolutionRecord      `json:"resolution,omitempty"`
	SearchVec  []float32              `json:"search_vec,omitempty"`
	SearchText string                 `json:"search_text,omitempty"`
}

var inboxSeq atomic.Uint64

func (s *Store) inboxDir() string { return filepath.Join(s.rootDir, "inbox") }

func newInboxOpID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	seq := inboxSeq.Add(1)
	return fmt.Sprintf("%d-%06d-%s", time.Now().UTC().UnixNano(), seq, hex.EncodeToString(b[:]))
}

func (s *Store) enqueueInboxOp(op inboxOp) (string, error) {
	if err := os.MkdirAll(s.inboxDir(), 0o755); err != nil {
		return "", fmt.Errorf("history: create inbox dir: %w", err)
	}
	if op.OpID == "" {
		op.OpID = newInboxOpID()
	} else if !isSafeInboxOpID(op.OpID) {
		return "", fmt.Errorf("history: invalid inbox op id %q", op.OpID)
	}
	if op.CreatedAt == "" {
		op.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	data, err := json.Marshal(op)
	if err != nil {
		return "", fmt.Errorf("history: marshal inbox op: %w", err)
	}
	path := filepath.Join(s.inboxDir(), op.OpID+".json")
	if err := writeBytesAtomic(path, data); err != nil {
		return "", fmt.Errorf("history: enqueue inbox op: %w", err)
	}
	return path, nil
}

func (s *Store) listInboxFiles() ([]string, error) {
	entries, err := os.ReadDir(s.inboxDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("history: read inbox dir: %w", err)
	}
	var paths []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasPrefix(e.Name(), ".tmp") {
			continue
		}
		paths = append(paths, filepath.Join(s.inboxDir(), e.Name()))
	}
	sort.Strings(paths)
	return paths, nil
}

func writeBytesAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	if d, derr := os.Open(dir); derr == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func isSafeInboxOpID(id string) bool {
	if id == "" || strings.HasPrefix(id, ".") || strings.Contains(id, "..") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isValid := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
		if !isValid {
			return false
		}
	}
	return true
}
