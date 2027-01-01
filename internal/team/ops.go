package team

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/piyushgargog/silt/internal/siltpm"
)

type conflictRecord struct {
	ID         string `json:"id"`
	Project    string `json:"project"`
	Entity     string `json:"entity"`
	BaseRev    int64  `json:"base_rev"`
	LocalBody  string `json:"local_body,omitempty"`
	RemoteBody string `json:"remote_body,omitempty"`
	Author     string `json:"author"`
	Status     string `json:"status"`
	Resolution string `json:"resolution,omitempty"`
	ResolvedBy string `json:"resolved_by,omitempty"`
	Created    string `json:"created"`
	ResolvedAt string `json:"resolved_at,omitempty"`
}

func (s Server) initOps() error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS operations (
 project TEXT NOT NULL, actor TEXT NOT NULL, op_id TEXT NOT NULL,
 base_rev BIGINT NOT NULL, result_rev BIGINT NOT NULL, status TEXT NOT NULL,
 created TEXT NOT NULL, PRIMARY KEY(project,actor,op_id))`,
		`CREATE TABLE IF NOT EXISTS conflicts (
 id TEXT PRIMARY KEY, project TEXT NOT NULL, entity TEXT NOT NULL,
 base_rev BIGINT NOT NULL, local_body TEXT NOT NULL, remote_body TEXT NOT NULL,
 author TEXT NOT NULL, status TEXT NOT NULL, resolution TEXT NOT NULL DEFAULT '',
 resolved_by TEXT NOT NULL DEFAULT '', created TEXT NOT NULL, resolved_at TEXT NOT NULL DEFAULT '')`,
	} {
		if _, err := s.DB.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

func (s Server) operations(w http.ResponseWriter, r *http.Request, id, who, role string, hub *broker) {
	if r.Method != http.MethodPost {
		http.Error(w, "post required", 405)
		return
	}
	if role == "viewer" {
		http.Error(w, "read only", 403)
		return
	}
	var req struct {
		OpID     string          `json:"op_id"`
		BaseRev  int64           `json:"base_rev"`
		Snapshot json.RawMessage `json:"snapshot"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid operation payload", 400)
		return
	}
	if uuid.Validate(req.OpID) != nil || req.BaseRev < 0 || req.BaseRev >= 1<<62 || len(req.Snapshot) == 0 {
		http.Error(w, "valid op_id UUID, base_rev and snapshot required", 400)
		return
	}
	ctx := r.Context()

	// Deduplicate retries before mutating revisions or creating conflicts.
	var prevRev int64
	var prevStatus string
	err := s.DB.QueryRowContext(ctx, "SELECT result_rev,status FROM operations WHERE project=$1 AND actor=$2 AND op_id=$3", id, who, req.OpID).Scan(&prevRev, &prevStatus)
	if err == nil {
		w.Header().Set("Content-Type", "application/json")
		if prevRev > 0 {
			w.Header().Set("ETag", strconv.Quote(strconv.FormatInt(prevRev, 10)))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"op_id":        req.OpID,
			"status":       prevStatus,
			"result_rev":   prevRev,
			"deduplicated": true,
		})
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "storage error", 500)
		return
	}
	if req.BaseRev == 0 && role != "owner" {
		http.Error(w, "owner must publish first", 403)
		return
	}
	snap, err := siltpm.DecodeSnapshot(strings.NewReader(string(req.Snapshot)))
	if err != nil || snap.ID != id {
		http.Error(w, "invalid snapshot", 400)
		return
	}
	canonical, err := json.Marshal(snap)
	if err != nil {
		http.Error(w, "invalid snapshot", 400)
		return
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `INSERT INTO revisions(project,rev,actor,created,body)
 SELECT $1,$2,$3,$4,$5 WHERE COALESCE((SELECT MAX(rev) FROM revisions WHERE project=$1),0)=$6
 ON CONFLICT(project,rev) DO NOTHING`, id, req.BaseRev+1, who, now, string(canonical), req.BaseRev)
	if err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	affected, err := res.RowsAffected()
	if err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	if affected == 1 {
		nextRev := req.BaseRev + 1
		if _, err = tx.ExecContext(ctx, "INSERT INTO operations(project,actor,op_id,base_rev,result_rev,status,created) VALUES ($1,$2,$3,$4,$5,$6,$7)", id, who, req.OpID, req.BaseRev, nextRev, "accepted", now); err != nil {
			http.Error(w, "storage error", 500)
			return
		}
		if err = tx.Commit(); err != nil {
			http.Error(w, "storage error", 500)
			return
		}
		hub.publish(id, nextRev)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", strconv.Quote(strconv.FormatInt(nextRev, 10)))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"op_id":        req.OpID,
			"status":       "accepted",
			"result_rev":   nextRev,
			"deduplicated": false,
		})
		return
	}

	// Base revision is stale: persist a conflict record instead of dropping the update.
	var currentRev int64
	var remoteBody string
	err = tx.QueryRowContext(ctx, "SELECT rev,body FROM revisions WHERE project=$1 ORDER BY rev DESC LIMIT 1", id).Scan(&currentRev, &remoteBody)
	if err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	cid := uuid.NewString()
	if _, err = tx.ExecContext(ctx, `INSERT INTO conflicts(id,project,entity,base_rev,local_body,remote_body,author,status,created)
 VALUES ($1,$2,$3,$4,$5,$6,$7,'open',$8)`, cid, id, id, req.BaseRev, string(canonical), remoteBody, who, now); err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO operations(project,actor,op_id,base_rev,result_rev,status,created) VALUES ($1,$2,$3,$4,$5,$6,$7)", id, who, req.OpID, req.BaseRev, currentRev, "conflict", now); err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	if err = tx.Commit(); err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"op_id":       req.OpID,
		"status":      "conflict",
		"conflict_id": cid,
		"current_rev": currentRev,
	})
}

