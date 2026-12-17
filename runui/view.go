package runui

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	m "m31labs.dev/gosx/markup"
)

func attrs(kv ...string) m.AttrList {
	var a m.AttrList
	for i := 0; i < len(kv); i += 2 {
		a = append(a, m.Attr(kv[i], kv[i+1]))
	}
	return a
}

func box(class string, n ...m.Node) m.Node {
	return m.El("div", attrs("class", class), m.Fragment(n...))
}

func text(tag, s string) m.Node { return m.El(tag, m.Text(s)) }
func label(s string) m.Node     { return text("small", s) }

func short(s string) string {
	if len(s) > 9 {
		return s[:9]
	}
	return s
}

func tail(s string) string {
	if len(s) > 8 {
		return s[len(s)-8:]
	}
	return s
}

func nodeName(id string) string { return id[strings.LastIndex(id, ".")+1:] }

func duration(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%d ms", ms)
	}
	if ms < 60000 {
		return fmt.Sprintf("%.2f s", float64(ms)/1000)
	}
	return fmt.Sprintf("%dm %02ds", ms/60000, ms%60000/1000)
}

var titles = map[string]string{
	"ok": "Passed", "domain_failed": "Failed", "infra_error": "Error", "waiting": "Waiting", "running": "Running", "skipped": "Skipped", "blocked": "Blocked", "canceled": "Canceled", "pending": "Pending", "ready": "Ready",
	"approved": "Approved", "rejected": "Rejected", "signaled": "Signaled",
}

func badge(status string) m.Node {
	title, ok := titles[status]
	if !ok {
		title = "Unknown"
		status = "unknown"
	}
	return m.El("span", attrs("class", "badge "+status), m.El("i"), m.Text(title))
}

func render(envs []Environment, env, id string, page bool) string {
	e, r := selectEnvAndRun(envs, env, id)
	var body m.Node
	if e.Plan == "" {
		if e.CompileError != "" {
			body = box("empty", text("h1", e.Pipeline), box("notice", m.Text(e.CompileError)))
		} else {
			body = box("empty", text("h1", "Waiting for a runner"), text("p", "Connect the worker for this environment to load its workflow."))
		}
	} else {
		body = dashboard(e, r, nil, false)
	}
	main := m.El("main", rail(envs, e, r, false), m.El("article", body))
	return finishDocument(main, page, "", false)
}

func selectEnvAndRun(envs []Environment, env, id string) (Environment, Run) {
	var e Environment
	if len(envs) > 0 {
		e = envs[0]
	}
	for _, item := range envs {
		if item.ID == env {
			e = item
		}
	}
	r, ok := e.Find(id)
	if !ok && len(e.Runs) > 0 {
		r = e.Runs[0]
	}
	return e, r
}

