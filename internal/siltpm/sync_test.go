package siltpm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMergeEdits(t *testing.T) {
	p := &Project{ID: "5a47aee5-c014-4188-8d78-dd8df2a79848", Name: "Shop", Mode: "tasks", State: "active", Priority: "normal"}
	p.add("A")
	base, _ := snapshot(p)
	p.Tasks[0].Priority = "high"
	p.add("Left")
	local, _ := snapshot(p)
	right, _ := base.project()
	right.Tasks[0].Due = "2028-01-01"
	right.add("Right")
	right.Entries = append(right.Entries, Entry{ID: "4966e672-7462-4828-a04e-99ab66097427", Task: "T2", Body: "for right", Kind: "note"})
	// Base and its project share pointers, so reconstruct the original record.
	base.Tasks = []*Task{new(Task)}
	*base.Tasks[0] = *local.Tasks[0]
	base.Tasks[0].Priority = "normal"
	remote, _ := snapshot(right)
	m := mergePlan{}
	b, e := m.merge(base, local, remote)
	if e != nil {
		t.Fatal(e)
	}
	if len(m.conflicts) != 0 || len(b.Tasks) != 3 || b.Tasks[0].Due == "" || b.Tasks[0].Priority != "high" || b.Entries[0].Task != "T3" {
		t.Fatalf("%+v %+v", b, m)
	}
}
func TestTeamSync(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "Site")
	invoke(t, 0, "add", "Fix")
	invoke(t, 0, "journal", "private-only")
	a := opened(t)
	p, e := a.resolve()
	if e != nil {
		t.Fatal(e)
	}
	var lock sync.Mutex
	var rev int64
	var data Snapshot
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lock.Lock()
		defer lock.Unlock()
		if r.Header.Get("Authorization") != "Bearer test" {
			w.WriteHeader(401)
			return
		}
		if r.Method == "PUT" {
			if r.Header.Get("If-Match") != strconv.Quote(fmt.Sprint(rev)) {
				w.WriteHeader(412)
				return
			}
			s, e := DecodeSnapshot(r.Body)
			if e != nil {
				t.Error(e)
				w.WriteHeader(400)
				return
			}
			for _, v := range s.Entries {
				if v.Private || strings.Contains(v.Body, "private-only") {
					t.Error("private data sent")
				}
			}
			data = s
			rev++
			w.Header().Set("ETag", strconv.Quote(fmt.Sprint(rev)))
			w.WriteHeader(204)
			return
		}
		w.Header().Set("ETag", strconv.Quote(fmt.Sprint(rev)))
		json.NewEncoder(w).Encode(data)
	}))
	defer server.Close()
	h := endpoint{server.URL, "test", server.Client()}
	reload := func(a *App) *Project {
		p, e := a.resolve()
		if e != nil {
			t.Fatal(e)
		}
		return p
	}
	if e = a.synchronize(p, h, true, false, "", 0); e != nil {
		t.Fatal(e)
	}
	t.Setenv("SILTPM_HOME", t.TempDir())
	b := opened(t)
	b.project = p.ID
	snap, v, e := h.call(p.ID, 0, nil)
	if e != nil {
		t.Fatal(e)
	}
	q, e := snap.project()
	if e != nil {
		t.Fatal(e)
	}
	q.Remote = &Remote{server.URL, v, snap, time.Now()}
	if e = b.save(q, "join", nil); e != nil {
		t.Fatal(e)
	}
	syncIt := func(app *App) {
		if err := app.synchronize(reload(app), h, false, false, "", 0); err != nil {
			t.Fatal(err)
		}
	}
	p = reload(a)
	p.Tasks[0].Due = "2028-01-10"
	if e = a.save(p, "due", nil); e != nil {
		t.Fatal(e)
	}
	q = reload(b)
	q.Tasks[0].Assignee = "bob"
	if e = b.save(q, "owner", nil); e != nil {
		t.Fatal(e)
	}
	syncIt(a)
	syncIt(b)
	syncIt(a)
	p = reload(a)
	if len(p.Entries) != 1 || p.Tasks[0].Assignee != "bob" || p.Tasks[0].Due == "" {
		t.Fatal("lost independent edit")
	}
	q = reload(b)
	q.Tasks[0].State = "blocked"
	q.Tasks[0].Reason = "wait"
	if e = b.save(q, "block", nil); e != nil {
		t.Fatal(e)
	}
	syncIt(b)
	p.Tasks[0].State = "done"
	now := time.Now()
	p.Tasks[0].Completed = &now
	if e = a.save(p, "done", nil); e != nil {
		t.Fatal(e)
	}
	e = a.synchronize(p, h, false, false, "", 0)
	if e == nil || !strings.Contains(e.Error(), "T1.status") {
		t.Fatal(e)
	}
	_, v, e = h.call(p.ID, 0, nil)
	if e != nil {
		t.Fatal(e)
	}
	if e = a.synchronize(p, h, false, false, "remote", v); e != nil {
		t.Fatal(e)
	}
	if reload(a).Tasks[0].State != "blocked" {
		t.Fatal("wrong resolution")
	}
}
