package runui

import (
	"fmt"
	m "m31labs.dev/gosx/markup"
	"strings"
)

// Build details from typed, non-sensitive fields only. Never pass a config
// map, a journal event or user-controlled output to a template or a tool.
func privacy(e Environment) m.Node {
	refs, sealed := 0, 0
	for _, s := range e.Steps {
		switch s.Secret {
		case "reference":
			refs++
		case "sealed":
			sealed++
		}
	}
	summary := "Protected details"
	if refs+sealed > 0 {
		summary += fmt.Sprintf(" · %d steps with secrets", refs+sealed)
	}
	if refs+sealed == 1 {
		summary = "Protected details · 1 step with secrets"
	}
	if e.LabelsHidden {
		summary += " · Labels hidden"
	}
	copy := "Commands, environment values, messages, paths and outputs stay off this page and WebMCP."
	if refs > 0 {
		copy += " Secret references have no provider in this session."
	}
	if sealed > 0 {
		copy += " Only the dedicated runner opens the sealed value at the approved step."
	}
	return m.El("details", attrs("class", "privacy", "data-key", "protection"), text("summary", summary), text("p", copy))
}

func protection(s Step) string {
	switch s.Secret {
	case "sealed":
		return "Sealed · runner only"
	case "reference":
		return "Secret reference · no provider"
	}
	return ""
}

func steps(e Environment, r Run) m.Node {
	var rows []m.Node
	for _, s := range e.Steps {
		state, elapsed := stepState(s, r)
		if elapsed == "" {
			elapsed = "—"
		}
		x, ran := r.Steps[s.ID]
		fields := []m.Node{metric("Source", fmt.Sprintf("Line %d", s.Line)), metric("Wave", fmt.Sprint(s.Wave)), metric("Retry limit", fmt.Sprint(s.Retries))}
		if ran {
			fields = append(fields, metric("Attempt", fmt.Sprint(x.Attempt)), metric("Queue", duration(x.Queue)), metric("Step cost", fmt.Sprintf("$%.6f", float64(x.Cost)/1e6)))
		}
		var hidden []string
		if s.Command {
			hidden = append(hidden, "Command")
		}
		if s.Environment {
			hidden = append(hidden, "Environment")
		}
		if s.Message {
			hidden = append(hidden, "Message")
		}
		if ran {
			hidden = append(hidden, "Outputs")
		}
		if s.Secret != "" {
			hidden = append(hidden, "Secret name and value")
		}
		var private []m.Node
		if len(hidden) > 0 {
			private = append(private, box("masked", text("b", "Redacted"), m.Text(strings.Join(hidden, " · "))))
		}
		if s.Secret != "" {
			private = append(private, box("sealed", label("Secret handling"), text("strong", protection(s))))
		}
		name := []m.Node{text("code", s.ID)}
		if s.Secret != "" {
			name = append(name, text("em", protection(s)))
		}
		rows = append(rows, m.El("details", attrs("class", "step", "data-key", "node-"+s.ID),
			m.El("summary", attrs("class", "row"), box("stepid", name...), text("span", s.Kind), badge(state), text("time", elapsed)),
			box("fields", box("facts", fields...), m.Fragment(private...))))
	}
	sub := "Plan only"
	if r.ID != "" {
		sub = fmt.Sprintf("Resumes · %d", r.Resumes)
	}
	return box("panel", box("caption", text("h2", "Step details"), text("span", sub)), m.Fragment(rows...))
}
