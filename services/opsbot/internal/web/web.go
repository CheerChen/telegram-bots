// Package web serves the alert status page (firing list + event history
// with filtering and pagination).
package web

import (
	"encoding/json"
	"html/template"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/CheerChen/telegram-bots/services/opsbot/internal/store"
)

// Handler serves the web UI and JSON API for browsing events.
type Handler struct {
	store  *store.Store
	logger *slog.Logger
	tmpl   *template.Template
}

// New creates a web Handler.
func New(s *store.Store, logger *slog.Logger) *Handler {
	if logger == nil {
		logger = slog.Default()
	}
	tmpl := template.Must(template.New("page").Parse(pageHTML))
	return &Handler{store: s, logger: logger, tmpl: tmpl}
}

// Register mounts the web routes on the given mux.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("/", h.handlePage)
	mux.HandleFunc("/api/v1/firing", h.handleFiringJSON)
	mux.HandleFunc("/api/v1/history", h.handleHistoryJSON)
}

func (h *Handler) handlePage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/index.html" {
		http.NotFound(w, r)
		return
	}
	firing, err := h.store.ListFiring()
	if err != nil {
		h.logger.Error("list firing failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = h.tmpl.Execute(w, map[string]any{
		"Firing": firing,
		"Count":  len(firing),
	})
}

func (h *Handler) handleFiringJSON(w http.ResponseWriter, r *http.Request) {
	firing, err := h.store.ListFiring()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(firing)
}

func (h *Handler) handleHistoryJSON(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	f := store.EventFilter{
		Source:      q.Get("source"),
		Severity:    q.Get("severity"),
		Fingerprint: q.Get("fingerprint"),
		Limit:       limit,
		Offset:      offset,
	}
	events, total, err := h.store.ListEvents(f)
	if err != nil {
		h.logger.Error("list events failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"events": events,
		"total":  total,
		"limit":  limit,
		"offset": offset,
	})
}

const pageHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>opsbot</title>
<style>
  :root { color-scheme: light dark; }
  * { box-sizing: border-box; }
  body { font-family: system-ui, -apple-system, sans-serif; margin: 0; padding: 1rem; }
  h1 { font-size: 1.4rem; margin: 0 0 .5rem; }
  .firing-count { display: inline-block; background: #d32f2f; color: #fff; border-radius: 12px; padding: 0 .6rem; font-size: .85rem; vertical-align: middle; }
  .firing-count.zero { background: #4caf50; }
  table { width: 100%; border-collapse: collapse; margin-top: 1rem; font-size: .9rem; }
  th, td { text-align: left; padding: .4rem .6rem; border-bottom: 1px solid #3333; }
  th { font-weight: 600; opacity: .7; }
  .sev-critical { color: #d32f2f; font-weight: 600; }
  .sev-error { color: #e64a19; }
  .sev-warning { color: #f9a825; }
  .sev-info { color: #1976d2; }
  .mono { font-family: ui-monospace, monospace; font-size: .82rem; }
  .controls { margin: 1rem 0; display: flex; gap: .5rem; flex-wrap: wrap; align-items: center; }
  select, input { padding: .3rem .5rem; font-size: .9rem; }
  button { padding: .3rem .8rem; cursor: pointer; }
  #history-body td { cursor: pointer; }
  .ctx { white-space: pre-wrap; font-family: ui-monospace, monospace; font-size: .8rem; max-width: 600px; overflow-x: auto; }
  .empty { opacity: .5; padding: 2rem; text-align: center; }
  @media (prefers-color-scheme: dark) { th,td { border-color: #fff3; } }
</style>
</head>
<body>
<h1>opsbot <span id="count" class="firing-count {{if eq .Count 0}}zero{{end}}">{{.Count}} firing</span></h1>

<h2>Currently Firing</h2>
{{if eq .Count 0}}
<p class="empty">No active alerts.</p>
{{else}}
<table id="firing-table">
<tr><th>Source</th><th>Event</th><th>Severity</th><th>Message</th><th>First Fired</th><th>Backoff</th></tr>
{{range .Firing}}
<tr>
  <td>{{.Source}}</td>
  <td class="mono">{{.EventID}}</td>
  <td class="sev-{{.Severity}}">{{.Severity}}</td>
  <td>{{.Message}}</td>
  <td class="mono">{{.FirstFiredAt.Format "2006-01-02 15:04"}}</td>
  <td class="mono">#{{.BackoffCount}}</td>
</tr>
{{end}}
</table>
{{end}}

<h2>Event History</h2>
<div class="controls">
  <label>Source <select id="f-source"><option value="">all</option></select></label>
  <label>Severity <select id="f-sev">
    <option value="">all</option>
    <option>info</option><option>warning</option><option>error</option><option>critical</option>
  </select></label>
  <label>Page size <select id="f-limit">
    <option>50</option><option>100</option><option>200</option>
  </select></label>
  <button onclick="loadHistory(0)">Refresh</button>
  <span id="pager"></span>
</div>
<table id="history-table">
<tr><th>Time</th><th>Source</th><th>Event</th><th>Sev</th><th>Status</th><th>Message</th></tr>
<tbody id="history-body"><tr><td colspan="6" class="empty">Loading…</td></tr></tbody>
</table>

<script>
let curOffset = 0, curLimit = 50, curTotal = 0;

async function loadHistory(offset) {
  curOffset = offset;
  const src = document.getElementById('f-source').value;
  const sev = document.getElementById('f-sev').value;
  const lim = parseInt(document.getElementById('f-limit').value);
  curLimit = lim;
  const params = new URLSearchParams({limit: lim, offset});
  if (src) params.set('source', src);
  if (sev) params.set('severity', sev);
  const res = await fetch('/api/v1/history?' + params);
  const data = await res.json();
  curTotal = data.total;
  const tbody = document.getElementById('history-body');
  tbody.innerHTML = '';
  if (!data.events || data.events.length === 0) {
    tbody.innerHTML = '<tr><td colspan="6" class="empty">No events.</td></tr>';
  } else {
    for (const row of data.events) {
      const e = row.Event;
      const tr = document.createElement('tr');
      tr.innerHTML = '<td class="mono">' + fmt(e.Timestamp) + '</td>' +
        '<td>' + e.Source + '</td>' +
        '<td class="mono">' + e.EventID + '</td>' +
        '<td class="sev-' + e.Severity + '">' + e.Severity + '</td>' +
        '<td>' + e.Status + '</td>' +
        '<td>' + esc(e.Message) + '</td>';
      tr.onclick = () => alert(JSON.stringify(e, null, 2));
      tbody.appendChild(tr);
    }
  }
  // populate source filter options from first load
  if (!document.getElementById('f-source').dataset.loaded) {
    const sources = [...new Set(data.events.map(r => r.Event.Source))];
    const sel = document.getElementById('f-source');
    sources.forEach(s => { const o = document.createElement('option'); o.value = s; o.textContent = s; sel.appendChild(o); });
    sel.dataset.loaded = '1';
  }
  renderPager();
}

function renderPager() {
  const el = document.getElementById('pager');
  const pages = Math.ceil(curTotal / curLimit);
  const cur = Math.floor(curOffset / curLimit) + 1;
  let html = curTotal + ' events · page ' + cur + '/' + Math.max(pages,1) + ' ';
  if (curOffset > 0) html += '<button onclick="loadHistory(' + (curOffset - curLimit) + ')">‹ Prev</button> ';
  if (curOffset + curLimit < curTotal) html += '<button onclick="loadHistory(' + (curOffset + curLimit) + ')">Next ›</button>';
  el.innerHTML = html;
}

function fmt(s) { const d = new Date(s); return d.toISOString().replace('T',' ').slice(0,16); }
function esc(s) { const d = document.createElement('div'); d.textContent = s; return d.innerHTML; }

document.getElementById('f-source').onchange = () => loadHistory(0);
document.getElementById('f-sev').onchange = () => loadHistory(0);
document.getElementById('f-limit').onchange = () => loadHistory(0);
loadHistory(0);
</script>
</body>
</html>`
