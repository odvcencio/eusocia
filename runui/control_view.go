package runui

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	m "m31labs.dev/gosx/markup"
)

func renderControl(cb ControlBackend, envs []Environment, tab, env, runID, workflowSel string, page bool) string {
	switch tab {
	case "overview", "workflows", "dispatch":
	default:
		tab = cb.DefaultTab()
		if tab == "" {
			tab = "overview"
		}
	}

	var main m.Node
	switch tab {
	case "overview":
		ov, err := cb.Overview()
		var body m.Node
		if err != nil {
			body = box("empty", text("h1", "Overview unavailable"), box("notice", m.Text(err.Error())))
		} else {
			body = renderOverview(ov)
		}
		main = m.El("main", attrs("class", "single-pane", "data-tab", "overview"), m.El("article", attrs("class", "wide-article"), body))

	case "dispatch":
		wfs, _ := cb.Workflows()
		body := renderDispatch(wfs, workflowSel, cb.Schema(), cb.LabelsHidden())
		main = m.El("main", attrs("class", "single-pane", "data-tab", "dispatch"), m.El("article", attrs("class", "wide-article"), body))

	default:
		e, r := selectEnvAndRun(envs, env, runID)
		var events []EventSummary
		if r.ID != "" {
			events, _ = cb.RunEvents(r.ID)
		}
		var body m.Node
		if e.Plan == "" {
			if e.CompileError != "" {
				body = box("empty", text("h1", e.Pipeline), box("notice", m.Text(e.CompileError)))
			} else if len(envs) == 0 {
				body = box("empty",
					text("h1", "No workspace workflows yet"),
					text("p", "Create a new .eus workflow in Dispatch or add a .eus file to your workspace and Rescan."),
					m.El("a", attrs("class", "link-btn primary-link", "href", "?tab=dispatch"), m.Text("Dispatch workflow")))
			} else {
				body = box("empty", text("h1", "Waiting for a runner"), text("p", "Select a workflow or rescan the workspace."))
			}
		} else {
			body = dashboard(e, r, events, true)
		}
		main = m.El("main", attrs("data-tab", "workflows"), rail(envs, e, r, true), m.El("article", body))
	}

	return finishDocument(main, page, tab, true)
}

func selectChevron() m.Node {
	return m.El("svg", attrs("class", "select-chevron", "viewBox", "0 0 12 8", "width", "12", "height", "8", "aria-hidden", "true"),
		m.El("path", attrs("d", "M1 1.5 6 6.5 11 1.5", "fill", "none", "stroke", "currentColor", "stroke-width", "1.6", "stroke-linecap", "round", "stroke-linejoin", "round")))
}

