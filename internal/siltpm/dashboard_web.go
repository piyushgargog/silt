package siltpm

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

const dashboardHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Silt — Local PM &amp; VCS Dashboard</title>
<style>
  :root{--bg:#0d1117;--card:#161b22;--border:#30363d;--fg:#e6edf3;--muted:#8b949e;--accent:#58a6ff;--ok:#3fb950;--warn:#d29922;--bad:#f85149}
  *{box-sizing:border-box;font-family:system-ui,-apple-system,Segoe UI,Roboto,sans-serif}
  body{margin:0;background:var(--bg);color:var(--fg)}
  header{display:flex;align-items:center;justify-content:space-between;padding:14px 24px;border-bottom:1px solid var(--border);background:var(--card)}
  header h1{margin:0;font-size:18px;letter-spacing:.3px}
  .badge{font-size:12px;padding:3px 8px;border-radius:999px;border:1px solid var(--border);color:var(--muted)}
  main{max-width:1240px;margin:0 auto;padding:20px;display:grid;gap:16px}
  .grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(220px,1fr));gap:12px}
  .card{background:var(--card);border:1px solid var(--border);border-radius:10px;padding:16px}
  .kpi{font-size:28px;font-weight:700;margin-top:4px;color:var(--accent)}
  .cols{display:grid;grid-template-columns:repeat(auto-fit,minmax(200px,1fr));gap:10px}
  .col{background:#0f141b;border:1px solid var(--border);border-radius:8px;padding:10px;min-height:140px}
  .col h3{margin:0 0 8px;font-size:12px;text-transform:uppercase;color:var(--muted)}
  .task{background:var(--card);border:1px solid var(--border);border-radius:6px;padding:8px;margin-bottom:8px;font-size:13px}
  .meta{font-size:11px;color:var(--muted);margin-top:4px}
  table{width:100%;border-collapse:collapse;font-size:13px}
  th,td{padding:8px;border-bottom:1px solid var(--border);text-align:left}
  th{color:var(--muted);font-weight:600}
</style>
</head>
<body>
<header><h1>Silt Workspace Dashboard</h1><span class="badge" id="meta">loading…</span></header>
<main>
  <div class="grid" id="kpis"></div>
  <div class="card"><h2 style="margin:0 0 12px;font-size:15px">Kanban Board</h2><div class="cols" id="board"></div></div>
  <div class="grid">
    <div class="card"><h2 style="margin:0 0 10px;font-size:15px">Sprints</h2><table id="sprints"></table></div>
    <div class="card"><h2 style="margin:0 0 10px;font-size:15px">Linked Docs &amp; Automations</h2><table id="docs"></table></div>
  </div>
</main>
<script>
const esc=s=>String(s==null?'':s).replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
fetch('/api/overview').then(r=>r.json()).then(d=>{
  const projs=d.projects||[], tasks=d.tasks||[], sprints=d.sprints||[], docs=d.docs||[], autos=d.automations||[];
  document.getElementById('meta').textContent = projs.length + ' project(s) · ' + d.role + ' · refreshed ' + new Date().toLocaleTimeString();
  const done=tasks.filter(t=>t.state==='done').length;
  const blocked=tasks.filter(t=>t.state==='blocked').length;
  const kpis=[['Projects',projs.length],['Open Tasks',tasks.length-done],['Completed',done],['Blocked',blocked],['Sprints',sprints.length],['Docs',docs.length]];
  document.getElementById('kpis').innerHTML=kpis.map(kv=>'<div class="card"><div class="meta">'+esc(kv[0])+'</div><div class="kpi">'+esc(kv[1])+'</div></div>').join('');
  const cols=['ready','active','review','blocked','done'];
  document.getElementById('board').innerHTML=cols.map(st=>{
    const list=tasks.filter(t=>t.state===st);
    const items=list.map(t=>'<div class="task"><b>'+esc(t.id)+'</b> '+esc(t.title)+'<div class="meta">'+esc(t.project)+(t.assignee?' · @'+esc(t.assignee):'')+(t.sprint?' · '+esc(t.sprint):'')+'</div></div>').join('');
    return '<div class="col"><h3>'+esc(st)+' ('+list.length+')</h3>'+items+'</div>';
  }).join('');
  document.getElementById('sprints').innerHTML='<tr><th>Sprint</th><th>State</th><th>Dates</th><th>Done(h)</th></tr>'+
    sprints.map(s=>'<tr><td>'+esc(s.name)+'</td><td>'+esc(s.state)+'</td><td>'+esc(s.start)+'..'+esc(s.end)+'</td><td>'+esc(s.completed_hours||0)+'</td></tr>').join('');
  document.getElementById('docs').innerHTML='<tr><th>Kind</th><th>Name</th><th>Detail</th></tr>'+
    docs.map(x=>'<tr><td>doc</td><td>'+esc(x.title)+'</td><td>'+esc(x.slug)+'</td></tr>').join('')+
    autos.map(x=>'<tr><td>auto</td><td>'+esc(x.name)+'</td><td>'+esc(x.event)+' → '+esc(x.action)+'</td></tr>').join('');
}).catch(e=>{document.getElementById('meta').textContent='error: '+e});
</script>
</body>
</html>`

func (a *App) pmWebCommand(root *cobra.Command) {
	cmd := &cobra.Command{Use: "serve", Short: "Start the embedded local Silt web dashboard with optional RBAC token", RunE: func(c *cobra.Command, _ []string) error {
		addr, _ := c.Flags().GetString("addr")
		tokenEnv, _ := c.Flags().GetString("token-env")
		role, _ := c.Flags().GetString("role")
		token := ""
		if tokenEnv != "" {
			token = os.Getenv(tokenEnv)
			if token == "" {
				return fail(2, "--token-env %s is empty", tokenEnv)
			}
		}
		host, _, herr := net.SplitHostPort(addr)
		if herr != nil {
			return fail(2, "invalid --addr %q: %v", addr, herr)
		}
		isLoopback := strings.EqualFold(host, "localhost")
		if ip := net.ParseIP(host); ip != nil {
			isLoopback = ip.IsLoopback()
		}
		if !isLoopback && token == "" {
			return fail(5, "refusing to bind dashboard on non-loopback address %q without --token-env", addr)
		}
		if role != "owner" && role != "editor" && role != "viewer" {
			return fail(2, "--role must be owner, editor, or viewer")
		}
		auth := func(w http.ResponseWriter, r *http.Request, write bool) bool {
			if token != "" {
				got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
				if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return false
				}
			}
			if write && role == "viewer" {
				http.Error(w, "forbidden: viewer role is read-only", http.StatusForbidden)
				return false
			}
			return true
		}
		mux := http.NewServeMux()
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(dashboardHTML))
		})
		mux.HandleFunc("/api/overview", func(w http.ResponseWriter, r *http.Request) {
			if !auth(w, r, false) {
				return
			}
			ps, err := a.projects()
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			var projList, taskList, sprintList, docList, autoList []map[string]any
			for _, p := range ps {
				projList = append(projList, map[string]any{"id": p.ID, "name": p.Name, "state": p.State, "priority": p.Priority, "tasks": len(p.Tasks)})
				for _, t := range p.Tasks {
					if t.Deleted != nil {
						continue
					}
					taskList = append(taskList, map[string]any{"project": p.Name, "id": t.ID, "title": t.Title, "state": t.State, "status": t.Status, "assignee": t.Assignee, "sprint": t.Sprint, "hours": t.Hours, "priority": t.Priority})
				}
				for _, sp := range p.Sprints {
					sprintList = append(sprintList, map[string]any{"project": p.Name, "name": sp.Name, "state": sp.State, "start": sp.Start, "end": sp.End, "completed_hours": sp.CompletedHours})
				}
				for _, d := range p.Docs {
					if d.Private && role == "viewer" {
						continue
					}
					docList = append(docList, map[string]any{"project": p.Name, "slug": d.Slug, "title": d.Title, "task": d.Task})
				}
				for _, au := range p.Automations {
					autoList = append(autoList, map[string]any{"project": p.Name, "name": au.Name, "event": au.Event, "action": au.Action})
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"role": role, "projects": projList, "tasks": taskList,
				"sprints": sprintList, "docs": docList, "automations": autoList,
				"generated_at": time.Now().UTC().Format(time.RFC3339),
			})
		})
		fmt.Fprintf(os.Stderr, "siltpm dashboard listening on http://%s (role=%s)\n", addr, role)
		return http.ListenAndServe(addr, mux)
	}}
	cmd.Flags().String("addr", "127.0.0.1:8787", "Bind address")
	cmd.Flags().String("token-env", "", "Optional env var holding Bearer token")
	cmd.Flags().String("role", "owner", "Access role: owner, editor, or viewer")
	root.AddCommand(cmd)
}
