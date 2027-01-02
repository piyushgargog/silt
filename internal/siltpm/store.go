package siltpm

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	_ "modernc.org/sqlite"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type App struct {
	token              string
	db                 *sql.DB
	home, cwd, project string
	machine            bool
	quiet              bool
}
type problem struct {
	Code    int
	Message string
}

func (e problem) Error() string { return e.Message }
func fail(code int, format string, args ...any) error {
	return problem{code, fmt.Sprintf(format, args...)}
}
func homeDir() (string, error) {
	if d := os.Getenv("SILTPM_HOME"); d != "" {
		return filepath.Abs(d)
	}
	if d := os.Getenv("LOCALAPPDATA"); d != "" {
		return filepath.Join(d, "Silt"), nil
	}
	d, e := os.UserConfigDir()
	return filepath.Join(d, "siltpm"), e
}
func (a *App) open() error {
	var e error
	a.home, e = homeDir()
	if e != nil {
		return e
	}
	a.cwd, e = os.Getwd()
	if e != nil {
		return e
	}
	if e = os.MkdirAll(a.home, 0700); e != nil {
		return e
	}
	a.db, e = sql.Open("sqlite", filepath.Join(a.home, "siltpm.db"))
	if e != nil {
		return e
	}
	a.db.SetMaxOpenConns(1)
	var v int
	if e = a.db.QueryRow("PRAGMA user_version").Scan(&v); e != nil {
		return e
	}
	if v > 1 {
		return fmt.Errorf("newer database schema %d", v)
	}
	if v == 1 {
		// Fast path: skip DDL and WAL write-transaction on every CLI invocation.
		_, e = a.db.Exec(`PRAGMA busy_timeout=4000; PRAGMA foreign_keys=ON; PRAGMA synchronous=NORMAL; PRAGMA temp_store=MEMORY; PRAGMA cache_size=-8000;`)
		return e
	}
	_, e = a.db.Exec(`PRAGMA busy_timeout=4000; PRAGMA foreign_keys=ON; PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA temp_store=MEMORY; PRAGMA cache_size=-8000;
 CREATE TABLE IF NOT EXISTS projects(id TEXT PRIMARY KEY,name TEXT COLLATE NOCASE UNIQUE NOT NULL,root TEXT COLLATE NOCASE,rev INTEGER NOT NULL,body TEXT NOT NULL);
 CREATE UNIQUE INDEX IF NOT EXISTS project_folder ON projects(root) WHERE root<>'';
 CREATE TABLE IF NOT EXISTS events(seq INTEGER PRIMARY KEY,project TEXT REFERENCES projects(id),at TEXT,summary TEXT);
 CREATE INDEX IF NOT EXISTS history ON events(project,seq);
 CREATE TABLE IF NOT EXISTS runs(id TEXT PRIMARY KEY,project TEXT REFERENCES projects(id),task TEXT,body TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS outbox(op_id TEXT PRIMARY KEY,project TEXT NOT NULL,base_rev INTEGER NOT NULL,body TEXT NOT NULL,state TEXT NOT NULL,created TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS revisions(project TEXT NOT NULL,rev INTEGER NOT NULL,at TEXT NOT NULL,summary TEXT NOT NULL,body TEXT NOT NULL,PRIMARY KEY(project,rev));
 CREATE TABLE IF NOT EXISTS templates(name TEXT PRIMARY KEY,body TEXT NOT NULL,updated TEXT NOT NULL);
 PRAGMA user_version=1;`)
	return e
}
func (a *App) projects() ([]*Project, error) {
	rows, e := a.db.Query("SELECT body FROM projects ORDER BY name")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	ps := []*Project{}
	for rows.Next() {
		var b []byte
		var p Project
		if e = rows.Scan(&b); e != nil {
			return nil, e
		}
		if e = json.Unmarshal(b, &p); e != nil {
			return nil, e
		}
		ps = append(ps, &p)
	}
	attachDependencies(ps)
	return ps, rows.Err()
}

// Read a consistent slice of the portfolio. Only direct prerequisite states
// are needed to determine this project's readiness.
func (a *App) resolve() (*Project, error) {
	tx, e := a.db.Begin()
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	id, e := a.selectedProject(tx)
	if e != nil {
		return nil, e
	}
	load := func(key string) (*Project, error) {
		var raw []byte
		if err := tx.QueryRow("SELECT body FROM projects WHERE id=?", key).Scan(&raw); err != nil {
			return nil, err
		}
		var p Project
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return &p, nil
	}
	p, e := load(id)
	if e != nil {
		return nil, e
	}
	group := []*Project{p}
	seen := map[string]bool{id: true}
	for _, task := range p.Tasks {
		for _, d := range task.Links {
			if seen[d.Project] {
				continue
			}
			seen[d.Project] = true
			dep, err := load(d.Project)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			group = append(group, dep)
		}
	}
	attachDependencies(group)
	return p, nil
}