func renderOverview(ov Overview) m.Node {
	header := box("heading",
		box("identity",
			text("h1", "Control center"),
			text("p", fmt.Sprintf("Workspace %s · %d workflows · %d active runs", ov.Workspace, ov.WorkflowCount, ov.ActiveRuns))),
		box("actions",
			m.El("button", attrs("type", "button", "id", "rescan-btn"), m.Text("Rescan workflows")),
			m.El("a", attrs("class", "link-btn primary-link", "href", "?tab=dispatch"), m.Text("Dispatch workflow"))))

	durLabel := "—"
	if ov.Metrics.Duration.P50MS > 0 || ov.Metrics.Duration.P95MS > 0 {
		durLabel = fmt.Sprintf("%s / %s", duration(ov.Metrics.Duration.P50MS), duration(ov.Metrics.Duration.P95MS))
	}
	passLabel := "—"
	if ov.Metrics.Passed+ov.Metrics.Failed > 0 {
		passLabel = fmt.Sprintf("%.1f%%", ov.Metrics.PassRatePct)
	}
	cacheLabel := "—"
	if ov.Metrics.TotalSteps > 0 {
		cacheLabel = fmt.Sprintf("%.1f%%", ov.Metrics.CacheRatePct)
	}

	kpis := box("metrics fleet-metrics",
		metric("Total runs", fmt.Sprint(ov.Metrics.TotalRuns)),
		metric("Pass rate", passLabel),
		metric("Latency p50 / p95", durLabel),
		metric("Cache hit rate", cacheLabel),
		metric("Total cost", fmt.Sprintf("$%.6f", float64(ov.Metrics.TotalCostMicros)/1e6)),
		metric("Needs attention", fmt.Sprint(len(ov.Attention))))

	var attentionNode m.Node
	if len(ov.Attention) > 0 {
		var rows []m.Node
		for _, item := range ov.Attention {
			var btns []m.Node
			envStub := Environment{ID: item.EnvID, Plan: item.Plan, Online: item.EnvID != ""}
			runStub := Run{ID: item.RunID, Revision: item.Revision, Node: item.Node}
			for _, a := range item.Actions {
				btns = append(btns, button(a, envStub, runStub))
			}
			href := "?tab=workflows"
			if item.EnvID != "" {
				href += "&env=" + url.QueryEscape(item.EnvID)
			}
			href += "&run=" + url.QueryEscape(item.RunID)
			btns = append(btns, m.El("a", attrs("class", "link-btn", "href", href), m.Text("Inspect")))
			rows = append(rows, box("attention-row",
				box("attention-info",
					text("b", item.Pipeline),
					text("code", tail(item.RunID)),
					badge(item.Status),
					m.El("span", attrs("class", "attention-reason"), m.Text(item.Reason))),
				box("actions", btns...)))
		}
		attentionNode = box("panel attention-panel",
			box("caption", text("h2", "Needs attention"), text("span", fmt.Sprintf("%d runs", len(ov.Attention)))),
			m.Fragment(rows...))
	}

	trendNode := trendChartPanel(ov.Trend, ov.Metrics.Duration)
	analytics := box("analytics-grid", pipelinesPanel(ov.Pipelines), stepRollupsPanel(ov.StepRollups))
	ledger := ledgerPanel(ov)

	return box("workspace control-workspace", header, kpis, attentionNode, trendNode, analytics, ledger)
}

func trendChartPanel(points []TrendPoint, dm DurationMetrics) m.Node {
	if len(points) == 0 {
		return box("panel trend-panel",
			box("caption", text("h2", "Run duration trend"), text("span", "No recorded runs yet")),
			box("panel-empty", text("p", "Dispatch a workflow to see duration, outcome trends, and step rollups here.")))
	}
	maxMS := dm.MaxMS
	for _, p := range points {
		if p.DurationMS > maxMS {
			maxMS = p.DurationMS
		}
	}
	if maxMS < 10 {
		maxMS = 10
	}

	const width = 600.0
	const height = 120.0
	const padY = 10.0
	usableH := height - padY*2

	var els []m.Node
	for _, frac := range []float64{0.25, 0.5, 0.75} {
		y := padY + usableH*frac
		els = append(els, m.El("line", attrs("class", "trend-grid", "x1", "0", "y1", fmt.Sprintf("%.1f", y), "x2", "600", "y2", fmt.Sprintf("%.1f", y))))
	}
	if dm.P95MS > 0 {
		p95Y := height - padY - (float64(dm.P95MS)/float64(maxMS))*usableH
		els = append(els, m.El("line", attrs("class", "trend-p95", "x1", "0", "y1", fmt.Sprintf("%.1f", p95Y), "x2", "600", "y2", fmt.Sprintf("%.1f", p95Y))))
	}

	n := len(points)
	slotW := width / float64(n)
	barW := slotW * 0.68
	if barW > 22 {
		barW = 22
	}
	if barW < 4 {
		barW = 4
	}
	for i, pt := range points {
		frac := float64(pt.DurationMS) / float64(maxMS)
		barH := frac * usableH
		if barH < 6 {
			barH = 6
		}
		x := float64(i)*slotW + (slotW-barW)/2
		y := height - padY - barH
		cls := "trend-bar " + runFilterGroup(pt.Status)
		tip := fmt.Sprintf("%s · %s · %s · %s", pt.Pipeline, tail(pt.RunID), titles[pt.Status], duration(pt.DurationMS))
		els = append(els, m.El("rect", attrs(
			"class", cls,
			"x", fmt.Sprintf("%.2f", x),
			"y", fmt.Sprintf("%.2f", y),
			"width", fmt.Sprintf("%.2f", barW),
			"height", fmt.Sprintf("%.2f", barH),
			"rx", "2",
		), text("title", tip)))
	}

	meta := fmt.Sprintf("Last %d runs · max %s", len(points), duration(maxMS))
	return box("panel trend-panel",
		box("caption", text("h2", "Run duration trend"), text("span", meta)),
		box("trend-wrap", m.El("svg", attrs("class", "trend-svg", "viewBox", "0 0 600 120", "preserveAspectRatio", "none", "role", "img", "aria-label", meta), m.Fragment(els...))))
}

