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
	"slices"
	"strings"
	"time"

	"github.com/piyushgargog/silt/internal/siltpm"
)

const maxVCSPayload = 16 << 20 // 16 MiB per blob/snapshot

func (s Server) initVCS() error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS vcs_tags (project TEXT NOT NULL,name TEXT NOT NULL,snap_id TEXT NOT NULL,message TEXT NOT NULL,PRIMARY KEY(project,name))`,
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
	case strings.HasPrefix(rest, "lfs/"):
		s.largeFile(w, r, id, strings.TrimPrefix(rest, "lfs/"), role)
	case rest == "tags":
		s.vcsTags(w, r, id, role)
	case rest == "blobs/missing":
		s.vcsBlobsMissing(w, r, id)
	case rest == "blobs/bundle":
		s.vcsBlobsBundle(w, r, id, role)
	case rest == "blobs/fetch":
		s.vcsBlobsFetch(w, r, id)
	case strings.HasPrefix(rest, "blobs/"):
		s.vcsBlob(w, r, id, strings.TrimPrefix(rest, "blobs/"), role)
	case strings.HasPrefix(rest, "snapshots/"):
		tail := strings.TrimPrefix(rest, "snapshots/")
		if strings.HasSuffix(tail, "/tree") {
			s.vcsSnapTree(w, r, id, strings.TrimSuffix(tail, "/tree"))
			return
		}
		s.vcsSnap(w, r, id, tail, role)
	case rest == "refs":
		s.vcsListRefs(w, r, id)
	case strings.HasPrefix(rest, "refs/"):
		s.vcsRef(w, r, id, strings.TrimPrefix(rest, "refs/"), role, hub)
	case rest == "diff":
		s.vcsDiff(w, r, id)
	default:
		http.NotFound(w, r)
	}
}

func verifyVCSBlobDigest(raw []byte, hash string) (int, string) {
	hasher := sha256.New()
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return 400, "invalid gzip blob"
		}
		n, err := io.Copy(hasher, io.LimitReader(zr, 50<<20+1))
		_ = zr.Close()
		if err != nil || n > 50<<20 {
			return 400, "invalid gzip blob"
		}
	} else {
		_, _ = hasher.Write(raw)
	}
	if hex.EncodeToString(hasher.Sum(nil)) != hash {
		return 400, "blob digest mismatch"
	}
	return 0, ""
}

func validBlobHash(h string) bool {
	if len(h) != 64 {
		return false
	}
	_, err := hex.DecodeString(h)
	return err == nil
}

func (s Server) vcsBlobsMissing(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		Hashes []string `json:"hashes"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req) != nil || len(req.Hashes) > siltpm.VCSMaxBatchHashes {
		http.Error(w, "invalid batch request", 400)
		return
	}
	missing := []string{}
	seen := map[string]bool{}
	for _, h := range req.Hashes {
		if !validBlobHash(h) {
			http.Error(w, "invalid blob hash", 400)
			return
		}
		if seen[h] {
			continue
		}
		seen[h] = true
		var exists int
		err := s.DB.QueryRowContext(r.Context(), "SELECT 1 FROM vcs_blobs WHERE project=$1 AND hash=$2", id, h).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			missing = append(missing, h)
		} else if err != nil {
			http.Error(w, "storage error", 500)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"missing": missing})
}

func (s Server) vcsBlobsBundle(w http.ResponseWriter, r *http.Request, id, role string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	if role == "viewer" {
		http.Error(w, "read only", 403)
		return
	}
	entries, err := siltpm.DecodeVCSBlobBundle(http.MaxBytesReader(w, r.Body, siltpm.VCSMaxBundleBytes), siltpm.VCSMaxBundleBytes)
	if err != nil {
		http.Error(w, "invalid blob bundle: "+err.Error(), 400)
		return
	}
	// Verify every blob's uncompressed SHA-256 before writing anything.
	for _, e := range entries {
		if code, msg := verifyVCSBlobDigest(e.Body, e.Hash); code != 0 {
			http.Error(w, msg, code)
			return
		}
	}
	stored := 0
	for _, e := range entries {
		encoded := base64.StdEncoding.EncodeToString(e.Body)
		res, err := s.DB.ExecContext(r.Context(), "INSERT INTO vcs_blobs(project,hash,body) VALUES ($1,$2,$3) ON CONFLICT(project,hash) DO NOTHING", id, e.Hash, encoded)
		if err != nil {
			http.Error(w, "storage error", 500)
			return
		}
		if n, _ := res.RowsAffected(); n > 0 {
			stored++
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"received": len(entries), "stored": stored})
}