func (a *App) selectedProject(tx *sql.Tx) (string, error) {
	if a.project != "" {
		var id string
		e := tx.QueryRow("SELECT id FROM projects WHERE id=? OR name=? ORDER BY name LIMIT 1", a.project, a.project).Scan(&id)
		if !errors.Is(e, sql.ErrNoRows) {
			return id, e
		}
		// SQLite NOCASE only folds ASCII.
		rows, e := tx.Query("SELECT id,name FROM projects ORDER BY name")
		if e != nil {
			return "", e
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			if e = rows.Scan(&id, &name); e != nil {
				return "", e
			}
			if strings.EqualFold(name, a.project) {
				return id, nil
			}
		}
		if e = rows.Err(); e != nil {
			return "", e
		}
		return "", fail(3, "project %q not found", a.project)
	}
	rows, e := tx.Query("SELECT id,root FROM projects WHERE root<>'' ORDER BY name")
	if e != nil {
		return "", e
	}
	defer rows.Close()
	type folder struct{ id, path string }
	var roots []folder
	for rows.Next() {
		var f folder
		if e = rows.Scan(&f.id, &f.path); e != nil {
			return "", e
		}
		roots = append(roots, f)
	}
	if e = rows.Err(); e != nil {
		return "", e
	}
	for dir := a.cwd; ; dir = filepath.Dir(dir) {
		for _, f := range roots {
			if f.path == dir {
				return f.id, nil
			}
		}
		for _, f := range roots {
			if samePath(f.path, dir) {
				return f.id, nil
			}
		}
		if _, err := os.Stat(filepath.Join(dir, ".siltpm", "project.json")); err == nil {
			return "", fail(3, "unlinked .siltpm snapshot: use siltpm link --project NAME or select a project explicitly")
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return "", fail(3, "run siltpm init or pass --project NAME")
}
func canonicalPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}
func samePath(a, b string) bool {
	rel, e := filepath.Rel(canonicalPath(a), canonicalPath(b))
	return e == nil && rel == "."
}
func (a *App) save(p *Project, summary string, r *Run) error {
	return a.saveBatch(p, summary, []*Run{r})
}
func (a *App) saveBatch(p *Project, summary string, runs []*Run) error {
	if e := p.validate(); e != nil {
		return e
	}
	p.rollup()
	for _, task := range p.Tasks {
		if task.Deleted == nil && task.State == "done" && p.blocked(task) != "" {
			return fail(4, "change would block completed task %s, reopen it first", task.ID)
		}
	}
	old := p.Revision
	p.Revision++
	p.Updated = time.Now()
	data, e := json.Marshal(p)
	if e != nil {
		return e
	}
	tx, e := a.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if old == 0 {
		_, e = tx.Exec("INSERT INTO projects VALUES(?,?,?,?,?)", p.ID, p.Name, p.Root, p.Revision, string(data))
	} else {
		var res sql.Result
		res, e = tx.Exec("UPDATE projects SET name=?,root=?,rev=?,body=? WHERE id=? AND rev=?", p.Name, p.Root, p.Revision, string(data), p.ID, old)
		if e == nil {
			if n, _ := res.RowsAffected(); n != 1 {
				return fail(4, "project changed, reload with siltpm status")
			}
		}
	}
	if e != nil {
		return e
	}
	for _, r := range runs {
		if r == nil {
			continue
		}
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if _, e = tx.Exec("INSERT INTO runs VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET body=excluded.body WHERE project=excluded.project", r.ID, p.ID, r.Task, string(b)); e != nil {
			return e
		}
	}
	if e = validatePortfolio(tx); e != nil {
		return e
	}
	if _, e = tx.Exec("INSERT INTO events(project,at,summary) VALUES(?,?,?)", p.ID, p.Updated.Format(time.RFC3339), summary); e != nil {
		return e
	}
	if _, e = tx.Exec("INSERT OR REPLACE INTO revisions(project,rev,at,summary,body) VALUES(?,?,?,?,?)", p.ID, p.Revision, p.Updated.Format(time.RFC3339), summary, string(data)); e != nil {
		return e
	}
	// Hold the revision lock through promotion. A stale approval must not
	// touch the user's file. Reapplying identical bytes is safe after a crash.
	if len(runs) == 1 && runs[0] != nil && runs[0].State == "approved" {
		r := runs[0]
		if e = apply(p, r); e != nil {
			return e
		}
	}
	return tx.Commit()
}
func (a *App) history(p *Project) ([]string, error) {
	rows, e := a.db.Query("SELECT at,summary FROM events WHERE project=? ORDER BY seq DESC LIMIT 100", p.ID)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var at, s string
		if e = rows.Scan(&at, &s); e != nil {
			return nil, e
		}
		out = append(out, at+"  "+s)
	}
	return out, rows.Err()
}
func exclusive(path string, body []byte) error {
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	_, e = f.Write(body)
	if e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e != nil {
		os.Remove(path)
		return e
	}
	return closeErr
}
func (a *App) link(p *Project) error {
	dir := filepath.Join(a.cwd, ".siltpm")
	if e := os.Mkdir(dir, 0700); e != nil && !os.IsExist(e) {
		return e
	}
	info, e := os.Lstat(dir)
	if e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("unsafe .siltpm directory")
	}
	path := filepath.Join(dir, "project.json")
	manifest := struct {
		Schema   int
		ID, Name string
	}{1, p.ID, p.Name}
	data, _ := json.MarshalIndent(manifest, "", "  ")
	existing, e := os.ReadFile(path)
	created := false
	if errors.Is(e, os.ErrNotExist) {
		if e = exclusive(path, data); e != nil {
			return e
		}
		created = true
	} else if e != nil {
		return e
	} else {
		manifest.ID, manifest.Schema = "", 0
		if json.Unmarshal(existing, &manifest) != nil || manifest.ID != p.ID || manifest.Schema != 1 {
			return fmt.Errorf("folder belongs to another project")
		}
	}
	p.Root = a.cwd
	if e = a.save(p, "Linked "+p.Name, nil); e != nil && created {
		os.Remove(path)
	}
	return e
}
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// VACUUM INTO creates a consistent snapshot including committed WAL pages.
func (a *App) backup(path string) error {
	full, e := filepath.Abs(path)
	if e != nil {
		return e
	}
	if _, e = os.Lstat(full); !os.IsNotExist(e) {
		return fmt.Errorf("choose a new backup path")
	}
	if _, e = a.db.Exec("VACUUM INTO " + quote(full)); e != nil {
		return e
	}
	return os.Chmod(full, 0600)
}
func (a *App) restore(path string) error {
	full, e := filepath.Abs(path)
	if e != nil {
		return e
	}
	if f, e := os.Stat(full); e != nil || !f.Mode().IsRegular() {
		return fmt.Errorf("backup file required")
	}
	if samePath(full, filepath.Join(a.home, "siltpm.db")) {
		return fmt.Errorf("select a separate backup")
	}
	if _, e = a.db.Exec("ATTACH DATABASE " + quote(full) + " AS snapshot"); e != nil {
		return e
	}
	defer a.db.Exec("DETACH DATABASE snapshot")
	var result string
	var v int
	if e = a.db.QueryRow("PRAGMA snapshot.integrity_check").Scan(&result); e != nil || result != "ok" {
		return fmt.Errorf("invalid backup")
	}
	if e = a.db.QueryRow("PRAGMA snapshot.user_version").Scan(&v); e != nil || v != 1 {
		return fmt.Errorf("unsupported backup")
	}
	var bad int
	if e = a.db.QueryRow("SELECT count(*) FROM snapshot.projects WHERE NOT json_valid(body)").Scan(&bad); e != nil || bad > 0 {
		return fmt.Errorf("invalid projects")
	}
	tx, e := a.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	_, e = tx.Exec(`DELETE FROM runs; DELETE FROM events; DELETE FROM revisions; DELETE FROM projects;
 INSERT INTO projects SELECT * FROM snapshot.projects;
 INSERT INTO events SELECT * FROM snapshot.events;
 INSERT INTO runs SELECT * FROM snapshot.runs;`)
	if e != nil {
		return e
	}
	// Restore optional tables when present (keeps compatibility with older backups).
	for _, tbl := range []string{"revisions", "templates", "outbox"} {
		var present int
		if err := tx.QueryRow("SELECT count(*) FROM snapshot.sqlite_master WHERE type='table' AND name=?", tbl).Scan(&present); err == nil && present > 0 {
			if _, e = tx.Exec("DELETE FROM " + tbl + "; INSERT INTO " + tbl + " SELECT * FROM snapshot." + tbl); e != nil {
				return e
			}
		}
	}
	return tx.Commit()
}