func pipelinesPanel(pipes []PipelineMetric) m.Node {
	if len(pipes) == 0 {
		return box("panel",
			box("caption", text("h2", "Pipelines"), text("span", "0 pipelines")),
			box("panel-empty", text("p", "No pipeline execution metrics yet.")))
	}
	var rows []m.Node
	for _, p := range pipes {
		href := "?tab=workflows"
		if p.EnvID != "" {
			href += "&env=" + url.QueryEscape(p.EnvID)
		}
		pctW := fmt.Sprintf("%.2f", p.PassRatePct)
		bar := m.El("svg", attrs("class", "mini-bar", "viewBox", "0 0 100 6", "preserveAspectRatio", "none", "aria-hidden", "true"),
			m.El("rect", attrs("class", "mini-track", "x", "0", "y", "0", "width", "100", "height", "6", "rx", "3")),
			m.El("rect", attrs("class", "mini-fill ok", "x", "0", "y", "0", "width", pctW, "height", "6", "rx", "3")))
		rows = append(rows, m.El("tr",
			m.El("td", m.El("a", attrs("class", "table-link", "href", href), text("b", p.Pipeline))),
			m.El("td", text("code", fmt.Sprint(p.Runs))),
			m.El("td", box("bar-cell", bar, text("code", fmt.Sprintf("%.0f%%", p.PassRatePct)))),
			m.El("td", text("code", duration(p.P50MS))),
			m.El("td", text("code", fmt.Sprintf("$%.6f", float64(p.TotalCostMicros)/1e6)))))
	}
	table := m.El("table", attrs("class", "data-table"),
		m.El("thead", m.El("tr", text("th", "Pipeline"), text("th", "Runs"), text("th", "Pass rate"), text("th", "P50"), text("th", "Cost"))),
		m.El("tbody", m.Fragment(rows...)))
	return box("panel",
		box("caption", text("h2", "Pipelines"), text("span", fmt.Sprintf("%d total", len(pipes)))),
		box("table-scroll", table))
}

func stepRollupsPanel(rollups []StepKindMetric) m.Node {
	if len(rollups) == 0 {
		return box("panel",
			box("caption", text("h2", "Step rollups"), text("span", "0 step kinds")),
			box("panel-empty", text("p", "Step-kind latency and cost rollups appear once steps run.")))
	}
	maxCount := 1
	for _, r := range rollups {
		if r.Count > maxCount {
			maxCount = r.Count
		}
	}
	var rows []m.Node
	for _, r := range rollups {
		w := fmt.Sprintf("%.2f", float64(r.Count)*100.0/float64(maxCount))
		bar := m.El("svg", attrs("class", "mini-bar", "viewBox", "0 0 100 6", "preserveAspectRatio", "none", "aria-hidden", "true"),
			m.El("rect", attrs("class", "mini-track", "x", "0", "y", "0", "width", "100", "height", "6", "rx", "3")),
			m.El("rect", attrs("class", "mini-fill accent", "x", "0", "y", "0", "width", w, "height", "6", "rx", "3")))
		rows = append(rows, m.El("tr",
			m.El("td", text("code", r.Kind)),
			m.El("td", box("bar-cell", bar, text("code", fmt.Sprint(r.Count)))),
			m.El("td", text("code", duration(int64(r.MeanMS)))),
			m.El("td", text("code", duration(r.P95MS))),
			m.El("td", text("code", fmt.Sprintf("$%.6f", float64(r.CostMicros)/1e6)))))
	}
	table := m.El("table", attrs("class", "data-table"),
		m.El("thead", m.El("tr", text("th", "Kind"), text("th", "Count"), text("th", "Mean"), text("th", "P95"), text("th", "Cost"))),
		m.El("tbody", m.Fragment(rows...)))
	return box("panel",
		box("caption", text("h2", "Step rollups"), text("span", fmt.Sprintf("%d kinds", len(rollups)))),
		box("table-scroll", table))
}