func (s Server) vcsBlobsFetch(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		Hashes []string `json:"hashes"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req) != nil || len(req.Hashes) > siltpm.VCSMaxBatchHashes {
		http.Error(w, "invalid batch request", 400)
		return
	}
	entries := make([]siltpm.VCSBundleEntry, 0, len(req.Hashes))
	seen := map[string]bool{}
	var total int64 = 8
	for _, h := range req.Hashes {
		if !validBlobHash(h) {
			http.Error(w, "invalid blob hash", 400)
			return
		}
		if seen[h] {
			continue
		}
		seen[h] = true
		var encoded string
		err := s.DB.QueryRowContext(r.Context(), "SELECT body FROM vcs_blobs WHERE project=$1 AND hash=$2", id, h).Scan(&encoded)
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
		total += 68 + int64(len(raw))
		if total > siltpm.VCSMaxBundleBytes {
			http.Error(w, "requested bundle exceeds limit", 413)
			return
		}
		entries = append(entries, siltpm.VCSBundleEntry{Hash: h, Body: raw})
	}
	wire, err := siltpm.EncodeVCSBlobBundle(entries)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", siltpm.VCSBlobBundleMIME)
	_, _ = w.Write(wire)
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
	if r.Method == http.MethodHead {
		var exists int
		err := s.DB.QueryRowContext(ctx, "SELECT 1 FROM vcs_blobs WHERE project=$1 AND hash=$2", id, hash).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			w.WriteHeader(404)
			return
		}
		if err != nil {
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(200)
		return
	}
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
	if code, msg := verifyVCSBlobDigest(raw, hash); code != 0 {
		http.Error(w, msg, code)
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

func (s Server) vcsListRefs(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), "SELECT branch,snap_id,updated FROM vcs_refs WHERE project=$1 ORDER BY branch ASC", id)
	if err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	defer rows.Close()
	type refItem struct {
		Branch  string `json:"branch"`
		SnapID  string `json:"snap_id"`
		Updated string `json:"updated"`
	}
	refs := []refItem{}
	for rows.Next() {
		var it refItem
		if err := rows.Scan(&it.Branch, &it.SnapID, &it.Updated); err != nil {
			http.Error(w, "storage error", 500)
			return
		}
		refs = append(refs, it)
	}
	if err := rows.Err(); err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"refs": refs})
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
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var result sql.Result
	var err error
	if req.Expect == "" {
		result, err = s.DB.ExecContext(ctx, `INSERT INTO vcs_refs(project,branch,snap_id,updated) VALUES ($1,$2,$3,$4) ON CONFLICT(project,branch) DO NOTHING`, id, branch, req.SnapID, now)
	} else {
		result, err = s.DB.ExecContext(ctx, `UPDATE vcs_refs SET snap_id=$1,updated=$2 WHERE project=$3 AND branch=$4 AND snap_id=$5`, req.SnapID, now, id, branch, req.Expect)
	}
	if err == nil {
		var n int64
		n, err = result.RowsAffected()
		if err == nil && n != 1 {
			http.Error(w, "remote ref moved", 412)
			return
		}
	}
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

func matchPrefix(rel, prefix string) bool {
	if prefix == "" {
		return true
	}
	norm := strings.TrimSuffix(strings.TrimPrefix(prefix, "/"), "/")
	return rel == norm || strings.HasPrefix(rel, norm+"/")
}

func (s Server) loadVCSTree(ctx *http.Request, projectID, snapID string) (map[string]string, error) {
	var body string
	err := s.DB.QueryRowContext(ctx.Context(), "SELECT body FROM vcs_snapshots WHERE project=$1 AND id=$2", projectID, snapID).Scan(&body)
	if err != nil {
		return nil, err
	}
	var snap struct {
		Tree map[string]string `json:"tree"`
	}
	if err = json.Unmarshal([]byte(body), &snap); err != nil {
		return nil, err
	}
	if snap.Tree == nil {
		snap.Tree = map[string]string{}
	}
	return snap.Tree, nil
}

// vcsSnapTree returns only matching file paths and hashes for selective fetch.
func (s Server) vcsSnapTree(w http.ResponseWriter, r *http.Request, id, snapID string) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	if snapID == "" || strings.ContainsAny(snapID, "/\\..") {
		http.Error(w, "invalid snapshot ID", 400)
		return
	}
	tree, err := s.loadVCSTree(r, id, snapID)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	prefix := r.URL.Query().Get("prefix")
	filtered := map[string]string{}
	for rel, h := range tree {
		if matchPrefix(rel, prefix) {
			filtered[rel] = h
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": snapID, "prefix": prefix, "tree": filtered})
}

// vcsDiff computes changed paths entirely server-side without transferring blobs.
func (s Server) vcsDiff(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	fromID := r.URL.Query().Get("from")
	toID := r.URL.Query().Get("to")
	prefix := r.URL.Query().Get("prefix")
	if fromID == "" || toID == "" {
		http.Error(w, "from and to snapshot IDs required", 400)
		return
	}
	fromTree, err := s.loadVCSTree(r, id, fromID)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	toTree, err := s.loadVCSTree(r, id, toID)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	added, modified, deleted := []string{}, []string{}, []string{}
	for rel, h := range toTree {
		if !matchPrefix(rel, prefix) {
			continue
		}
		old, ok := fromTree[rel]
		if !ok {
			added = append(added, rel)
		} else if old != h {
			modified = append(modified, rel)
		}
	}
	for rel := range fromTree {
		if !matchPrefix(rel, prefix) {
			continue
		}
		if _, ok := toTree[rel]; !ok {
			deleted = append(deleted, rel)
		}
	}
	slices.Sort(added)
	slices.Sort(modified)
	slices.Sort(deleted)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"from":     fromID,
		"to":       toID,
		"prefix":   prefix,
		"added":    added,
		"modified": modified,
		"deleted":  deleted,
	})
}