func finishDocument(main m.Node, page bool, activeTab string, isControl bool) string {
	if !page {
		return m.RenderHTML(main)
	}
	dialog := m.El("dialog", attrs("id", "confirm-dialog", "class", "modal", "aria-labelledby", "confirm-title"),
		m.El("h3", attrs("id", "confirm-title"), m.Text("Confirm action")),
		m.El("p", attrs("id", "confirm-body")),
		box("modal-actions",
			m.El("button", attrs("type", "button", "id", "confirm-cancel"), m.Text("Cancel")),
			m.El("button", attrs("type", "button", "id", "confirm-ok", "class", "danger-btn"), m.Text("Confirm"))))
	var nav m.Node
	if isControl {
		navLink := func(tabID, labelText string) m.Node {
			cls := "nav-tab"
			a := attrs("class", cls, "href", "?tab="+tabID)
			if activeTab == tabID {
				cls += " is-active"
				a = attrs("class", cls, "href", "?tab="+tabID, "aria-current", "page")
			}
			return m.El("a", a, m.Text(labelText))
		}
		nav = m.El("nav", attrs("class", "center-nav", "aria-label", "Control center"),
			navLink("overview", "Overview"),
			navLink("workflows", "Workflows"),
			navLink("dispatch", "Dispatch"))
	}
	brandLabel := "Run console"
	if isControl {
		brandLabel = "Control center"
	}
	header := m.El("header",
		box("brand",
			m.El("img", attrs("src", "static/mark.svg", "alt", "", "width", "28", "height", "28")),
			text("strong", "Eusocia"),
			m.El("span", attrs("class", "brand-sub"), m.Text(brandLabel))),
		nav,
		box("header-tools",
			m.El("button", attrs("type", "button", "id", "sync-toggle", "class", "tool-btn", "data-state", "live", "title", "Pause or resume live refresh"),
				m.El("i", attrs("class", "dot")),
				m.El("span", attrs("id", "sync-label"), m.Text("Live"))),
			m.El("button", attrs("type", "button", "id", "refresh-now", "class", "tool-btn", "title", "Refresh now (R)"), m.Text("Refresh")),
			m.El("button", attrs("type", "button", "id", "theme-toggle", "class", "tool-btn", "aria-pressed", "false", "title", "Toggle light or dark theme"), m.Text("Light")),
			m.El("a", attrs("class", "mcp-link", "href", "webmcp.json", "target", "_blank", "rel", "noreferrer"), m.Text("WebMCP ↗"))))
	pageTitle := "Run console · Eusocia"
	if isControl {
		pageTitle = "Control center · Eusocia"
	}
	return "<!doctype html>" + m.RenderHTML(m.El("html", attrs("lang", "en"),
		m.El("head", m.El("meta", attrs("charset", "utf-8")), m.El("meta", attrs("name", "viewport", "content", "width=device-width,initial-scale=1")), text("title", pageTitle),
			m.El("link", attrs("rel", "icon", "href", "static/mark.svg")), m.El("link", attrs("rel", "stylesheet", "href", "static/app.css")), m.El("script", attrs("defer", "", "src", "static/app.js"))),
		m.El("body", header, main, m.El("div", attrs("id", "error", "role", "alert")), dialog)))
}

func runFilterGroup(status string) string {
	switch status {
	case "ok":
		return "ok"
	case "waiting":
		return "waiting"
	case "domain_failed", "infra_error", "canceled":
		return "failed"
	case "running":
		return "running"
	default:
		return "other"
	}
}

