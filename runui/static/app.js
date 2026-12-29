// All mutations go through the same GoSX tools/call endpoint as WebMCP.
const errorBox = document.querySelector('#error');
let serial = 0;
let refreshing = false;
let refreshPending = false;
let previous = '';
let submitting = false;
let selectedNode = '';
let activeFilter = 'all';
let syncPaused = false;
let ledgerSearch = '';
let ledgerPipeline = '';
let ledgerStatus = 'all';
let dispatchMode = 'workspace';
let sseConnected = false;
let checkTimer;
let pollTick = 0;

function showError(message) {
  errorBox.textContent = message;
  clearTimeout(showError.timer);
  showError.timer = setTimeout(() => errorBox.textContent = '', 5500);
}

function syncThemeButton() {
  const button = document.querySelector('#theme-toggle');
  if (!button) return;
  const light = document.documentElement.dataset.theme === 'light';
  button.textContent = light ? 'Dark' : 'Light';
  button.setAttribute('aria-pressed', String(light));
}

try {
  if (localStorage.getItem('eusocia-runui-theme') === 'light') {
    document.documentElement.dataset.theme = 'light';
  }
} catch {}
syncThemeButton();

function updateSyncState() {
  const button = document.querySelector('#sync-toggle');
  const label = document.querySelector('#sync-label');
  if (!button) return;
  const state = syncPaused ? 'paused' : button.dataset.state === 'offline' ? 'offline' : 'live';
  button.dataset.state = state;
  if (label) label.textContent = state === 'paused' ? 'Paused' : state === 'offline' ? 'Reconnecting' : (sseConnected ? 'Live · SSE' : 'Live');
}

function drawEdges() {
  const stage = document.querySelector('.graph-stage');
  const svg = document.querySelector('.dag-edges');
  const waves = document.querySelector('.waves');
  if (!stage || !svg) return;
  if (waves && getComputedStyle(waves).flexDirection === 'column') {
    svg.innerHTML = '';
    return;
  }

  const stageRect = stage.getBoundingClientRect();
  const width = Math.max(1, Math.round(stageRect.width));
  const height = Math.max(1, Math.round(stageRect.height));
  svg.setAttribute('viewBox', `0 0 ${width} ${height}`);
  svg.setAttribute('width', width);
  svg.setAttribute('height', height);
  svg.innerHTML = '';

  const nodes = [...stage.querySelectorAll('.node[data-node]')];
  const nodeMap = new Map(nodes.map(node => [node.dataset.node, node]));
  for (const node of nodes) {
    const nodeId = node.dataset.node;
    const dstRect = node.getBoundingClientRect();
    for (const dep of (node.dataset.deps || '').split(',').map(value => value.trim()).filter(Boolean)) {
      const source = nodeMap.get(dep);
      if (!source) continue;
      const srcRect = source.getBoundingClientRect();
      const x1 = srcRect.right - stageRect.left;
      const y1 = srcRect.top + srcRect.height / 2 - stageRect.top;
      const x2 = dstRect.left - stageRect.left;
      const y2 = dstRect.top + dstRect.height / 2 - stageRect.top;
      const dx = Math.max(24, Math.abs(x2 - x1) * 0.45);
      const path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
      path.setAttribute('class', 'dag-edge');
      path.setAttribute('data-from', dep);
      path.setAttribute('data-to', nodeId);
      path.setAttribute('d', `M ${x1} ${y1} C ${x1 + dx} ${y1}, ${x2 - dx} ${y2}, ${x2} ${y2}`);
      svg.append(path);
    }
  }
}

