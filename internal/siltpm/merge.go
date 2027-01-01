package siltpm

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
)

type Remote struct {
	Server   string
	Revision int64
	Base     Snapshot
	Synced   time.Time
}
type Difference struct {
	Field               string
	Base, Local, Remote any
}
type mergePlan struct {
	take      string
	choices   map[string]string
	conflicts []Difference
}

func (m *mergePlan) choice(field string) string {
	if side := m.choices[field]; side != "" {
		return side
	}
	return m.take
}
func (m *mergePlan) field(key string, base, local, remote any) any {
	if reflect.DeepEqual(local, remote) || reflect.DeepEqual(remote, base) {
		return local
	}
	if reflect.DeepEqual(local, base) {
		return remote
	}
	m.conflicts = append(m.conflicts, Difference{key, base, local, remote})
	if m.choice(key) == "remote" {
		return remote
	}
	return local
}

// Align incoming display aliases by stable UID before merging references.
// Keep the receiver's aliases so local sessions and private notes stay linked.
func align(reference, other Snapshot) Snapshot {
	position := map[string]int{}
	for i, t := range reference.Tasks {
		position[t.UID] = i
	}
	out := other
	out.Tasks = make([]*Task, len(reference.Tasks))
	aliases := map[string]string{}
	for _, t := range other.Tasks {
		i, ok := position[t.UID]
		if !ok {
			i = len(out.Tasks)
			out.Tasks = append(out.Tasks, nil)
		}
		v := *t
		v.ID = fmt.Sprintf("T%d", i+1)
		aliases[t.ID] = v.ID
		out.Tasks[i] = &v
	}
	for _, t := range out.Tasks {
		if t == nil {
			continue
		}
		t.Parent = aliases[t.Parent]
		t.After = slices.Clone(t.After)
		for j, id := range t.After {
			t.After[j] = aliases[id]
		}
	}
	out.Entries = slices.Clone(other.Entries)
	for i := range out.Entries {
		out.Entries[i].Task = aliases[out.Entries[i].Task]
	}
	return out
}
func attributes(v any) map[string]any {
	b, _ := json.Marshal(v)
	var obj map[string]any
	_ = json.Unmarshal(b, &obj)
	return obj
}
func (m *mergePlan) fields(key string, base, local, remote, dest any, skip ...string) error {
	b, l, r := attributes(base), attributes(local), attributes(remote)
	keys := []string{}
	for k := range l {
		keys = append(keys, k)
	}
	for k := range r {
		if _, ok := l[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		if slices.Contains(skip, k) {
			continue
		}
		l[k] = m.field(key+"."+k, b[k], l[k], r[k])
	}
	data, e := json.Marshal(l)
	if e != nil {
		return e
	}
	return json.Unmarshal(data, dest)
}

type taskState struct {
	State, Reason string
	Completed     *time.Time
}

func stateOf(t *Task) taskState { return taskState{t.State, t.Reason, t.Completed} }
func (m *mergePlan) merge(base, local, remote Snapshot) (Snapshot, error) {
	if base.ID != local.ID || local.ID != remote.ID {
		return Snapshot{}, fmt.Errorf("project identity mismatch")
	}
	b, r := align(local, base), align(local, remote)
	var out Snapshot
	err := m.fields("project", base, local, remote, &out, "Tasks", "Entries")
	if err != nil {
		return out, err
	}
	out.Tasks = nil
	for i, rt := range r.Tasks {
		if i >= len(local.Tasks) {
			out.Tasks = append(out.Tasks, rt)
			continue
		}
		lt, bt := local.Tasks[i], b.Tasks[i]
		if bt == nil {
			if rt != nil && !reflect.DeepEqual(lt, rt) {
				return out, fail(4, "new task %s diverged", lt.ID)
			}
			out.Tasks = append(out.Tasks, lt)
			continue
		}
		if rt == nil {
			return out, fail(4, "remote removed %s", lt.ID)
		}
		// Explicit delete-vs-edit conflict when one side tombstoned the task and the other modified it.
		if (lt.Deleted != nil) != (rt.Deleted != nil) && (bt.Deleted == nil) {
			if !reflect.DeepEqual(bt, lt) && !reflect.DeepEqual(bt, rt) {
				m.conflicts = append(m.conflicts, Difference{lt.ID + ".deleted", bt.Deleted, lt.Deleted, rt.Deleted})
				if m.choice(lt.ID+".deleted") == "remote" {
					out.Tasks = append(out.Tasks, rt)
				} else {
					out.Tasks = append(out.Tasks, lt)
				}
				continue
			}
			if rt.Deleted != nil {
				out.Tasks = append(out.Tasks, rt)
			} else {
				out.Tasks = append(out.Tasks, lt)
			}
			continue
		}
		var task Task
		if err = m.fields(lt.ID, bt, lt, rt, &task, "State", "Reason", "Completed"); err != nil {
			return out, err
		}
		st := m.field(lt.ID+".status", stateOf(bt), stateOf(lt), stateOf(rt)).(taskState)
		task.State, task.Reason, task.Completed = st.State, st.Reason, st.Completed
		out.Tasks = append(out.Tasks, &task)
	}
	// Entries are append-only. An existing ID must still name the same record.
	known := map[string]Entry{}
	out.Entries = nil
	for _, entries := range [][]Entry{local.Entries, r.Entries} {
		for _, entry := range entries {
			if prior, ok := known[entry.ID]; ok {
				if prior != entry && !sameEntry(prior, entry) {
					return out, fail(4, "entry %s changed", entry.ID)
				}
				continue
			}
			known[entry.ID] = entry
			out.Entries = append(out.Entries, entry)
		}
	}
	slices.SortFunc(out.Entries, func(x, y Entry) int {
		if n := x.At.Compare(y.At); n != 0 {
			return n
		}
		return strings.Compare(x.ID, y.ID)
	})
	p, e := out.project()
	if e != nil {
		return out, fail(4, "merged graph is invalid: %v", e)
	}
	p.rollup()
	for _, t := range p.Tasks {
		if t.Deleted == nil && t.State == "done" && p.blocked(t) != "" {
			return out, fail(4, "merged result blocks completed task %s", t.ID)
		}
	}
	return out, nil
}
func sameEntry(a, b Entry) bool {
	return a.At.Equal(b.At) && a.ID == b.ID && a.Kind == b.Kind && a.Body == b.Body && a.Next == b.Next && a.Task == b.Task && a.Private == b.Private
}
