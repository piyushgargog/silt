// Package team serves immutable project revisions. It never accepts commands,
// filesystem paths or agent configuration from clients.
package team

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/piyushgargog/silt/internal/siltpm"
)

type Identity func(context.Context, string) (string, error)
type Roles map[string]map[string]string
type Server struct {
	assetSlots chan struct{}
	AssetDir   string
	DB         *sql.DB
	Identity   Identity
	Roles      Roles
}

func (s Server) Init() error {
	if s.Identity == nil {
		return fmt.Errorf("identity verifier required")
	}
	for id, members := range s.Roles {
		if uuid.Validate(id) != nil {
			return fmt.Errorf("invalid project ID")
		}
		for sub, role := range members {
			if sub == "" || !(role == "owner" || role == "maintainer" || role == "contributor" || role == "viewer") {
				return fmt.Errorf("invalid role mapping")
			}
		}
	}
	_, e := s.DB.Exec(`CREATE TABLE IF NOT EXISTS revisions (
 project TEXT NOT NULL, rev BIGINT NOT NULL, actor TEXT NOT NULL, created TEXT NOT NULL,
 body TEXT NOT NULL, PRIMARY KEY(project,rev))`)
	if e == nil {
		_, e = s.DB.Exec(`CREATE TABLE IF NOT EXISTS leases(project TEXT NOT NULL,task TEXT NOT NULL,actor TEXT NOT NULL,proof TEXT NOT NULL,expires BIGINT NOT NULL,PRIMARY KEY(project,task))`)
	}
	if e == nil {
		e = s.initOps()
	}
	if e == nil {
		e = s.initVCS()
	}
	return e
}
func (s Server) Handler() http.Handler {
	s.assetSlots = make(chan struct{}, 8)
	hub := newBroker()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/projects", func(w http.ResponseWriter, r *http.Request) { s.listProjects(w, r) })
	mux.HandleFunc("/v1/projects/{id}", func(w http.ResponseWriter, r *http.Request) { s.project(w, r, hub) })
	mux.HandleFunc("/v1/projects/{id}/claims/{task}", func(w http.ResponseWriter, r *http.Request) { s.project(w, r, hub) })
	mux.HandleFunc("/v1/projects/{id}/changes", func(w http.ResponseWriter, r *http.Request) { s.project(w, r, hub) })
	mux.HandleFunc("/v1/projects/{id}/events", func(w http.ResponseWriter, r *http.Request) { s.project(w, r, hub) })
	mux.HandleFunc("/v1/projects/{id}/operations", func(w http.ResponseWriter, r *http.Request) { s.project(w, r, hub) })
	mux.HandleFunc("/v1/projects/{id}/conflicts", func(w http.ResponseWriter, r *http.Request) { s.project(w, r, hub) })
	mux.HandleFunc("/v1/projects/{id}/conflicts/{conflict}/resolve", func(w http.ResponseWriter, r *http.Request) { s.project(w, r, hub) })
	mux.HandleFunc("/v1/projects/{id}/vcs/", func(w http.ResponseWriter, r *http.Request) { s.project(w, r, hub) })
	return mux
}
func (s Server) authenticate(w http.ResponseWriter, r *http.Request) (string, bool) {
	token, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !found || token == "" {
		http.Error(w, "authentication required", 401)
		return "", false
	}
	who, e := s.Identity(r.Context(), token)
	if e != nil || who == "" {
		http.Error(w, "invalid credentials", 401)
		return "", false
	}
	return who, true
}

func (s Server) listProjects(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	who, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	wantName := strings.TrimSpace(r.URL.Query().Get("name"))
	type item struct {
		ID   string `json:"id"`
		Name string `json:"name,omitempty"`
		Role string `json:"role"`
	}
	items := []item{}
	ids := make([]string, 0, len(s.Roles))
	for id, members := range s.Roles {
		if members[who] != "" {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		name := ""
		var body string
		err := s.DB.QueryRowContext(r.Context(), "SELECT body FROM revisions WHERE project=$1 ORDER BY rev DESC LIMIT 1", id).Scan(&body)
		if err == nil {
			var meta struct {
				Name string `json:"name"`
			}
			if json.Unmarshal([]byte(body), &meta) == nil {
				name = meta.Name
			}
		}
		if wantName != "" && !strings.EqualFold(name, wantName) && !strings.EqualFold(id, wantName) {
			continue
		}
		items = append(items, item{ID: id, Name: name, Role: s.Roles[id][who]})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"projects": items})
}