function applySelection() {
  const nodes = [...document.querySelectorAll('.node[data-node]')];
  const edges = [...document.querySelectorAll('.dag-edge[data-from][data-to]')];
  const clear = document.querySelector('.clear-selection');
  const nodeMap = new Map(nodes.map(node => [node.dataset.node, node]));
  const downstream = new Map();
  const upstream = new Map();
  for (const node of nodes) {
    const id = node.dataset.node;
    downstream.set(id, downstream.get(id) || []);
    upstream.set(id, upstream.get(id) || []);
    for (const dep of (node.dataset.deps || '').split(',').map(value => value.trim()).filter(Boolean)) {
      if (!nodeMap.has(dep)) continue;
      downstream.get(dep).push(id);
      upstream.get(id).push(dep);
    }
  }

  if (!selectedNode || !nodeMap.has(selectedNode)) {
    selectedNode = '';
    for (const node of nodes) node.classList.remove('is-selected', 'is-related', 'is-dim');
    for (const edge of edges) edge.classList.remove('is-highlight', 'is-dim');
    if (clear) clear.hidden = true;
    return;
  }

  const related = new Set([selectedNode]);
  const pathEdges = new Set();
  for (const adjacency of [upstream, downstream]) {
    const visited = new Set([selectedNode]);
    const queue = [selectedNode];
    while (queue.length) {
      const current = queue.shift();
      for (const next of adjacency.get(current) || []) {
        const from = adjacency === downstream ? current : next;
        const to = adjacency === downstream ? next : current;
        pathEdges.add(`${from}\u0000${to}`);
        related.add(next);
        if (!visited.has(next)) {
          visited.add(next);
          queue.push(next);
        }
      }
    }
  }
  for (const node of nodes) {
    const id = node.dataset.node;
    node.classList.toggle('is-selected', id === selectedNode);
    node.classList.toggle('is-related', id !== selectedNode && related.has(id));
    node.classList.toggle('is-dim', !related.has(id));
  }
  for (const edge of edges) {
    const from = edge.dataset.from;
    const to = edge.dataset.to;
    const onPath = related.has(from) && related.has(to) && pathEdges.has(`${from}\u0000${to}`);
    edge.classList.toggle('is-highlight', onPath);
    edge.classList.toggle('is-dim', !onPath);
  }
  if (clear) clear.hidden = false;
}

function applyFilter() {
  const tabs = document.querySelectorAll('.filter-tab[data-filter]');
  for (const tab of tabs) {
    const active = tab.dataset.filter === activeFilter;
    tab.classList.toggle('is-active', active);
    tab.setAttribute('aria-selected', String(active));
  }
  const items = [...document.querySelectorAll('.recent[data-status]')];
  let visible = 0;
  for (const item of items) {
    const show = activeFilter === 'all' || item.dataset.status === activeFilter;
    item.hidden = !show;
    if (show) visible++;
  }
  const empty = document.querySelector('.empty-filter');
  if (empty) empty.hidden = visible > 0;
}

function applyLedgerFilter() {
  const searchInput = document.querySelector('#ledger-search');
  if (searchInput && searchInput.value !== ledgerSearch) searchInput.value = ledgerSearch;
  const pipeSelect = document.querySelector('#ledger-pipeline');
  if (pipeSelect) {
    const hasOpt = [...pipeSelect.options].some(o => o.value === ledgerPipeline);
    pipeSelect.value = hasOpt ? ledgerPipeline : '';
  }
  const tabs = document.querySelectorAll('.ledger-tab[data-status]');
  for (const tab of tabs) {
    const active = tab.dataset.status === ledgerStatus;
    tab.classList.toggle('is-active', active);
    tab.setAttribute('aria-selected', String(active));
  }
  const q = ledgerSearch.trim().toLowerCase();
  const rows = [...document.querySelectorAll('.ledger-row')];
  let visible = 0;
  for (const row of rows) {
    const matchStatus =
      ledgerStatus === 'all' ||
      (ledgerStatus === 'recoverable' ? row.dataset.recoverable === 'yes' : row.dataset.status === ledgerStatus);
    const matchPipe = !ledgerPipeline || row.dataset.pipeline === ledgerPipeline;
    const matchQuery = !q || (row.dataset.search || '').includes(q);
    const show = matchStatus && matchPipe && matchQuery;
    row.hidden = !show;
    if (show) visible++;
  }
  const empty = document.querySelector('.ledger-empty');
  if (empty) empty.hidden = visible > 0 || rows.length === 0;
}

function syncDispatchMode() {
  const wsPanel = document.querySelector('#panel-workspace');
  const srcPanel = document.querySelector('#panel-source');
  const modeTabs = document.querySelectorAll('.mode-tab[data-mode]');
  if (!wsPanel || !srcPanel) return;
  wsPanel.hidden = dispatchMode !== 'workspace';
  srcPanel.hidden = dispatchMode !== 'source';
  for (const tab of modeTabs) {
    const active = tab.dataset.mode === dispatchMode;
    tab.classList.toggle('is-active', active);
    tab.setAttribute('aria-selected', String(active));
  }
  if (dispatchMode === 'workspace') {
    populateWorkflowParams();
  } else {
    const hint = document.querySelector('#dispatch-node-hint');
    if (hint) hint.textContent = 'All steps (optional comma-separated node names)';
  }
}

