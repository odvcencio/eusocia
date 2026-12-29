// Package programstatus writes a program's current state to terminals that
// understand OSC 7501. Callers decide whether a stream is a terminal and which
// metadata is safe to display. Records contain no command or resume action.
package programstatus

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Record replaces the status under ID. An empty ID addresses the root.
// Progress is optional because a percentage is often unknown.
type Record struct {
	App      string `json:"app,omitempty"`
	ID       string `json:"id,omitempty"`
	State    string `json:"state"`
	Kind     string `json:"kind,omitempty"`
	Title    string `json:"title,omitempty"`
	Message  string `json:"message,omitempty"`
	Progress *int   `json:"progress,omitempty"`
}

func segment(s string) bool {
	if len(s) == 0 || len(s) > 32 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_.+-", r)) {
			return false
		}
	}
	return true
}

func line(s string, max int) bool {
	return len(s) <= max && utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}

// WriteOSC writes one complete report. Validation precedes all output so
// malformed IDs cannot overwrite the root or inject terminal control sequences.
func (r Record) WriteOSC(w io.Writer) error {
	switch r.State {
	case "idle", "working", "blocked", "done", "error", "clear":
	default:
		return errors.New("program status: invalid state")
	}
	if r.App != "" && !segment(r.App) {
		return errors.New("program status: invalid app")
	}
	if r.ID != "" {
		if len(r.ID) > 128 || strings.Count(r.ID, "/") >= 8 {
			return errors.New("program status: invalid id")
		}
		for s := range strings.SplitSeq(r.ID, "/") {
			if !segment(s) {
				return errors.New("program status: invalid id")
			}
		}
	}
	if r.Kind != "" && (r.State != "blocked" || (r.Kind != "permission" && r.Kind != "auth" && r.Kind != "question")) {
		return errors.New("program status: invalid block kind")
	}
	if !line(r.Title, 192) || !line(r.Message, 2048) {
		return errors.New("program status: invalid display text")
	}
	var b strings.Builder
	b.WriteString("\x1b]7501;state=" + r.State)
	add := func(k, v string) {
		if v != "" {
			b.WriteString(":" + k + "=" + v)
		}
	}
	add("app", r.App)
	add("id", r.ID)
	add("kind", r.Kind)
	if r.Progress != nil {
		if (r.State != "working" && r.State != "blocked") || *r.Progress < 0 || *r.Progress > 100 {
			return errors.New("program status: invalid progress")
		}
		fmt.Fprintf(&b, ":progress=%d", *r.Progress)
	}
	add("title", base64.StdEncoding.EncodeToString([]byte(r.Title)))
	add("msg", base64.StdEncoding.EncodeToString([]byte(r.Message)))
	b.WriteString("\x1b\\")
	n, err := io.WriteString(w, b.String())
	if err == nil && n != b.Len() {
		return io.ErrShortWrite
	}
	return err
}
