package runui

import (
	"fmt"
	"strings"
	"time"

	m "m31labs.dev/gosx/markup"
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
	copyText := "Commands, environment values, messages, paths and outputs stay off this page and WebMCP."
	if refs > 0 {
		copyText += " Secret references have no provider in this session."
	}
	if sealed > 0 {
		copyText += " Only the dedicated runner opens the sealed value at the approved step."
	}
	return m.El("details", attrs("class", "privacy", "data-key", "protection"), text("summary", summary), text("p", copyText))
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

type wfBounds struct {
	minStart time.Time
	totalMS  float64
	maxDurMS float64
	hasTimes bool
}

func computeWaterfallBounds(e Environment, r Run) wfBounds {
	var b wfBounds
	var minT, maxT time.Time
	for _, s := range e.Steps {
		res, ok := r.Steps[s.ID]
		if !ok {
			continue
		}
		if total := float64(res.Queue + res.Duration); total > b.maxDurMS {
			b.maxDurMS = total
		}
		st, err1 := time.Parse(time.RFC3339Nano, res.Started)
		if err1 != nil {
			continue
		}
		if minT.IsZero() || st.Before(minT) {
			minT = st
		}
		ft, err2 := time.Parse(time.RFC3339Nano, res.Finished)
		if err2 != nil || ft.Before(st) {
			ft = st.Add(time.Duration(res.Duration) * time.Millisecond)
		}
		if maxT.IsZero() || ft.After(maxT) {
			maxT = ft
		}
	}
	if !minT.IsZero() && maxT.After(minT) {
		b.minStart = minT
		b.totalMS = float64(maxT.Sub(minT).Milliseconds())
		if b.totalMS > 0 {
			b.hasTimes = true
		}
	}
	if b.maxDurMS < 1 {
		b.maxDurMS = 1
	}
	return b
}

func waterfallSVG(s Step, r Run, state string, b wfBounds) m.Node {
	rects := []m.Node{m.El("rect", attrs("class", "wf-track", "x", "0", "y", "3", "width", "100", "height", "4", "rx", "2"))}
	res, ran := r.Steps[s.ID]
	if !ran {
		if state == "waiting" {
			rects = append(rects, m.El("rect", attrs("class", "wf-run waiting", "x", "45", "y", "1.5", "width", "10", "height", "7", "rx", "2")))
		}
		return m.El("svg", attrs("class", "wf-svg", "viewBox", "0 0 100 10", "preserveAspectRatio", "none", "aria-hidden", "true"), m.Fragment(rects...))
	}

	var runX, runW, queueX, queueW float64
	if b.hasTimes {
		if st, err := time.Parse(time.RFC3339Nano, res.Started); err == nil {
			runX = float64(st.Sub(b.minStart).Milliseconds()) * 100.0 / b.totalMS
			durMS := float64(res.Duration)
			if ft, err2 := time.Parse(time.RFC3339Nano, res.Finished); err2 == nil && ft.After(st) {
				durMS = float64(ft.Sub(st).Milliseconds())
			}
			runW = durMS * 100.0 / b.totalMS
			if res.Queue > 0 {
				queueW = float64(res.Queue) * 100.0 / b.totalMS
				queueX = runX - queueW
				if queueX < 0 {
					queueW += queueX
					queueX = 0
				}
			}
		} else {
			runW = float64(res.Duration) * 100.0 / b.maxDurMS
		}
	} else {
		if res.Queue > 0 {
			queueW = float64(res.Queue) * 100.0 / b.maxDurMS
		}
		runX = queueW
		runW = float64(res.Duration) * 100.0 / b.maxDurMS
	}

	if runX < 0 {
		runX = 0
	}
	if runX > 97.5 {
		runX = 97.5
	}
	if runW < 2.5 {
		runW = 2.5
	}
	if runX+runW > 100 {
		runW = 100 - runX
	}

	if queueW >= 0.5 && queueX+queueW <= 100 {
		rects = append(rects, m.El("rect", attrs(
			"class", "wf-queue",
			"x", fmt.Sprintf("%.2f", queueX),
			"y", "3",
			"width", fmt.Sprintf("%.2f", queueW),
			"height", "4",
			"rx", "1",
		)))
	}
	runClass := "wf-run " + state
	if res.Cached {
		runClass += " cached"
	}
	rects = append(rects, m.El("rect", attrs(
		"class", runClass,
		"x", fmt.Sprintf("%.2f", runX),
		"y", "1.5",
		"width", fmt.Sprintf("%.2f", runW),
		"height", "7",
		"rx", "2",
	)))
	return m.El("svg", attrs("class", "wf-svg", "viewBox", "0 0 100 10", "preserveAspectRatio", "none", "aria-hidden", "true"), m.Fragment(rects...))
}

func steps(e Environment, r Run) m.Node {
	bounds := computeWaterfallBounds(e, r)
	var rows []m.Node
	for _, s := range e.Steps {
		state, elapsed := stepState(s, r)
		if elapsed == "" {
			elapsed = "—"
		}
		x, ran := r.Steps[s.ID]
		fields := []m.Node{
			metric("Source", fmt.Sprintf("Line %d", s.Line)),
			metric("Wave", fmt.Sprint(s.Wave)),
			metric("Retry limit", fmt.Sprint(s.Retries)),
		}
		if len(s.Deps) > 0 {
			after := make([]string, len(s.Deps))
			for i, d := range s.Deps {
				after[i] = nodeName(d)
			}
			fields = append(fields, metric("After", strings.Join(after, ", ")))
		}
		if s.TimeoutMS > 0 {
			fields = append(fields, metric("Timeout", duration(s.TimeoutMS)))
		}
		if s.Cacheable {
			fields = append(fields, metric("Cache", "Enabled"))
		}
		if ran {
			fields = append(fields,
				metric("Attempt", fmt.Sprint(x.Attempt)),
				metric("Queue", duration(x.Queue)),
				metric("Step cost", fmt.Sprintf("$%.6f", float64(x.Cost)/1e6)),
			)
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
		rows = append(rows, m.El("details", attrs("class", "step", "data-key", "node-"+s.ID, "data-node", s.ID),
			m.El("summary", attrs("class", "row"),
				box("stepid", name...),
				m.El("span", attrs("class", "step-kind"), m.Text(s.Kind)),
				box("timeline-cell", waterfallSVG(s, r, state, bounds)),
				badge(state),
				text("time", elapsed)),
			box("fields", box("facts", fields...), m.Fragment(private...))))
	}
	sub := "Plan only"
	if r.ID != "" {
		sub = fmt.Sprintf("Resumes · %d", r.Resumes)
	}
	head := box("step-head",
		text("span", "Step"),
		m.El("span", attrs("class", "step-kind"), m.Text("Kind")),
		m.El("span", attrs("class", "timeline-cell"), m.Text("Timeline")),
		text("span", "Status"),
		text("span", "Duration"))
	return box("panel steps-panel",
		box("caption", text("h2", "Step details"),
			box("caption-meta",
				text("span", sub),
				m.El("button", attrs("type", "button", "class", "ghost-btn toggle-all-steps", "data-expanded", "false"), m.Text("Expand all")))),
		head,
		m.Fragment(rows...))
}