function populateWorkflowParams() {
  const sel = document.querySelector('#dispatch-workflow');
  const container = document.querySelector('#dispatch-params');
  const hint = document.querySelector('#dispatch-node-hint');
  if (!sel || !container) return;
  const opt = sel.selectedOptions?.[0];
  container.textContent = '';
  let params = [];
  let nodes = [];
  try {
    const parsed = JSON.parse(opt?.dataset?.params || '[]');
    if (Array.isArray(parsed)) params = parsed;
  } catch {}
  try {
    const parsed = JSON.parse(opt?.dataset?.nodes || '[]');
    if (Array.isArray(parsed)) nodes = parsed;
  } catch {}
  if (hint) {
    hint.textContent = nodes.length ? 'Available: ' + nodes.join(', ') : 'All steps (optional comma-separated node names)';
  }
  if (!params.length) {
    const p = document.createElement('p');
    p.className = 'field-hint';
    p.textContent = 'No parameters declared on this workflow.';
    container.append(p);
    return;
  }
  for (const p of params) {
    const wrap = document.createElement('div');
    wrap.className = 'field';
    const lbl = document.createElement('label');
    lbl.className = 'field-label';
    lbl.htmlFor = 'param-' + p.name;
    lbl.textContent = `${p.name} (${p.type})`;
    const input = document.createElement('input');
    input.type = 'text';
    input.id = 'param-' + p.name;
    input.className = 'text-input dispatch-param-input';
    input.dataset.param = p.name;
    input.value = p.default || '';
    input.placeholder = p.required ? `Required (${p.type})` : (p.default || '');
    wrap.append(lbl, input);
    container.append(wrap);
  }
}

const STARTER_TEMPLATES = {
  basic: `pipeline "quickcheck" {
  exec "lint" {
    argv = ["echo", "lint clean"]
  }

  exec "build" {
    after lint
    argv = ["echo", "build ok"]
  }
}`,
  approval: `pipeline "deploy" {
  exec "test" {
    argv = ["echo", "tests passed"]
  }

  exec "package" {
    argv = ["echo", "packaged artifact"]
  }

  approve "gate" {
    after test, package
    message = "Approve promotion to release?"
  }

  exec "promote" {
    after gate
    argv = ["echo", "promoted"]
  }
}`,
  params: `param target: string = "staging"
param dry_run: bool = true

pipeline "deploy_target" {
  exec "announce" {
    argv = ["echo", "target", target, "dry_run", dry_run]
  }
}`
};

function collectDispatchPayload() {
  const params = {};
  if (dispatchMode === 'workspace') {
    for (const input of document.querySelectorAll('.dispatch-param-input[data-param]')) {
      if (input.value.trim() !== '') params[input.dataset.param] = input.value;
    }
  }
  const splitList = val => val.split(',').map(v => v.trim()).filter(Boolean);
  return {
    mode: dispatchMode,
    environment: document.querySelector('#dispatch-workflow')?.value || '',
    source: document.querySelector('#dispatch-source')?.value || '',
    save_as: document.querySelector('#dispatch-save-as')?.value.trim() || '',
    params,
    from_nodes: splitList(document.querySelector('#dispatch-from')?.value || ''),
    target_nodes: splitList(document.querySelector('#dispatch-target')?.value || ''),
    no_cache: Boolean(document.querySelector('#dispatch-nocache')?.checked)
  };
}