func ledgerPanel(ov Overview) m.Node {
	pipeSeen := map[string]bool{}
	pipeOpts := []m.Node{m.El("option", attrs("value", ""), m.Text("All pipelines"))}
	for _, r := range ov.Runs {
		if r.Pipeline != "" && !pipeSeen[r.Pipeline] {
			pipeSeen[r.Pipeline] = true
			pipeOpts = append(pipeOpts, m.El("option", attrs("value", r.Pipeline), m.Text(r.Pipeline)))
		}
	}

	filterTab := func(val, labelText string, active bool) m.Node {
		cls := "ledger-tab"
		sel := "false"
		if active {
			cls += " is-active"
			sel = "true"
		}
		return m.El("button", attrs("type", "button", "role", "tab", "class", cls, "data-status", val, "aria-selected", sel), m.Text(labelText))
	}

	controls := box("ledger-controls",
		m.El("input", attrs("type", "search", "id", "ledger-search", "class", "text-input", "placeholder", "Search run ID or pipeline…", "aria-label", "Search runs")),
		box("select-wrap",
			m.El("select", attrs("id", "ledger-pipeline", "class", "select-input", "aria-label", "Filter by pipeline"), m.Fragment(pipeOpts...)),
			selectChevron()),
		m.El("div", attrs("class", "ledger-filter", "role", "tablist", "aria-label", "Filter all runs by status"),
			filterTab("all", "All", true),
			filterTab("running", "Running", false),
			filterTab("waiting", "Waiting", false),
			filterTab("failed", "Failed", false),
			filterTab("ok", "Passed", false),
			filterTab("recoverable", "Recoverable", false)))

	if len(ov.Runs) == 0 {
		return box("panel ledger-panel",
			box("caption", text("h2", "All runs"), text("span", "0 runs")),
			controls,
			box("panel-empty", text("p", "No runs recorded in this workspace yet.")))
	}

	var rows []m.Node
	for _, r := range ov.Runs {
		href := "?tab=workflows"
		if r.EnvID != "" {
			href += "&env=" + url.QueryEscape(r.EnvID)
		}
		href += "&run=" + url.QueryEscape(r.RunID)
		when, _ := time.Parse(time.RFC3339Nano, r.Started)
		startedStr := "—"
		if !when.IsZero() {
			startedStr = when.UTC().Format("Jan 02 · 15:04:05")
		}
		recFlag := "no"
		if r.Recoverable != "" {
			recFlag = "yes"
		}
		searchText := strings.ToLower(r.RunID + " " + r.Pipeline + " " + r.EnvID + " " + r.Node)
		rows = append(rows, m.El("tr",
			attrs("class", "ledger-row", "data-status", runFilterGroup(r.Status), "data-recoverable", recFlag, "data-pipeline", r.Pipeline, "data-search", searchText),
			m.El("td", m.El("a", attrs("class", "table-link", "href", href, "title", r.RunID), text("code", tail(r.RunID)))),
			m.El("td", m.El("a", attrs("class", "table-link", "href", href), text("b", r.Pipeline))),
			m.El("td", badge(r.Status)),
			m.El("td", text("code", fmt.Sprintf("%d/%d", r.StepDone, r.StepTotal))),
			m.El("td", text("code", duration(r.DurationMS))),
			m.El("td", text("code", fmt.Sprint(r.CacheHits))),
			m.El("td", text("code", fmt.Sprintf("$%.6f", float64(r.CostMicros)/1e6))),
			m.El("td", text("time", startedStr))))
	}

	table := m.El("table", attrs("class", "data-table ledger-table"),
		m.El("thead", m.El("tr", text("th", "Run"), text("th", "Pipeline"), text("th", "Status"), text("th", "Steps"), text("th", "Duration"), text("th", "Cache"), text("th", "Cost"), text("th", "Started"))),
		m.El("tbody", m.Fragment(rows...)))

	return box("panel ledger-panel",
		box("caption", text("h2", "All runs"), text("span", fmt.Sprintf("%d runs", len(ov.Runs)))),
		controls,
		box("table-scroll", table),
		m.El("p", attrs("class", "ledger-empty", "hidden", ""), m.Text("No runs match the active filters.")))
}

