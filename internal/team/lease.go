package team

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/piyushgargog/silt/internal/siltpm"
)

func (s Server) lease(w http.ResponseWriter, r *http.Request, id, task, who string) {
	if r.Method != "POST" {
		http.Error(w, "post required", 405)
		return
	}
	var request struct {
		Proof, Action     string
		Seconds, Revision int64
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&request) != nil || len(request.Proof) != 64 || request.Seconds < 0 || request.Seconds > 3600 {
		http.Error(w, "bad lease", 400)
		return
	}
	proof := fmt.Sprintf("%x", sha256.Sum256([]byte(request.Proof)))
	ctx := r.Context()
	now := time.Now().UnixMilli()
	expiry := now + request.Seconds*1000
	var res sql.Result
	var err error
	if request.Action != "release" {
		var rev int64
		var text string
		err = s.DB.QueryRowContext(ctx, "SELECT rev,body FROM revisions WHERE project=$1 ORDER BY rev DESC LIMIT 1", id).Scan(&rev, &text)
		if err != nil || request.Revision != rev {
			http.Error(w, "sync required", 412)
			return
		}
		snap, e := siltpm.DecodeSnapshot(strings.NewReader(text))
		if e != nil || !snap.Claimable(task) {
			http.Error(w, "task unavailable", 409)
			return
		}
	}
	switch request.Action {
	case "claim":
		if request.Seconds == 0 {
			http.Error(w, "duration required", 400)
			return
		}
		res, err = s.DB.ExecContext(ctx, `INSERT INTO leases(project,task,actor,proof,expires) VALUES ($1,$2,$3,$4,$5) ON CONFLICT(project,task) DO UPDATE SET actor=excluded.actor,proof=excluded.proof,expires=excluded.expires WHERE leases.expires<=$6`, id, task, who, proof, expiry, now)
	case "renew":
		if request.Seconds == 0 {
			http.Error(w, "duration required", 400)
			return
		}
		res, err = s.DB.ExecContext(ctx, "UPDATE leases SET expires=$5 WHERE project=$1 AND task=$2 AND actor=$3 AND proof=$4 AND expires>$6", id, task, who, proof, expiry, now)
	case "release":
		res, err = s.DB.ExecContext(ctx, "DELETE FROM leases WHERE project=$1 AND task=$2 AND actor=$3 AND proof=$4", id, task, who, proof)
	case "check":
		err = s.DB.QueryRowContext(ctx, "SELECT expires FROM leases WHERE project=$1 AND task=$2 AND actor=$3 AND proof=$4 AND expires>$5", id, task, who, proof, now).Scan(&expiry)
		if err == sql.ErrNoRows {
			http.Error(w, "stale lease", 409)
			return
		}
	default:
		http.Error(w, "bad action", 400)
		return
	}
	if err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	if res != nil {
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			http.Error(w, "claim conflict", 409)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]int64{"remaining_ms": max(0, expiry-time.Now().UnixMilli())})
}
