package siltpm

import (
	"bytes"
	"testing"
	"time"
)

func FuzzDecodeSnapshot(f *testing.F) {
	f.Add([]byte(`{"Schema":1,"ID":"5a47aee5-c014-4188-8d78-dd8df2a79848","Name":"Demo","Priority":"normal","State":"active","Mode":"tasks","Tasks":[],"Entries":[]}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"Schema":2}`))
	f.Add([]byte(`not json`))
	f.Fuzz(func(t *testing.T, data []byte) {
		s, err := DecodeSnapshot(bytes.NewReader(data))
		if err != nil {
			return
		}
		if _, err := s.project(); err != nil {
			t.Fatalf("DecodeSnapshot accepted invalid snapshot: %v", err)
		}
	})
}

func FuzzProjectValidate(f *testing.F) {
	f.Add("T1", "T2", "", "T1", 1.0, "normal", "")
	f.Add("T1", "T2", "T2", "T1", 2.5, "high", "2027-06-01")
	f.Add("T1", "T2", "T1", "T2", 0.0, "bad", "not-a-date")
	f.Fuzz(func(t *testing.T, id1, id2, parent2, after1 string, weight float64, prio, due string) {
		p := &Project{
			ID:       "5a47aee5-c014-4188-8d78-dd8df2a79848",
			Name:     "Fuzz",
			State:    "active",
			Priority: "normal",
			Mode:     "tasks",
			Tasks: []*Task{
				{ID: id1, UID: "11111111-1111-4111-8111-111111111111", Title: "A", State: "ready", Priority: prio, Weight: weight, Due: due, After: []string{after1}},
				{ID: id2, UID: "22222222-2222-4222-8222-222222222222", Title: "B", State: "ready", Priority: "normal", Weight: 1, Parent: parent2},
			},
		}
		if err := p.validate(); err != nil {
			return
		}
		// Valid graphs must never panic during rollup, progress, or next selection.
		p.rollup()
		_ = p.progress()
		_ = p.next()
	})
}

func FuzzMerge(f *testing.F) {
	f.Add("A-local", "A-remote", "normal", "high", "ready", "done", "NewL", "NewR", 1.0, 2.0, uint8(0), false, false, false)
	f.Add("A", "A-edit", "urgent", "low", "done", "ready", "", "R2", 1.5, 1.0, uint8(1), true, true, false)
	f.Add("A-del", "A-edit", "normal", "normal", "active", "done", "L2", "L2", 2.0, 3.0, uint8(3), false, true, true)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	mkTask := func(id, uid, title, state, prio string, w float64, del bool, after []string) *Task {
		var comp, deleted *time.Time
		if state == "done" {
			c := now
			comp = &c
		}
		if del {
			d := now
			deleted = &d
		}
		return &Task{ID: id, UID: uid, Title: title, State: state, Priority: prio, Weight: w, Completed: comp, Deleted: deleted, After: after}
	}
	f.Fuzz(func(t *testing.T, titleL, titleR, prioL, prioR, stateL, stateR, newL, newR string, wL, wR float64, flags uint8, takeRemote, depL, depR bool) {
		base := Snapshot{
			Schema: 1, ID: "5a47aee5-c014-4188-8d78-dd8df2a79848", Name: "Demo",
			Priority: "normal", State: "active", Mode: "tasks",
			Tasks: []*Task{
				mkTask("T1", "11111111-1111-4111-8111-111111111111", "A", "ready", "normal", 1, false, nil),
				mkTask("T2", "22222222-2222-4222-8222-222222222222", "B", "ready", "normal", 1, false, nil),
			},
		}
		var afterL, afterR []string
		if depL {
			afterL = []string{"T2"}
		}
		if depR {
			afterR = []string{"T1"}
		}
		local := Snapshot{
			Schema: 1, ID: base.ID, Name: "Demo", Priority: "normal", State: "active", Mode: "tasks",
			Tasks: []*Task{
				mkTask("T1", base.Tasks[0].UID, titleL, stateL, prioL, wL, flags&1 != 0, afterL),
				mkTask("T2", base.Tasks[1].UID, "B", "ready", "normal", 1, flags&2 != 0, nil),
			},
		}
		remote := Snapshot{
			Schema: 1, ID: base.ID, Name: "Demo", Priority: "normal", State: "active", Mode: "tasks",
			Tasks: []*Task{
				mkTask("T1", base.Tasks[0].UID, titleR, stateR, prioR, wR, flags&4 != 0, nil),
				mkTask("T2", base.Tasks[1].UID, "B-r", "ready", "normal", 1, flags&8 != 0, afterR),
			},
		}
		if newL != "" {
			local.Tasks = append(local.Tasks, mkTask("T3", "33333333-3333-4333-8333-333333333333", newL, "ready", "normal", 1, false, nil))
		}
		if newR != "" {
			uid := "44444444-4444-4444-8444-444444444444"
			if flags&16 != 0 {
				uid = "33333333-3333-4333-8333-333333333333"
			}
			remote.Tasks = append(remote.Tasks, mkTask("T3", uid, newR, "ready", "normal", 1, false, nil))
		}
		m := mergePlan{}
		if takeRemote {
			m.take = "remote"
		}
		res, err := m.merge(base, local, remote)
		if err != nil {
			return
		}
		p, err := res.project()
		if err != nil {
			t.Fatalf("merge returned invalid project: %v", err)
		}
		p.rollup()
		for _, tk := range p.Tasks {
			if tk.State == "done" && p.blocked(tk) != "" {
				t.Fatalf("merge left completed task %s blocked", tk.ID)
			}
		}
	})
}