func eventsPanel(events []EventSummary) m.Node {
	var body m.Node
	if len(events) == 0 {
		body = box("panel-empty", text("p", "No durable journal events recorded for this run yet."))
	} else {
		var rows []m.Node
		for _, ev := range events {
			when, _ := time.Parse(time.RFC3339Nano, ev.At)
			atStr := ev.At
			if !when.IsZero() {
				atStr = when.UTC().Format("15:04:05.000")
			}
			nodeCol := "—"
			if ev.Node != "" {
				nodeCol = nodeName(ev.Node)
			}
			durCol := "—"
			if ev.DurationMS > 0 {
				durCol = duration(ev.DurationMS)
			} else if ev.Cached {
				durCol = "Cached"
			}
			costCol := "—"
			if ev.CostMicros > 0 {
				costCol = fmt.Sprintf("$%.6f", float64(ev.CostMicros)/1e6)
			}
			statusCol := ev.Status
			if statusCol == "" && ev.WaitKind != "" {
				statusCol = ev.WaitKind
			}
			if statusCol == "" {
				statusCol = "—"
			}
			rows = append(rows, m.El("tr",
				m.El("td", text("code", fmt.Sprintf("#%d", ev.Seq))),
				m.El("td", text("time", atStr)),
				m.El("td", text("code", ev.Kind)),
				m.El("td", text("code", nodeCol)),
				m.El("td", text("code", statusCol)),
				m.El("td", text("code", durCol)),
				m.El("td", text("code", costCol))))
		}
		body = box("table-scroll", m.El("table", attrs("class", "data-table"),
			m.El("thead", m.El("tr", text("th", "Seq"), text("th", "Time"), text("th", "Event"), text("th", "Step"), text("th", "Outcome"), text("th", "Duration"), text("th", "Cost"))),
			m.El("tbody", m.Fragment(rows...))))
	}
	return box("panel events-panel",
		box("caption", text("h2", "Durable event timeline"), text("span", fmt.Sprintf("%d events", len(events)))),
		body)
}

