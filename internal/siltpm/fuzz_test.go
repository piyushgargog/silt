package siltpm

import (
	"bytes"
	"encoding/json"
	"testing"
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
	base := `{"Schema":1,"ID":"5a47aee5-c014-4188-8d78-dd8df2a79848","Name":"Demo","Priority":"normal","State":"active","Mode":"tasks","Tasks":[{"ID":"T1","UID":"11111111-1111-4111-8111-111111111111","Title":"A","State":"ready","Priority":"normal","Weight":1}],"Entries":[]}`
	f.Add([]byte(base), []byte(base))
	f.Fuzz(func(t *testing.T, localRaw, remoteRaw []byte) {
		var b Snapshot
		_ = json.Unmarshal([]byte(base), &b)
		local, err := DecodeSnapshot(bytes.NewReader(localRaw))
		if err != nil {
			return
		}
		remote, err := DecodeSnapshot(bytes.NewReader(remoteRaw))
		if err != nil {
			return
		}
		m := mergePlan{}
		_, _ = m.merge(b, local, remote)
	})
}
