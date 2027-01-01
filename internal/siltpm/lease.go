package siltpm

import (
	"bytes"
	"encoding/json"
	"github.com/google/uuid"
	"net/http"
	"time"
)

func (s Snapshot) Claimable(uid string) bool {
	p, e := s.project()
	if e != nil || p.State != "active" {
		return false
	}
	t := p.task(uid)
	return t != nil && t.UID == uid && t.State != "done" && len(p.children(t.ID)) == 0 && p.blocked(t) == ""
}
func (p *Project) remoteLease(t *Task, proof, action string, ttl time.Duration) (time.Time, error) {
	h, e := configured()
	if e != nil {
		return time.Time{}, e
	}
	if p.Remote == nil || h.server != p.Remote.Server || uuid.Validate(p.ID) != nil || uuid.Validate(t.UID) != nil {
		return time.Time{}, fail(5, "check server binding")
	}
	data, _ := json.Marshal(map[string]any{"proof": proof, "action": action, "seconds": int64(ttl / time.Second), "revision": p.Remote.Revision})
	req, e := http.NewRequest("POST", h.server+"/v1/projects/"+p.ID+"/claims/"+t.UID, bytes.NewReader(data))
	if e != nil {
		return time.Time{}, e
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	req.Header.Set("Content-Type", "application/json")
	start := time.Now()
	res, e := h.client.Do(req)
	if e != nil {
		return time.Time{}, fail(6, "cannot coordinate team work while offline")
	}
	defer res.Body.Close()
	if res.StatusCode == 409 {
		return time.Time{}, fail(4, "another agent owns this task or the claim has expired")
	}
	if res.StatusCode == 412 {
		return time.Time{}, fail(4, "sync project before claiming shared work")
	}
	if res.StatusCode != 200 {
		return time.Time{}, fail(5, "team lease denied (%d)", res.StatusCode)
	}
	var result struct {
		MS int64 `json:"remaining_ms"`
	}
	if e = json.NewDecoder(res.Body).Decode(&result); e != nil {
		return time.Time{}, e
	}
	return start.Add(time.Duration(result.MS) * time.Millisecond), nil
}
func (p *Project) reserveRun(t *Task, r *Run, ttl time.Duration) error {
	if p.Remote == nil {
		return nil
	}
	op := "claim"
	proof := digest([]byte(uuid.NewString()))
	if t.held() {
		op = "renew"
		proof = t.Lease.Token
	}
	if _, e := p.remoteLease(t, proof, op, ttl+time.Minute); e != nil {
		return e
	}
	r.Proof = proof
	return nil
}
