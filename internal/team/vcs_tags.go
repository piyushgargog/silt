package team

import (
	"encoding/json"
	"github.com/piyushgargog/silt/internal/tagref"
	"io"
	"net/http"
)

func (s Server) vcsTags(w http.ResponseWriter, r *http.Request, id, role string) {
	ctx := r.Context()
	storageError := func() { http.Error(w, "tag storage failed", 500) }
	tags := []tagref.Tag{}
	if r.Method == "GET" {
		rows, e := s.DB.QueryContext(ctx, "SELECT name,snap_id,message FROM vcs_tags WHERE project=$1 ORDER BY name", id)
		if e != nil {
			storageError()
			return
		}
		defer rows.Close()
		for rows.Next() {
			var t tagref.Tag
			if rows.Scan(&t.Name, &t.Snapshot, &t.Message) != nil {
				storageError()
				return
			}
			tags = append(tags, t)
		}
		if rows.Err() != nil {
			storageError()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(tags)
		return
	}
	if r.Method != "PUT" {
		http.Error(w, "method not allowed", 405)
		return
	}
	if role == "viewer" {
		http.Error(w, "read only", 403)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxVCSPayload))
	if err != nil || json.Unmarshal(raw, &tags) != nil || len(tags) == 0 {
		http.Error(w, "invalid tags", 400)
		return
	}
	for _, t := range tags {
		if t.Validate() != nil {
			http.Error(w, "invalid tag", 400)
			return
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		storageError()
		return
	}
	defer tx.Rollback()
	for _, t := range tags {
		result, e := tx.ExecContext(ctx, `INSERT INTO vcs_tags(project,name,snap_id,message) SELECT project,$1,id,$2 FROM vcs_snapshots WHERE project=$3 AND id=$4 ON CONFLICT(project,name) DO NOTHING`, t.Name, t.Message, id, t.Snapshot)
		if e != nil {
			storageError()
			return
		}
		n, e := result.RowsAffected()
		if e != nil {
			storageError()
			return
		}
		if n != 1 {
			http.Error(w, "snapshot missing or tag already exists", 409)
			return
		}
	}
	if tx.Commit() != nil {
		storageError()
		return
	}
	w.WriteHeader(204)
}