function renderDispatchPreview(res) {
  const box = document.querySelector('#dispatch-preview');
  if (!box) return;
  box.textContent = '';

  const summary = document.createElement('div');
  summary.className = 'preview-summary';
  const badge = document.createElement('span');
  badge.className = 'badge ' + (res.ok ? 'ok' : 'domain_failed');
  const dot = document.createElement('i');
  badge.append(dot, document.createTextNode(res.ok ? 'Valid plan' : 'Invalid'));
  summary.append(badge);

  if (res.plan_hash) {
    const meta = document.createElement('code');
    meta.textContent = `${res.pipeline || 'pipeline'} · ${res.wave_count || 0} waves · ${res.step_count || 0} steps · ${res.plan_hash.slice(0, 12)}`;
    summary.append(meta);
  }
  box.append(summary);

  if (res.error) {
    const errP = document.createElement('p');
    errP.className = 'notice';
    errP.textContent = res.error;
    box.append(errP);
  }
  if (Array.isArray(res.diagnostics) && res.diagnostics.length) {
    const list = document.createElement('div');
    list.className = 'diag-list';
    for (const d of res.diagnostics) {
      const item = document.createElement('div');
      item.className = 'diag-item';
      const code = document.createElement('div');
      code.className = 'diag-code';
      code.textContent = `${d.code || 'DIAG'} · line ${d.line || 0}:${d.col || 0} · ${d.severity || 'error'}`;
      const msg = document.createElement('div');
      msg.className = 'diag-msg';
      msg.textContent = d.message || '';
      item.append(code, msg);
      if (d.hint) {
        const hint = document.createElement('div');
        hint.className = 'diag-hint';
        hint.textContent = 'Hint: ' + d.hint;
        item.append(hint);
      }
      list.append(item);
    }
    box.append(list);
  }
  if (Array.isArray(res.waves) && res.waves.length) {
    const hint = document.querySelector('#dispatch-node-hint');
    if (hint) hint.textContent = 'Available: ' + res.waves.flat().join(', ');
    const wavesWrap = document.createElement('div');
    wavesWrap.className = 'preview-waves';
    res.waves.forEach((nodes, idx) => {
      const wave = document.createElement('div');
      wave.className = 'preview-wave';
      const title = document.createElement('div');
      title.className = 'preview-wave-title';
      title.textContent = `Wave ${String(idx + 1).padStart(2, '0')}`;
      const row = document.createElement('div');
      row.className = 'preview-nodes';
      for (const n of nodes) {
        const pill = document.createElement('span');
        pill.className = 'preview-node';
        pill.textContent = n;
        row.append(pill);
      }
      wave.append(title, row);
      wavesWrap.append(wave);
    });
    box.append(wavesWrap);
  }
}

async function runCheckPlan() {
  const res = await fetch('api/check', {
    method: 'POST',
    headers: {'Content-Type': 'application/json'},
    body: JSON.stringify(collectDispatchPayload())
  });
  const data = await res.json();
  renderDispatchPreview(data);
  return data;
}

async function runLaunchPlan() {
  const payload = collectDispatchPayload();
  const res = await fetch('api/dispatch', {
    method: 'POST',
    headers: {'Content-Type': 'application/json'},
    body: JSON.stringify(payload)
  });
  const data = await res.json();
  if (!res.ok) throw new Error(data.error || 'Dispatch failed');
  const nextURL = `?tab=workflows&env=${encodeURIComponent(data.environment)}&run=${encodeURIComponent(data.run_id)}`;
  location.assign(nextURL);
}

function syncAll() {
  syncThemeButton();
  updateSyncState();
  drawEdges();
  applySelection();
  applyFilter();
  applyLedgerFilter();
  syncDispatchMode();
  requestAnimationFrame(() => {
    drawEdges();
    applySelection();
  });
}

async function refresh(force = false) {
  const currentTab = document.querySelector('main')?.dataset?.tab;
  if (!force && (document.hidden || syncPaused || currentTab === 'dispatch')) return;
  if (refreshing || submitting) {
    refreshPending = true;
    return;
  }
  refreshPending = false;
  refreshing = true;
  try {
    const result = await fetch('view' + location.search);
    if (!result.ok) throw new Error();
    const view = await result.text();
    const syncButton = document.querySelector('#sync-toggle');
    if (!syncPaused && syncButton) syncButton.dataset.state = 'live';
    updateSyncState();
    if (view === previous) return;
    const next = new DOMParser().parseFromString(view, 'text/html').querySelector('main');
    const old = document.querySelector('main');
    const active = document.activeElement;
    const focusAction = active?.dataset?.action;
    const focusID = active?.id;
    const selStart = typeof active?.selectionStart === 'number' ? active.selectionStart : null;
    const scroll = ['.canvas','.list','.table-scroll'].map(k => [k,old.querySelector(k)?.scrollLeft,old.querySelector(k)?.scrollTop]);
    for (const opened of old.querySelectorAll("details[open]")) {
      const match = next.querySelector("details[data-key='" + CSS.escape(opened.dataset.key || "") + "']");
      if (match) match.open = true;
    }
    old.replaceWith(next);
    for (const [selector,x,y] of scroll) next.querySelector(selector)?.scrollTo(x||0,y||0);
    if (focusAction) next.querySelector('[data-action="'+CSS.escape(focusAction)+'"]')?.focus({preventScroll:true});
    else if (focusID) {
      const restored = next.querySelector('#' + CSS.escape(focusID));
      if (restored) {
        restored.focus({preventScroll:true});
        if (selStart !== null && typeof restored.setSelectionRange === 'function') {
          try { restored.setSelectionRange(selStart, selStart); } catch {}
        }
      }
    }
    previous = view;
    syncAll();
  } catch {
    const syncButton = document.querySelector('#sync-toggle');
    if (!syncPaused && syncButton) syncButton.dataset.state = 'offline';
    updateSyncState();
    showError('Connection lost. Retrying…');
  } finally {
    refreshing = false;
    // A change may have landed after the server took this snapshot.
    if (refreshPending && !submitting) refresh();
  }
}