func rail(envs []Environment, e Environment, r Run, isControl bool) m.Node {
	envHeading := "Environments"
	tabPrefix := ""
	if isControl {
		envHeading = "Workflows"
		tabPrefix = "tab=workflows&"
	}
	var nav []m.Node
	if isControl {
		nav = append(nav,
			box("rail-head",
				m.El("p", attrs("class", "rail-label"), m.Text(envHeading)),
				box("rail-tools",
					m.El("button", attrs("type", "button", "class", "ghost-btn rail-btn", "id", "rescan-btn", "title", "Rescan workspace workflows"), m.Text("Rescan")),
					m.El("a", attrs("class", "ghost-btn rail-btn", "href", "?tab=dispatch"), m.Text("+ New")))))
	} else {
		nav = append(nav, m.El("p", attrs("class", "rail-label"), m.Text(envHeading)))
	}
	for _, v := range envs {
		class := "machine"
		if v.ID == e.ID {
			class += " current"
		}
		state := "Offline"
		if v.CompileError != "" {
			state = "Error"
			class += " drained"
		} else if v.Online {
			class += " live"
			state = "Online"
			if len(v.Steps) > 0 && isControl {
				state = fmt.Sprintf("%d steps", len(v.Steps))
			}
		}
		if v.Drained {
			state = "Drained"
			class += " drained"
		}
		nav = append(nav, m.El("a", attrs("class", class, "href", "?"+tabPrefix+"env="+url.QueryEscape(v.ID), "title", v.ID), m.El("i"), text("b", v.ID), text("span", state)))
	}
	nav = append(nav,
		box("rail-head",
			m.El("p", attrs("class", "rail-label"), m.Text("Recent runs")),
			m.El("span", attrs("class", "rail-count"), m.Text(fmt.Sprint(len(e.Runs))))),
		m.El("div", attrs("class", "run-filter", "role", "tablist", "aria-label", "Filter recent runs"),
			m.El("button", attrs("type", "button", "role", "tab", "class", "filter-tab is-active", "data-filter", "all", "aria-selected", "true"), m.Text("All")),
			m.El("button", attrs("type", "button", "role", "tab", "class", "filter-tab", "data-filter", "waiting", "aria-selected", "false"), m.Text("Waiting")),
			m.El("button", attrs("type", "button", "role", "tab", "class", "filter-tab", "data-filter", "failed", "aria-selected", "false"), m.Text("Failed")),
			m.El("button", attrs("type", "button", "role", "tab", "class", "filter-tab", "data-filter", "ok", "aria-selected", "false"), m.Text("Passed"))))
	var list []m.Node
	for _, item := range e.Runs {
		class := "recent"
		if r.ID == item.ID {
			class += " current"
		}
		when, _ := time.Parse(time.RFC3339Nano, item.Started)
		doneCount := 0
		for _, res := range item.Steps {
			if res.Status == "ok" || res.Status == "skipped" {
				doneCount++
			}
		}
		meta := fmt.Sprintf("%d/%d steps", doneCount, len(e.Steps))
		if item.Recoverable != "" {
			meta += " · recoverable"
		}
		list = append(list, m.El("a",
			attrs("class", class, "href", "?"+tabPrefix+"env="+url.QueryEscape(e.ID)+"&run="+url.QueryEscape(item.ID), "title", item.ID, "data-status", runFilterGroup(item.Status)),
			text("code", tail(item.ID)),
			badge(item.Status),
			m.El("span", attrs("class", "recent-meta"), m.Text(meta)),
			text("time", when.UTC().Format("Jan 02 · 15:04:05 UTC"))))
	}
	if len(list) == 0 {
		list = append(list, text("p", "No runs yet."))
	} else {
		list = append(list, m.El("p", attrs("class", "empty-filter", "hidden", ""), m.Text("No matching runs.")))
	}
	return m.El("aside", m.Fragment(nav...), box("list", list...))
}

var labels = map[string]string{"enable": "Enable", "drain": "Drain", "start": "Run workflow", "approve": "Approve", "reject": "Reject", "resume": "Resume", "signal": "Send signal", "cancel": "Cancel run"}

func button(action string, e Environment, r Run) m.Node {
	a := attrs("type", "button", "aria-label", labels[action], "data-action", action, "data-environment", e.ID, "data-plan", e.Plan)
	if r.ID != "" {
		a = append(a, attrs("data-run_id", r.ID, "data-node", r.Node, "data-revision", r.Revision)...)
	}
	return m.El("button", a, m.Text(labels[action]))
}

func copyButton(value, ariaLabel string) m.Node {
	return m.El("button", attrs("type", "button", "class", "copy-btn", "data-copy", value, "aria-label", ariaLabel), m.Text("Copy"))
}

func progressBar(e Environment, r Run) m.Node {
	var passed, waiting, running, failed, pending int
	for _, s := range e.Steps {
		state, _ := stepState(s, r)
		switch state {
		case "ok", "skipped":
			passed++
		case "waiting":
			waiting++
		case "running":
			running++
		case "domain_failed", "infra_error", "canceled":
			failed++
		default:
			pending++
		}
	}
	type seg struct {
		cls   string
		count int
		label string
	}
	groups := []seg{
		{"seg-ok", passed, "passed"},
		{"seg-waiting", waiting, "waiting"},
		{"seg-running", running, "running"},
		{"seg-failed", failed, "failed"},
		{"seg-pending", pending, "pending"},
	}
	total := len(e.Steps)
	var rects []m.Node
	var summaryParts []string
	if total == 0 {
		rects = append(rects, m.El("rect", attrs("class", "seg-pending", "x", "0", "y", "0", "width", "100", "height", "6")))
		summaryParts = append(summaryParts, "0 steps")
	} else {
		x := 0.0
		for _, g := range groups {
			if g.count == 0 {
				continue
			}
			summaryParts = append(summaryParts, fmt.Sprintf("%d %s", g.count, g.label))
			w := float64(g.count) * 100.0 / float64(total)
			rects = append(rects, m.El("rect", attrs(
				"class", g.cls,
				"x", fmt.Sprintf("%.2f", x),
				"y", "0",
				"width", fmt.Sprintf("%.2f", w),
				"height", "6",
			)))
			x += w
		}
	}
	summaryText := strings.Join(summaryParts, " · ")
	return box("progress-wrap",
		box("progress-head", text("span", "Execution breakdown"), text("span", summaryText)),
		m.El("svg", attrs("class", "progress-svg", "viewBox", "0 0 100 6", "preserveAspectRatio", "none", "role", "img", "aria-label", summaryText), m.Fragment(rects...)))
}

