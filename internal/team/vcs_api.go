package team

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

const maxVCSPayload = 16 << 20 // 16 MiB per blob/snapshot

func (s Server) initVCS() error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS vcs_blobs (
 project TEXT NOT NULL, hash TEXT NOT NULL, body TEXT NOT NULL,
 PRIMARY KEY(project, hash))`,
		`CREATE TABLE IF NOT EXISTS vcs_snapshots (
 project TEXT NOT NULL, id TEXT NOT NULL, body TEXT NOT NULL,
 PRIMARY KEY(project, id))`,
		`CREATE TABLE IF NOT EXISTS vcs_refs (
 project TEXT NOT NULL, branch TEXT NOT NULL, snap_id TEXT NOT NULL,
 updated TEXT NOT NULL, PRIMARY KEY(project, branch))`,
	} {
		if _, err := s.DB.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

func (s Server) vcsRoute(w http.ResponseWriter, r *http.Request, id, role string, hub *broker) {
	prefix := "/v1/projects/" + id + "/vcs/"
	rest := strings.TrimPrefix(r.URL.Path, prefix)
	switch {
	case strings.HasPrefix(rest, "blobs/"):
		s.vcsBlob(w, r, id, strings.TrimPrefix(rest, "blobs/"), role)
	case strings.HasPrefix(rest, "snapshots/"):
		s.vcsSnap(w, r, id, strings.TrimPrefix(rest, "snapshots/"), role)
	case strings.HasPrefix(rest, "refs/"):
		s.vcsRef(w, r, id, strings.TrimPrefix(rest, "refs/"), role, hub)
	default:
		http.NotFound(w, r)
	}
}

func (s Server) vcsBlob(w http.ResponseWriter, r *http.Request, id, hash, role string) {
	if len(hash) != 64 {
		http.Error(w, "invalid blob hash", 400)
		return
	}
	if _, err := hex.DecodeString(hash); err != nil {
		http.Error(w, "invalid blob hash", 400)
		return
	}
	ctx := r.Context()
	if r.Method == http.MethodGet {
		var encoded string
		err := s.DB.QueryRowContext(ctx, "SELECT body FROM vcs_blobs WHERE project=$1 AND hash=$2", id, hash).Scan(&encoded)
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "storage error", 500)
			return
		}
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			http.Error(w, "corrupt blob", 500)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(raw)
		return
	}
	if r.Method != http.MethodPut {
		http.Error(w, "method not allowed", 405)
		return
	}
	if role == "viewer" {
		http.Error(w, "read only", 403)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxVCSPayload+1))
	if err != nil || len(raw) > maxVCSPayload {
		http.Error(w, "invalid blob size", 400)
		return
	}
	// Verify uncompressed SHA-256 matches the addressed hash.
	check := raw
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			http.Error(w, "invalid gzip blob", 400)
			return
		}
		check, err = io.ReadAll(io.LimitReader(zr, 50<<20+1))
		_ = zr.Close()
		if err != nil {
			http.Error(w, "invalid gzip blob", 400)
			return
		}
	}
	sum := sha256.Sum256(check)
	if hex.EncodeToString(sum[:]) != hash {
		http.Error(w, "blob digest mismatch", 400)
		return
	}
	encoded := base64.StdEncoding.EncodeToString(raw)
	_, err = s.DB.ExecContext(ctx, "INSERT INTO vcs_blobs(project,hash,body) VALUES ($1,$2,$3) ON CONFLICT(project,hash) DO NOTHING", id, hash, encoded)
	if err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	w.WriteHeader(204)
}

func (s Server) vcsSnap(w http.ResponseWriter, r *http.Request, id, snapID, role string) {
	if snapID == "" || strings.ContainsAny(snapID, "/\\..") {
		http.Error(w, "invalid snapshot ID", 400)
		return
	}
	ctx := r.Context()
	if r.Method == http.MethodGet {
		var body string
		err := s.DB.QueryRowContext(ctx, "SELECT body FROM vcs_snapshots WHERE project=$1 AND id=$2", id, snapID).Scan(&body)
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "storage error", 500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
		return
	}
	if r.Method != http.MethodPut {
		http.Error(w, "method not allowed", 405)
		return
	}
	if role == "viewer" {
		http.Error(w, "read only", 403)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxVCSPayload+1))
	if err != nil || len(raw) > maxVCSPayload {
		http.Error(w, "invalid snapshot size", 400)
		return
	}
	var meta struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &meta) != nil || meta.ID != snapID {
		http.Error(w, "snapshot ID mismatch", 400)
		return
	}
	_, err = s.DB.ExecContext(ctx, "INSERT INTO vcs_snapshots(project,id,body) VALUES ($1,$2,$3) ON CONFLICT(project,id) DO NOTHING", id, snapID, string(raw))
	if err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	w.WriteHeader(204)
}

func (s Server) vcsRef(w http.ResponseWriter, r *http.Request, id, branch, role string, hub *broker) {
	if branch == "" || strings.Contains(branch, "..") || strings.ContainsRune(branch, '\\') {
		http.Error(w, "invalid branch name", 400)
		return
	}
	ctx := r.Context()
	if r.Method == http.MethodGet {
		var snapID string
		err := s.DB.QueryRowContext(ctx, "SELECT snap_id FROM vcs_refs WHERE project=$1 AND branch=$2", id, branch).Scan(&snapID)
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "storage error", 500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"branch": branch, "snap_id": snapID})
		return
	}
	if r.Method != http.MethodPut {
		http.Error(w, "method not allowed", 405)
		return
	}
	if role == "viewer" {
		http.Error(w, "read only", 403)
		return
	}
	var req struct {
		SnapID string `json:"snap_id"`
		Expect string `json:"expect,omitempty"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil || req.SnapID == "" {
		http.Error(w, "snap_id required", 400)
		return
	}
	var exists int
	if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM vcs_snapshots WHERE project=$1 AND id=$2", id, req.SnapID).Scan(&exists); err != nil || exists == 0 {
		http.Error(w, "snapshot must be uploaded before ref update", 409)
		return
	}
	var cur string
	err := s.DB.QueryRowContext(ctx, "SELECT snap_id FROM vcs_refs WHERE project=$1 AND branch=$2", id, branch).Scan(&cur)
	if err == nil && req.Expect != "" && cur != req.Expect {
		http.Error(w, "remote ref moved", 412)
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = s.DB.ExecContext(ctx, `INSERT INTO vcs_refs(project,branch,snap_id,updated) VALUES ($1,$2,$3,$4)
 ON CONFLICT(project,branch) DO UPDATE SET snap_id=excluded.snap_id,updated=excluded.updated`, id, branch, req.SnapID, now)
	if err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	var latestRev int64
	_ = s.DB.QueryRowContext(ctx, "SELECT COALESCE(MAX(rev),0) FROM revisions WHERE project=$1", id).Scan(&latestRev)
	hub.publish(id, latestRev)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"branch": branch, "snap_id": req.SnapID})
}