async function confirmAction(button, args) {
  const dialog = document.querySelector('#confirm-dialog');
  const title = document.querySelector('#confirm-title');
  const body = document.querySelector('#confirm-body');
  const ok = document.querySelector('#confirm-ok');
  const cancel = document.querySelector('#confirm-cancel');
  if (!dialog || !title || !body || !ok || !cancel) return false;
  title.textContent = button.textContent;
  body.textContent = button.textContent + ' for ' + args.run_id + '?';
  return new Promise(resolve => {
    let settled = false;
    const finish = value => {
      if (settled) return;
      settled = true;
      ok.removeEventListener('click', onOk);
      cancel.removeEventListener('click', onCancelButton);
      dialog.removeEventListener('cancel', onDialogCancel);
      dialog.removeEventListener('close', onDialogClose);
      if (dialog.open) dialog.close();
      resolve(value);
    };
    const onOk = () => finish(true);
    const onCancelButton = () => finish(false);
    const onDialogCancel = () => finish(false);
    const onDialogClose = () => finish(false);
    ok.addEventListener('click', onOk);
    cancel.addEventListener('click', onCancelButton);
    dialog.addEventListener('cancel', onDialogCancel);
    dialog.addEventListener('close', onDialogClose);
    dialog.showModal();
  });
}

async function call(name, args) {
  const res = await fetch('mcp', {
    method:'POST',headers:{'Content-Type':'application/json'},
    body:JSON.stringify({jsonrpc:'2.0',id:++serial,method:'tools/call',params:{name,arguments:args}})
  });
  const data = await res.json();
  if (!res.ok || data.error || data.result?.isError) {
    throw new Error(data.result?.content?.[0]?.text || data.error?.message || 'Request failed');
  }
  return data.result;
}

