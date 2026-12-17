package runui

import (
	"fmt"
	m "m31labs.dev/gosx/markup"
	"net/url"
	"strings"
	"time"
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
	var body m.Node
	if e.Plan == "" {
		body = box("empty", text("h1", "Waiting for a runner"), text("p", "Connect the worker for this environment to load its workflow."))
	} else {
		body = dashboard(e, r)
	}
	main := m.El("main", rail(envs, e, r), m.El("article", body))
	if !page {
		return m.RenderHTML(main)
	}
	return "<!doctype html>" + m.RenderHTML(m.El("html", attrs("lang", "en"),
		m.El("head", m.El("meta", attrs("charset", "utf-8")), m.El("meta", attrs("name", "viewport", "content", "width=device-width,initial-scale=1")), text("title", "Run console · Eusocia"),
			m.El("link", attrs("rel", "icon", "href", "static/mark.svg")), m.El("link", attrs("rel", "stylesheet", "href", "static/app.css")), m.El("script", attrs("defer", "", "src", "static/app.js"))),
		m.El("body", m.El("header", m.El("img", attrs("src", "static/mark.svg", "alt", "", "width", "31", "height", "31")), text("strong", "Eusocia"), text("span", "Run console"), m.El("a", attrs("href", "webmcp.json", "target", "_blank", "rel", "noreferrer"), m.Text("WebMCP ↗"))),
			main, m.El("div", attrs("id", "error", "role", "alert")))))
}

func rail(envs []Environment, e Environment, r Run) m.Node {
	nav := []m.Node{label("Environments")}
	for _, v := range envs {
		class := "machine"
		if v.ID == e.ID {
			class += " current"
		}
		state := "Offline"
		if v.Online {
			class += " live"
			state = "Online"
		}
		if v.Drained {
			state = "Drained"
			class += " drained"
		}
		nav = append(nav, m.El("a", attrs("class", class, "href", "?env="+url.QueryEscape(v.ID)), m.El("i"), text("b", v.ID), text("span", state)))
	}
	nav = append(nav, label("Recent runs"))
	var list []m.Node
	for _, item := range e.Runs {
		class := "recent"
		if r.ID == item.ID {
			class += " current"
		}
		when, _ := time.Parse(time.RFC3339Nano, item.Started)
		list = append(list, m.El("a", attrs("class", class, "href", "?env="+url.QueryEscape(e.ID)+"&run="+url.QueryEscape(item.ID), "title", item.ID), text("code", tail(item.ID)), badge(item.Status), text("time", when.UTC().Format("Jan 02 · 15:04:05 UTC"))))
	}
	if len(list) == 0 {
		list = append(list, text("p", "No runs yet."))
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
func dashboard(e Environment, r Run) m.Node {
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
	if r.ID != "" {
		detail = r.ID
	}
	state := r.Status
	if state == "" {
		state = "ready"
	}
	var actions, alerts []m.Node
	if r.ID != "" {
		actions = append(actions, m.El("button", attrs("type", "button", "data-action", "get_run", "data-environment", e.ID, "data-run_id", r.ID), m.Text("Download report")))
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
		if state == "waiting" {
			title = "Waiting at " + nodeName(r.Node)
			hint = "The runner saved its progress. Resume when ready."
			if r.Wait == "approve" {
				hint = "Review the pinned workflow before deciding."
			}
			if r.Decision != "" {
				title = titles[r.Decision] + " · " + nodeName(r.Node)
				hint = "Decision recorded. Resume to apply it."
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
	metrics := box("metrics", metric("Completed", fmt.Sprintf("%d / %d", done, len(e.Steps))), metric("Step time", duration(work)), metric("Cache hits", fmt.Sprint(hits)), metric(price, fmt.Sprintf("$%.6f", float64(cost)/1e6)))
	return box("workspace",
		box("context", text("b", e.ID), text("span", location), button(manage, e, Run{})),
		box("heading", box("identity", box("headline", text("h1", e.Pipeline), badge(state)), text("code", detail)), box("actions", actions...)),
		m.Fragment(alerts...), metrics, privacy(e), graph(e, r), steps(e, r),
		m.El("details", attrs("data-key", "identity"), text("summary", "Workflow identity"), label("Plan"), text("code", e.Plan), label("Source SHA-256"), text("code", e.Source)))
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
			waves = append(waves, box("wave", label(fmt.Sprintf("Wave %02d", wave)), box("branch", group...)))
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
		group = append(group, m.El("section", attrs("class", "node "+state, "title", s.ID), box("kind", text("span", s.Kind), text("time", elapsed)), text("b", nodeName(s.ID)), badge(state)))
	}
	flush()
	return box("panel", box("caption", text("h2", "Execution plan"), text("span", fmt.Sprintf("%d waves", len(waves)))), box("canvas", box("waves", waves...)))
}