func (s Server) project(w http.ResponseWriter, r *http.Request, hub *broker) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	ctx := r.Context()
	who, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	role := s.Roles[id][who]
	if role == "" {
		http.Error(w, "not a member", 403)
		return
	}
	if strings.Contains(r.URL.Path, "/vcs/") {
		s.vcsRoute(w, r, id, role, hub)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/operations") {
		s.operations(w, r, id, who, role, hub)
		return
	}
	if cid := r.PathValue("conflict"); cid != "" {
		s.resolveConflict(w, r, id, cid, who, role, hub)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/conflicts") {
		s.listConflicts(w, r, id)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/changes") {
		s.changes(w, r, id)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/events") {
		s.events(w, r, id, hub)
		return
	}
	if uid := r.PathValue("task"); uid != "" {
		if role == "viewer" {
			http.Error(w, "read only", 403)
			return
		}
		s.lease(w, r, id, uid, who)
		return
	}
	if r.Method == http.MethodGet {
		var body string
		var rev int64
		query := "SELECT rev,body FROM revisions WHERE project=$1 ORDER BY rev DESC LIMIT 1"
		args := []any{id}
		if n := r.URL.Query().Get("rev"); n != "" {
			v, e := strconv.ParseInt(n, 10, 64)
			if e != nil || v < 1 {
				http.Error(w, "invalid revision", 400)
				return
			}
			query = "SELECT rev,body FROM revisions WHERE project=$1 AND rev=$2"
			args = append(args, v)
		}
		e := s.DB.QueryRowContext(ctx, query, args...).Scan(&rev, &body)
		if errors.Is(e, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if e != nil {
			http.Error(w, "storage error", 500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", fmt.Sprintf("%q", strconv.FormatInt(rev, 10)))
		fmt.Fprint(w, body)
		return
	}
	if r.Method != http.MethodPut {
		http.Error(w, "unsupported method", 405)
		return
	}
	if role == "viewer" {
		http.Error(w, "read only", 403)
		return
	}
	tag, e := strconv.Unquote(r.Header.Get("If-Match"))
	base, err := strconv.ParseInt(tag, 10, 64)
	if e != nil || err != nil || base < 0 || base >= 1<<62 {
		http.Error(w, "revision required", 428)
		return
	}
	if base == 0 && role != "owner" {
		http.Error(w, "owner must publish first", 403)
		return
	}
	b, e := siltpm.DecodeSnapshot(http.MaxBytesReader(w, r.Body, 16<<20))
	if e != nil || b.ID != id {
		http.Error(w, "invalid snapshot", 400)
		return
	}
	raw, e := json.Marshal(b)
	if e != nil {
		http.Error(w, "invalid project", 400)
		return
	}
	result, e := s.DB.ExecContext(ctx, `INSERT INTO revisions(project,rev,actor,created,body)
 SELECT $1,$2,$3,$4,$5 WHERE COALESCE((SELECT MAX(rev) FROM revisions WHERE project=$1),0)=$6
 ON CONFLICT(project,rev) DO NOTHING`, id, base+1, who, time.Now().UTC().Format(time.RFC3339Nano), string(raw), base)
	if e != nil {
		http.Error(w, "storage error", 500)
		return
	}
	if n, e := result.RowsAffected(); e != nil || n != 1 {
		http.Error(w, "stale revision", 412)
		return
	}
	hub.publish(id, base+1)
	w.Header().Set("ETag", strconv.Quote(strconv.FormatInt(base+1, 10)))
	w.WriteHeader(204)
}
