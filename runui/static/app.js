// All mutations go through the same GoSX tools/call endpoint as WebMCP.
const errorBox = document.querySelector('#error');
let serial = 0;
let refreshing = false;
let previous = '';
let submitting = false;
let selectedNode = '';
let activeFilter = 'all';
let syncPaused = false;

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
  if (label) label.textContent = state === 'paused' ? 'Paused' : state === 'offline' ? 'Reconnecting' : 'Live';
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

function syncAll() {
  syncThemeButton();
  updateSyncState();
  drawEdges();
  applySelection();
  applyFilter();
  requestAnimationFrame(() => {
    drawEdges();
    applySelection();
  });
}

async function refresh(force = false) {
  if (refreshing || submitting || (!force && (document.hidden || syncPaused))) return;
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
    const focus = document.activeElement?.dataset?.action;
    const scroll = ['.canvas','.list'].map(k => [k,old.querySelector(k)?.scrollLeft,old.querySelector(k)?.scrollTop]);
    for (const opened of old.querySelectorAll("details[open]")) {
      const match = next.querySelector("details[data-key='" + CSS.escape(opened.dataset.key || "") + "']");
      if (match) match.open = true;
    }
    old.replaceWith(next);
    for (const [selector,x,y] of scroll) next.querySelector(selector)?.scrollTo(x||0,y||0);
    if (focus) next.querySelector('[data-action="'+CSS.escape(focus)+'"]')?.focus({preventScroll:true});
    previous = view;
    syncAll();
  } catch {
    const syncButton = document.querySelector('#sync-toggle');
    if (!syncPaused && syncButton) syncButton.dataset.state = 'offline';
    updateSyncState();
    showError('Connection lost. Retrying…');
  } finally { refreshing = false; }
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
    if (action === 'start') history.replaceState(null,'','?env='+encodeURIComponent(args.environment));
    errorBox.textContent = '';
  } catch(err) {showError(err.message);}
  finally {
    submitting = false;
    button.disabled = false;
    await refresh(true);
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
setInterval(() => refresh(),1500);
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