document.addEventListener('click', async ev => {
  const target = ev.target;
  const node = target.closest?.('.node[data-node]');
  if (node) {
    const id = node.dataset.node;
    if (selectedNode === id) selectedNode = '';
    else {
      selectedNode = id;
      const step = document.querySelector('details.step[data-node="' + CSS.escape(id) + '"]');
      if (step) {
        step.open = true;
        step.scrollIntoView({block:'nearest',behavior:'smooth'});
      }
    }
    applySelection();
  }
  if (target.closest?.('.clear-selection')) {
    selectedNode = '';
    applySelection();
  }
  const filterTab = target.closest?.('.filter-tab[data-filter]');
  if (filterTab) {
    activeFilter = filterTab.dataset.filter;
    applyFilter();
  }
  const ledgerTab = target.closest?.('.ledger-tab[data-status]');
  if (ledgerTab) {
    ledgerStatus = ledgerTab.dataset.status;
    applyLedgerFilter();
  }
function selectSchemaChip(chip) {
  const detail = document.querySelector('#schema-detail');
  if (!chip || !detail) return;
  for (const item of document.querySelectorAll('.schema-chip')) {
    item.classList.toggle('is-active', item === chip);
  }
  detail.textContent = '';
  const head = document.createElement('div');
  head.className = 'schema-detail-head';
  const title = document.createElement('strong');
  title.textContent = chip.dataset.kind || '';
  const insert = document.createElement('button');
  insert.type = 'button';
  insert.id = 'btn-insert-snippet';
  insert.className = 'btn-secondary';
  insert.dataset.snippet = chip.dataset.snippet || '';
  insert.textContent = 'Insert snippet';
  head.append(title, insert);
  detail.append(head);

  if (chip.dataset.desc) {
    const desc = document.createElement('p');
    desc.className = 'field-hint';
    desc.textContent = chip.dataset.desc;
    detail.append(desc);
  }
  let attrs = [];
  try {
    const parsed = JSON.parse(chip.dataset.attrs || '[]');
    if (Array.isArray(parsed)) attrs = parsed;
  } catch {}
  if (attrs.length) {
    const ul = document.createElement('ul');
    ul.className = 'schema-attr-list';
    for (const a of attrs.slice(0, 8)) {
      const li = document.createElement('li');
      const code = document.createElement('code');
      code.textContent = a.name || '';
      const meta = document.createElement('span');
      meta.className = 'schema-attr-meta';
      meta.textContent = `${a.type || 'any'} · ${a.required ? 'required' : 'optional'}`;
      li.append(code, meta);
      ul.append(li);
    }
    detail.append(ul);
  }
}

function insertSnippetIntoEditor(snippet) {
  const editor = document.querySelector('#dispatch-source');
  if (!editor || !snippet) return;
  const start = typeof editor.selectionStart === 'number' ? editor.selectionStart : editor.value.length;
  const end = typeof editor.selectionEnd === 'number' ? editor.selectionEnd : editor.value.length;
  const before = editor.value.slice(0, start);
  const after = editor.value.slice(end);
  const sep = before.length && !before.endsWith('\n') ? '\n' : '';
  editor.value = before + sep + snippet + after;
  const cursor = (before + sep + snippet).length;
  editor.focus();
  try { editor.setSelectionRange(cursor, cursor); } catch {}
  runCheckPlan().catch(() => {});
}

  const schemaChip = target.closest?.('.schema-chip[data-kind]');
  if (schemaChip) {
    selectSchemaChip(schemaChip);
    return;
  }
  const insertBtn = target.closest?.('#btn-insert-snippet');
  if (insertBtn) {
    insertSnippetIntoEditor(insertBtn.dataset.snippet || '');
    return;
  }

  const modeTab = target.closest?.('.mode-tab[data-mode]');
  if (modeTab) {
    dispatchMode = modeTab.dataset.mode;
    syncDispatchMode();
  }
  if (target.closest?.('#rescan-btn')) {
    submitting = true;
    try {
      const res = await fetch('api/rescan', {method:'POST'});
      if (!res.ok) throw new Error('Rescan failed');
      errorBox.textContent = '';
    } catch (err) {
      showError(err.message);
    } finally {
      submitting = false;
      await refresh(true);
    }
    return;
  }
  if (target.closest?.('#btn-check-plan')) {
    try {
      await runCheckPlan();
      errorBox.textContent = '';
    } catch (err) {
      showError(err.message);
    }
    return;
  }
  if (target.closest?.('#btn-dispatch-run')) {
    const btn = target.closest('#btn-dispatch-run');
    if (submitting) return;
    submitting = true;
    btn.disabled = true;
    try {
      await runLaunchPlan();
    } catch (err) {
      showError(err.message);
      submitting = false;
      btn.disabled = false;
    }
    return;
  }
  if (target.closest?.('#theme-toggle')) {
    const light = document.documentElement.dataset.theme !== 'light';
    if (light) document.documentElement.dataset.theme = 'light';
    else delete document.documentElement.dataset.theme;
    try { localStorage.setItem('eusocia-runui-theme', light ? 'light' : 'dark'); } catch {}
    syncThemeButton();
  }
  if (target.closest?.('#sync-toggle')) {
    syncPaused = !syncPaused;
    updateSyncState();
  }
  if (target.closest?.('#refresh-now')) refresh(true);
  const toggleAll = target.closest?.('.toggle-all-steps');
  if (toggleAll) {
    const expand = toggleAll.dataset.expanded !== 'true';
    for (const step of document.querySelectorAll('.step')) step.open = expand;
    toggleAll.dataset.expanded = String(expand);
    toggleAll.textContent = expand ? 'Collapse all' : 'Expand all';
  }
  const copy = target.closest?.('.copy-btn[data-copy]');
  if (copy) {
    try { await navigator.clipboard?.writeText(copy.dataset.copy); } catch {}
    const label = copy.dataset.copyLabel || copy.textContent;
    copy.dataset.copyLabel = label;
    copy.textContent = 'Copied';
    clearTimeout(copy.copyTimer);
    copy.copyTimer = setTimeout(() => copy.textContent = label, 1400);
  }

  const button = target.closest?.('button[data-action]');
  if (!button || submitting) return;
  const {action,...args} = button.dataset;
  if (['reject','cancel'].includes(action) && !await confirmAction(button,args)) return;
  submitting = true;
  button.disabled = true;
  try {
    const result = await call(action,args);
    if (action === 'get_run') {
      const data = JSON.stringify(result.structuredContent, null, 2);
      const link = document.createElement('a');
      link.href = URL.createObjectURL(new Blob([data], {type:'application/json'}));
      link.download = 'eusocia-' + args.run_id + '.json';
      link.click();
      setTimeout(() => URL.revokeObjectURL(link.href), 1000);
    }
    if (action === 'start') history.replaceState(null,'','?tab=workflows&env='+encodeURIComponent(args.environment));
    errorBox.textContent = '';
  } catch(err) {showError(err.message);}
  finally {
    submitting = false;
    button.disabled = false;
    await refresh(true);
  }
});