func renderDispatch(wfs []WorkflowEntry, selectedWorkflow string, catalog SchemaCatalog, labelsHidden bool) m.Node {
	header := box("heading",
		box("identity",
			text("h1", "Dispatch workflow"),
			text("p", "Check, slice, parameterize, and launch workspace workflows or write new .eus programs safely before running.")))

	var wfOpts []m.Node
	var initialParams []ParamSpec
	var initialNodes []string
	if len(wfs) == 0 {
		wfOpts = append(wfOpts, m.El("option", attrs("value", ""), m.Text("No workspace .eus workflows found")))
	} else {
		for i, wf := range wfs {
			paramsJSON, _ := json.Marshal(wf.Params)
			nodeNames := make([]string, 0, len(wf.Steps))
			for _, st := range wf.Steps {
				nodeNames = append(nodeNames, nodeName(st.ID))
			}
			nodesJSON, _ := json.Marshal(nodeNames)
			labelText := fmt.Sprintf("%s (%s · %d steps)", wf.ID, wf.Pipeline, wf.StepCount)
			if wf.CompileError != "" {
				labelText = fmt.Sprintf("%s (compile error)", wf.ID)
			}
			optAttrs := attrs("value", wf.ID, "data-params", string(paramsJSON), "data-nodes", string(nodesJSON))
			selected := (selectedWorkflow != "" && wf.ID == selectedWorkflow) || (selectedWorkflow == "" && i == 0)
			if selected {
				optAttrs = append(optAttrs, m.Attr("selected", ""))
				initialParams = wf.Params
				initialNodes = nodeNames
			}
			wfOpts = append(wfOpts, m.El("option", optAttrs, m.Text(labelText)))
		}
	}

	var paramInputs []m.Node
	for _, p := range initialParams {
		placeholder := p.Default
		if p.Required {
			placeholder = "Required (" + p.Type + ")"
		}
		paramInputs = append(paramInputs, box("field",
			m.El("label", attrs("class", "field-label", "for", "param-"+p.Name), m.Text(fmt.Sprintf("%s (%s)", p.Name, p.Type))),
			m.El("input", attrs("type", "text", "id", "param-"+p.Name, "class", "text-input dispatch-param-input", "data-param", p.Name, "value", p.Default, "placeholder", placeholder))))
	}
	if len(paramInputs) == 0 {
		paramInputs = append(paramInputs, m.El("p", attrs("class", "field-hint"), m.Text("No parameters declared on this workflow.")))
	}

	nodeHints := "All steps (optional comma-separated node names)"
	if len(initialNodes) > 0 {
		nodeHints = "Available: " + strings.Join(initialNodes, ", ")
	}

	modeTabs := m.El("div", attrs("class", "dispatch-mode", "role", "tablist", "aria-label", "Dispatch mode"),
		m.El("button", attrs("type", "button", "role", "tab", "class", "mode-tab is-active", "data-mode", "workspace", "aria-selected", "true"), m.Text("Workspace workflow")),
		m.El("button", attrs("type", "button", "role", "tab", "class", "mode-tab", "data-mode", "source", "aria-selected", "false"), m.Text("Compose .eus")))

	workspacePanel := m.Fragment(
		box("field",
			m.El("label", attrs("class", "field-label", "for", "dispatch-workflow"), m.Text("Workflow file")),
			box("select-wrap",
				m.El("select", attrs("id", "dispatch-workflow", "class", "select-input"), m.Fragment(wfOpts...)),
				selectChevron())),
		box("field",
			m.El("p", attrs("class", "field-label"), m.Text("Parameters")),
			m.El("div", attrs("id", "dispatch-params", "class", "param-list"), m.Fragment(paramInputs...))))

	var sourcePanel m.Node
	if labelsHidden {
		sourcePanel = m.El("div", attrs("id", "panel-source", "class", "mode-panel", "hidden", ""),
			box("notice", m.Text("Inline .eus authoring is disabled when --redact-labels is enabled.")))
	} else {
		sourcePanel = m.El("div", attrs("id", "panel-source", "class", "mode-panel", "hidden", ""),
			box("split-fields",
				box("field",
					m.El("label", attrs("class", "field-label", "for", "dispatch-template"), m.Text("Starter template")),
					box("select-wrap",
						m.El("select", attrs("id", "dispatch-template", "class", "select-input"),
							m.El("option", attrs("value", ""), m.Text("Choose starter…")),
							m.El("option", attrs("value", "basic"), m.Text("Basic check + build")),
							m.El("option", attrs("value", "approval"), m.Text("Parallel + approval gate")),
							m.El("option", attrs("value", "params"), m.Text("Parameterized job"))),
						selectChevron())),
				box("field",
					m.El("label", attrs("class", "field-label", "for", "dispatch-save-as"), m.Text("Save as (optional)")),
					m.El("input", attrs("type", "text", "id", "dispatch-save-as", "class", "text-input", "placeholder", "examples/custom.eus")))),
			box("field",
				m.El("label", attrs("class", "field-label", "for", "dispatch-source"), m.Text("Eusocia pipeline (.eus)")),
				m.El("textarea", attrs("id", "dispatch-source", "class", "code-editor", "rows", "14", "spellcheck", "false", "placeholder", "pipeline \"custom\" {\n  exec \"hello\" {\n    argv = [\"echo\", \"ready\"]\n  }\n}"))),
			schemaDrawer(catalog))
	}

	sliceAndControls := box("slice-controls",
		box("split-fields",
			box("field",
				m.El("label", attrs("class", "field-label", "for", "dispatch-from"), m.Text("From node (optional)")),
				m.El("input", attrs("type", "text", "id", "dispatch-from", "class", "text-input", "placeholder", "node_a"))),
			box("field",
				m.El("label", attrs("class", "field-label", "for", "dispatch-target"), m.Text("Target node (optional)")),
				m.El("input", attrs("type", "text", "id", "dispatch-target", "class", "text-input", "placeholder", "node_b")))),
		m.El("p", attrs("id", "dispatch-node-hint", "class", "field-hint"), m.Text(nodeHints)),
		m.El("label", attrs("class", "check-row"),
			m.El("input", attrs("type", "checkbox", "id", "dispatch-nocache")),
			m.Text("Bypass action cache (--no-cache)")))

	formActions := box("actions form-actions",
		m.El("button", attrs("type", "button", "id", "btn-check-plan", "class", "btn-secondary"), m.Text("Check & Explain")),
		m.El("button", attrs("type", "button", "id", "btn-dispatch-run", "class", "btn-primary"), m.Text("Dispatch run")))

	leftCard := box("panel dispatch-card",
		box("caption", text("h2", "Configure run"), text("span", "Pure check before launch")),
		box("dispatch-body",
			modeTabs,
			m.El("div", attrs("id", "panel-workspace", "class", "mode-panel"), workspacePanel),
			sourcePanel,
			sliceAndControls,
			formActions))

	rightCard := box("panel preview-card",
		box("caption", text("h2", "Plan & Diagnostics preview"), text("span", "Static analysis")),
		m.El("div", attrs("id", "dispatch-preview", "class", "dispatch-preview"),
			text("p", "Click Check & Explain to inspect the compiled wave plan or compiler diagnostics.")))

	return box("workspace dispatch-workspace", header, box("dispatch-grid", leftCard, rightCard))
}

