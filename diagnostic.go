package eusocia

import (
	"fmt"
	"strings"
)

// Severity is the severity of a Diagnostic.
type Severity string

// Diagnostic severities.
const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
	SeverityInfo    Severity = "info"
)

// Span locates a range in a source file by byte offset and by line/column.
type Span struct {
	File      string `json:"file,omitempty"`
	StartByte uint32 `json:"start_byte,omitempty"`
	EndByte   uint32 `json:"end_byte,omitempty"`
	StartLine uint32 `json:"start_line,omitempty"`
	StartCol  uint32 `json:"start_col,omitempty"`
	EndLine   uint32 `json:"end_line,omitempty"`
	EndCol    uint32 `json:"end_col,omitempty"`
}

// RelatedLocation is a secondary span relevant to a Diagnostic.
type RelatedLocation struct {
	Message string `json:"message"`
	Span    Span   `json:"span"`
}

// Fix is a suggested replacement for a span.
type Fix struct {
	Description string `json:"description"`
	Span        Span   `json:"span"`
	Replacement string `json:"replacement"`
}

// Diagnostic is a compiler or runtime diagnostic with a stable code, a
// primary span, optional related locations and fixes, and a hint.
type Diagnostic struct {
	Code     string            `json:"code,omitempty"`
	Severity Severity          `json:"severity"`
	Message  string            `json:"message"`
	Primary  Span              `json:"primary"`
	Related  []RelatedLocation `json:"related,omitempty"`
	Fixes    []Fix             `json:"fixes,omitempty"`
	Hint     string            `json:"hint,omitempty"`
}

// Format renders the diagnostic in the conventional compiler form, for
// example "pipeline.eus:3:5: error[EUS0001]: message (hint: ...)".
func (d Diagnostic) Format() string {
	severity := string(d.Severity)
	if severity == "" {
		severity = string(SeverityError)
	}

	var b strings.Builder
	if d.Primary.File != "" || d.Primary.StartLine != 0 || d.Primary.StartCol != 0 {
		b.WriteString(d.Primary.File)
		if d.Primary.StartLine != 0 {
			fmt.Fprintf(&b, ":%d", d.Primary.StartLine)
			if d.Primary.StartCol != 0 {
				fmt.Fprintf(&b, ":%d", d.Primary.StartCol)
			}
		} else if d.Primary.StartCol != 0 {
			fmt.Fprintf(&b, ":%d", d.Primary.StartCol)
		}
		b.WriteString(": ")
	}
	b.WriteString(severity)
	if d.Code != "" {
		fmt.Fprintf(&b, "[%s]", d.Code)
	}
	b.WriteString(": ")
	b.WriteString(d.Message)
	if d.Hint != "" {
		fmt.Fprintf(&b, " (hint: %s)", d.Hint)
	}
	return b.String()
}

// Error implements the error interface using Format.
func (d Diagnostic) Error() string {
	return d.Format()
}

// HasErrors reports whether any diagnostic has SeverityError.
func HasErrors(diags []Diagnostic) bool {
	for _, d := range diags {
		if d.Severity == SeverityError {
			return true
		}
	}
	return false
}
