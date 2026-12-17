// All mutations go through the same GoSX tools/call endpoint as WebMCP.
const errorBox = document.querySelector('#error');
let serial = 0;
let refreshing = false;
let previous = '';
let submitting = false;
function showError(message) {
  errorBox.textContent = message;
  clearTimeout(showError.timer);
  showError.timer = setTimeout(() => errorBox.textContent = '', 5500);
}

async function refresh() {
  if (refreshing || submitting || document.hidden) return;
  refreshing = true;
  try {
    const result = await fetch('view' + location.search);
    if (!result.ok) throw new Error();
    const view = await result.text();
    if (view === previous) return;
    const next = new DOMParser().parseFromString(view, 'text/html').querySelector('main');
    const old = document.querySelector('main');
    const focus = document.activeElement.dataset.action;
    const scroll = ['.canvas','.list'].map(k => [k,old.querySelector(k)?.scrollLeft,old.querySelector(k)?.scrollTop]);
    for (const opened of old.querySelectorAll("details[open]")) {
      const match = next.querySelector("details[data-key='" + CSS.escape(opened.dataset.key || "") + "']");
      if (match) match.open = true;
    }
    old.replaceWith(next);
    for (const [selector,x,y] of scroll) next.querySelector(selector)?.scrollTo(x||0,y||0);
    if (focus) next.querySelector('[data-action="'+CSS.escape(focus)+'"]')?.focus({preventScroll:true});
    previous = view;
  } catch {
    showError('Connection lost. Retrying…');
  } finally { refreshing = false; }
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
  const button = ev.target.closest('button[data-action]');
  if (!button || submitting) return;
  const {action,...args} = button.dataset;
  if (['reject','cancel'].includes(action) && !confirm(button.textContent+' for '+args.run_id+'?')) return;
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
    await refresh();
  }
});

async function register() {
  if (!navigator.modelContext?.registerTool) return;
  const manifest = await (await fetch('webmcp.json')).json();
  for (const {name,description,inputSchema,annotations} of manifest.tools) {
    navigator.modelContext.registerTool({name,description,inputSchema,annotations,
      async execute(args) {
        const result = await call(name,args);
        if (!annotations.readOnlyHint) await refresh();
        return result;
      }
    });
  }
}
register().catch(() => showError('Browser tool registration failed. The MCP endpoint is still available.'));
setInterval(refresh,1500);
document.addEventListener('visibilitychange',refresh);
refresh();