func schemaDrawer(catalog SchemaCatalog) m.Node {
	var chips []m.Node
	var first *SchemaKind
	for i := range catalog.Kinds {
		k := &catalog.Kinds[i]
		if first == nil {
			first = k
		}
		attrsJSON, _ := json.Marshal(k.Attributes)
		cls := "schema-chip"
		if i == 0 {
			cls += " is-active"
		}
		chips = append(chips, m.El("button", attrs(
			"type", "button",
			"class", cls,
			"data-kind", k.Name,
			"data-desc", k.Description,
			"data-snippet", k.Snippet,
			"data-attrs", string(attrsJSON),
		), m.Text(k.Name)))
	}

	var detailChildren []m.Node
	if first != nil {
		var attrItems []m.Node
		for _, a := range first.Attributes {
			if len(attrItems) >= 8 {
				break
			}
			reqTag := "optional"
			if a.Required {
				reqTag = "required"
			}
			attrItems = append(attrItems, m.El("li",
				text("code", a.Name),
				m.El("span", attrs("class", "schema-attr-meta"), m.Text(fmt.Sprintf("%s · %s", a.Type, reqTag)))))
		}
		detailChildren = append(detailChildren,
			box("schema-detail-head",
				text("strong", first.Name),
				m.El("button", attrs("type", "button", "id", "btn-insert-snippet", "class", "btn-secondary", "data-snippet", first.Snippet), m.Text("Insert snippet"))),
			m.El("p", attrs("class", "field-hint"), m.Text(first.Description)),
			m.El("ul", attrs("class", "schema-attr-list"), m.Fragment(attrItems...)))
	}

	summaryTitle := "Kind reference"
	if catalog.Dialect != "" {
		summaryTitle = fmt.Sprintf("Kind reference · %s@%s", catalog.Dialect, catalog.Version)
	}
	return m.El("details", attrs("class", "schema-drawer", "data-key", "schema-ref"),
		text("summary", summaryTitle),
		box("schema-body",
			m.El("input", attrs("type", "search", "id", "schema-filter", "class", "text-input", "placeholder", "Filter kinds (exec, approve, pause, cell…)", "aria-label", "Filter dialect kinds")),
			box("schema-chips", chips...),
			m.El("div", attrs("id", "schema-detail", "class", "schema-detail"), m.Fragment(detailChildren...))))
}