func (s Server) listConflicts(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		http.Error(w, "get required", 405)
		return
	}
	status := r.URL.Query().Get("status")
	query := "SELECT id,project,entity,base_rev,author,status,resolution,resolved_by,created,resolved_at FROM conflicts WHERE project=$1"
	args := []any{id}
	if status != "" {
		if status != "open" && status != "resolved" {
			http.Error(w, "invalid status filter", 400)
			return
		}
		query += " AND status=$2"
		args = append(args, status)
	}
	query += " ORDER BY created DESC LIMIT 100"
	rows, err := s.DB.QueryContext(r.Context(), query, args...)
	if err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	defer rows.Close()
	out := []conflictRecord{}
	for rows.Next() {
		var c conflictRecord
		if err = rows.Scan(&c.ID, &c.Project, &c.Entity, &c.BaseRev, &c.Author, &c.Status, &c.Resolution, &c.ResolvedBy, &c.Created, &c.ResolvedAt); err != nil {
			http.Error(w, "storage error", 500)
			return
		}
		out = append(out, c)
	}
	if err = rows.Err(); err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"project": id, "conflicts": out})
}

func (s Server) resolveConflict(w http.ResponseWriter, r *http.Request, id, cid, who, role string, hub *broker) {
	if r.Method != http.MethodPost {
		http.Error(w, "post required", 405)
		return
	}
	if role != "owner" && role != "maintainer" {
		http.Error(w, "owner or maintainer required", 403)
		return
	}
	var req struct {
		Resolution  string `json:"resolution"`
		ExpectedRev int64  `json:"expected_rev"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "invalid resolution payload", 400)
		return
	}
	if (req.Resolution != "local" && req.Resolution != "remote") || req.ExpectedRev < 1 {
		http.Error(w, "resolution (local|remote) and expected_rev required", 400)
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	defer tx.Rollback()

	var status, localBody string
	err = tx.QueryRowContext(ctx, "SELECT status,local_body FROM conflicts WHERE id=$1 AND project=$2", cid, id).Scan(&status, &localBody)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	if status != "open" {
		http.Error(w, "conflict already resolved", 409)
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	resultRev := req.ExpectedRev
	if req.Resolution == "local" {
		res, err := tx.ExecContext(ctx, `INSERT INTO revisions(project,rev,actor,created,body)
 SELECT $1,$2,$3,$4,$5 WHERE COALESCE((SELECT MAX(rev) FROM revisions WHERE project=$1),0)=$6
 ON CONFLICT(project,rev) DO NOTHING`, id, req.ExpectedRev+1, who, now, localBody, req.ExpectedRev)
		if err != nil {
			http.Error(w, "storage error", 500)
			return
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			http.Error(w, "stale revision", 412)
			return
		}
		resultRev = req.ExpectedRev + 1
	}
	if _, err = tx.ExecContext(ctx, "UPDATE conflicts SET status='resolved',resolution=$1,resolved_by=$2,resolved_at=$3 WHERE id=$4 AND project=$5", req.Resolution, who, now, cid, id); err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	if err = tx.Commit(); err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	if req.Resolution == "local" {
		hub.publish(id, resultRev)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"conflict_id": cid,
		"status":      "resolved",
		"resolution":  req.Resolution,
		"result_rev":  resultRev,
	})
}