document.addEventListener('input', ev => {
  if (ev.target?.id === 'ledger-search') {
    ledgerSearch = ev.target.value;
    applyLedgerFilter();
  }
  if (ev.target?.id === 'schema-filter') {
    const q = ev.target.value.trim().toLowerCase();
    for (const chip of document.querySelectorAll('.schema-chip[data-kind]')) {
      const name = (chip.dataset.kind || '').toLowerCase();
      const desc = (chip.dataset.desc || '').toLowerCase();
      chip.hidden = Boolean(q) && !name.includes(q) && !desc.includes(q);
    }
  }
  if (ev.target?.id === 'dispatch-source') {
    clearTimeout(checkTimer);
    checkTimer = setTimeout(() => {
      if (dispatchMode === 'source' && ev.target.value.trim() !== '') {
        runCheckPlan().catch(() => {});
      }
    }, 450);
  }
});

document.addEventListener('change', ev => {
  if (ev.target?.id === 'ledger-pipeline') {
    ledgerPipeline = ev.target.value;
    applyLedgerFilter();
  }
  if (ev.target?.id === 'dispatch-workflow') {
    populateWorkflowParams();
  }
  if (ev.target?.id === 'dispatch-template') {
    const tpl = STARTER_TEMPLATES[ev.target.value];
    const editor = document.querySelector('#dispatch-source');
    if (tpl && editor) {
      editor.value = tpl;
      runCheckPlan().catch(() => {});
    }
  }
});

async function register() {
  if (!navigator.modelContext?.registerTool) return;
  const manifest = await (await fetch('webmcp.json')).json();
  for (const {name,description,inputSchema,annotations} of manifest.tools) {
    navigator.modelContext.registerTool({name,description,inputSchema,annotations,
      async execute(args) {
        const result = await call(name,args);
        if (!annotations.readOnlyHint) await refresh(true);
        return result;
      }
    });
  }
}
register().catch(() => showError('Browser tool registration failed. The MCP endpoint is still available.'));
let resizeTimer;
window.addEventListener('resize', () => {
  clearTimeout(resizeTimer);
  resizeTimer = setTimeout(drawEdges, 100);
});
function startStream() {
  if (typeof EventSource !== 'function' || !document.querySelector('main[data-tab]')) return;
  const es = new EventSource('api/stream');
  es.addEventListener('ready', () => {
    sseConnected = true;
    updateSyncState();
    // Subscribe before fetching. Every reconnect starts from a fresh view.
    refresh();
  });
  es.addEventListener('update', () => {
    sseConnected = true;
    updateSyncState();
    refresh();
  });
  es.addEventListener('error', () => {
    sseConnected = false;
    updateSyncState();
  });
}

setInterval(() => {
  if (!sseConnected || ++pollTick % 4 === 0) refresh();
}, 1500);
startStream();
document.addEventListener('visibilitychange', () => refresh());
document.addEventListener('keydown', ev => {
  if (ev.metaKey || ev.ctrlKey || ev.altKey || ['INPUT','TEXTAREA','SELECT'].includes(ev.target.tagName)) return;
  if (ev.key === 'r') refresh(true);
  if (ev.key === '/') {
    ev.preventDefault();
    document.querySelector('.filter-tab')?.focus();
  }
  if (ev.key === 'Escape' && selectedNode) {
    selectedNode = '';
    applySelection();
  }
});
syncAll();
document.fonts?.ready?.then(() => {
  drawEdges();
  applySelection();
});
refresh();