func dashboard(e Environment, r Run, events []EventSummary, isControl bool) m.Node {
	location := "This machine"
	if e.Remote {
		location = "Remote worker"
	}
	if e.CPUs > 0 {
		location += fmt.Sprintf("  /  %d vCPU", e.CPUs)
	}
	manage := "drain"
	if e.Drained {
		manage = "enable"
	}
	detail := "Plan " + short(e.Plan)
	copyTarget := e.Plan
	if r.ID != "" {
		detail = r.ID
		copyTarget = r.ID
	}
	state := r.Status
	if state == "" {
		state = "ready"
	}
	var actions, alerts []m.Node
	if r.ID != "" {
		actions = append(actions, m.El("button", attrs("type", "button", "data-action", "get_run", "data-environment", e.ID, "data-run_id", r.ID), m.Text("Download report")))
	}
	if isControl && len(e.Params) > 0 {
		actions = append(actions, m.El("a", attrs("class", "link-btn", "href", "?tab=dispatch&workflow="+url.QueryEscape(e.ID)), m.Text("Dispatch with params")))
	}
	if e.CanStart() {
		actions = append(actions, button("start", e, Run{}))
	}
	if msg := e.Notice; msg != "" {
		alerts = append(alerts, box("notice", m.Text(msg)))
	}
	if !e.Online {
		alerts = append(alerts, box("notice", m.Text("Worker offline. Showing its last report.")))
	}
	if e.Drained {
		alerts = append(alerts, box("notice", m.Text("Drained. Existing runs can finish. New starts are disabled.")))
	}
	if e.Pending != "" {
		alerts = append(alerts, box("notice", m.Text("Sent to worker · "+labels[e.Pending])))
	}
	var controls []m.Node
	for _, a := range e.Actions(r) {
		controls = append(controls, button(a, e, r))
	}
	if len(controls) > 0 {
		title := "Run in progress"
		hint := "The runner is executing this plan."
		if r.Recoverable == "crashed_pid" && state == "running" && !e.Busy {
			title = "Worker exited · recoverable"
			hint = "The recorded worker process is no longer alive. Resume to continue from completed steps."
		} else if state == "waiting" {
			title = "Waiting at " + nodeName(r.Node)
			hint = "The runner saved its progress. Resume when ready."
			if r.Wait == "approve" {
				hint = "Review the pinned workflow before deciding."
			}
			if r.Decision != "" {
				title = titles[r.Decision] + " · " + nodeName(r.Node)
				hint = "Decision recorded. Resume to apply it."
			}
			if r.WaitUntil != "" {
				hint += " Wake scheduled: " + r.WaitUntil
			}
		} else if state != "running" {
			title = "Run stopped"
			hint = "Resume to retry failed work and reuse completed steps."
		}
		alerts = append(alerts, box("decision", box("copy", text("b", title), text("p", hint)), box("actions", controls...)))
	}
	var work int64
	done, hits := 0, 0
	for _, s := range r.Steps {
		work += s.Duration
		if s.Status == "ok" || s.Status == "skipped" {
			done++
		}
		if s.Cached {
			hits++
		}
	}
	price := "Step cost"
	cost := r.Cost
	if r.Estimate != nil {
		cost = *r.Estimate
		price = "Compute estimate"
	}
	metrics := box("metrics",
		metric("Completed", fmt.Sprintf("%d / %d", done, len(e.Steps))),
		metric("Step time", duration(work)),
		metric("Cache hits", fmt.Sprint(hits)),
		metric(price, fmt.Sprintf("$%.6f", float64(cost)/1e6)))
	identityDetails := m.El("details", attrs("class", "identity-details", "data-key", "identity"),
		text("summary", "Workflow identity"),
		label("Plan"),
		box("id-line", text("code", e.Plan), copyButton(e.Plan, "Copy plan hash")),
		label("Source SHA-256"),
		box("id-line", text("code", e.Source), copyButton(e.Source, "Copy source SHA-256")),
		m.El("p", attrs("class", "shortcuts-hint"), m.Text("Shortcuts: R refresh · / filter runs · Esc clear focus")))
	var extraPanels []m.Node
	if isControl && r.ID != "" {
		extraPanels = append(extraPanels, eventsPanel(events))
	}
	return box("workspace",
		box("context", text("b", e.ID), text("span", location), button(manage, e, Run{})),
		box("heading",
			box("identity", box("headline", text("h1", e.Pipeline), badge(state)), box("id-line", text("code", detail), copyButton(copyTarget, "Copy identifier"))),
			box("actions", actions...)),
		m.Fragment(alerts...), metrics, progressBar(e, r), privacy(e), graph(e, r), steps(e, r), m.Fragment(extraPanels...), identityDetails)
}

func metric(name, value string) m.Node { return box("stat", label(name), text("strong", value)) }

func stepState(s Step, r Run) (string, string) {
	if r.Node == s.ID && r.Wait != "" {
		return "waiting", ""
	}
	if v, ok := r.Steps[s.ID]; ok {
		if v.Cached {
			return v.Status, "Cached"
		}
		if v.Status == "blocked" || v.Status == "skipped" {
			return v.Status, ""
		}
		return v.Status, duration(v.Duration)
	}
	return "pending", ""
}

func graph(e Environment, r Run) m.Node {
	var waves, group []m.Node
	wave := 0
	flush := func() {
		if len(group) > 0 {
			waves = append(waves, box("wave", m.El("p", attrs("class", "wave-label"), m.Text(fmt.Sprintf("Wave %02d", wave))), box("branch", group...)))
			group = nil
		}
	}
	for _, s := range e.Steps {
		if s.Wave != wave {
			flush()
			wave = s.Wave
		}
		state, elapsed := stepState(s, r)
		if _, ok := titles[state]; !ok {
			state = "unknown"
		}
		metaText := ""
		if res, ok := r.Steps[s.ID]; ok && res.Attempt > 1 {
			metaText = fmt.Sprintf("Attempt %d", res.Attempt)
		} else if s.Secret == "sealed" {
			metaText = "Sealed"
		} else if s.Secret == "reference" {
			metaText = "Secret ref"
		}
		foot := []m.Node{badge(state)}
		if metaText != "" {
			foot = append(foot, m.El("span", attrs("class", "node-meta"), m.Text(metaText)))
		}
		group = append(group, m.El("button",
			attrs("type", "button", "class", "node "+state, "data-node", s.ID, "data-deps", strings.Join(s.Deps, ","), "title", s.ID),
			box("kind", text("span", s.Kind), text("time", elapsed)),
			text("b", nodeName(s.ID)),
			box("node-foot", foot...)))
	}
	flush()
	return box("panel plan-panel",
		box("caption", text("h2", "Execution plan"),
			box("caption-meta",
				text("span", fmt.Sprintf("%d waves · %d steps", len(waves), len(e.Steps))),
				m.El("button", attrs("type", "button", "class", "ghost-btn clear-selection", "hidden", ""), m.Text("Clear focus")))),
		box("canvas", box("graph-stage", m.El("svg", attrs("class", "dag-edges", "aria-hidden", "true")), box("waves", waves...))))
}
