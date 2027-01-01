package siltpm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"io"
	"os"
	"slices"
	"strings"
)

// Explicitly enumerate portable fields. New local state must opt into sharing.
type Snapshot struct {
	Schema                                int
	ID, Name, State, Priority, Mode, Unit string
	Current, Target, Manual               float64
	Override                              *float64
	Tasks                                 []*Task
	Entries                               []Entry
}

func snapshot(p *Project) (Snapshot, error) {
	s := Snapshot{Schema: 1, ID: p.ID, Name: p.Name, State: p.State, Priority: p.Priority, Mode: p.Mode, Unit: p.Unit, Current: p.Current, Target: p.Target, Manual: p.Manual, Override: p.Override, Tasks: []*Task{}, Entries: []Entry{}}
	for _, t := range p.Tasks {
		copy := *t
		copy.Run = ""
		copy.Lease = nil
		if t.Run != "" && t.State != "done" {
			copy.State = "ready"
			copy.Reason = ""
		}
		s.Tasks = append(s.Tasks, &copy)
	}
	for _, e := range p.Entries {
		if !e.Private && e.Kind != "journal" {
			s.Entries = append(s.Entries, e)
		}
	}
	return s, nil
}
func (s Snapshot) project() (*Project, error) {
	if s.Schema != 1 || uuid.Validate(s.ID) != nil || strings.TrimSpace(s.Name) == "" || len(s.Tasks) > 20000 || !slices.Contains([]string{"active", "planning", "paused", "completed", "archived"}, s.State) {
		return nil, fmt.Errorf("unsupported or invalid snapshot")
	}
	p := &Project{ID: s.ID, Name: s.Name, State: s.State, Priority: s.Priority, Mode: s.Mode, Unit: s.Unit, Current: s.Current, Target: s.Target, Manual: s.Manual, Override: s.Override, Tasks: s.Tasks, Entries: s.Entries}
	seen := map[string]bool{}
	for i, t := range p.Tasks {
		if t == nil || t.Lease != nil || t.ID != fmt.Sprintf("T%d", i+1) || uuid.Validate(t.UID) != nil || seen[t.UID] || t.Run != "" || !slices.Contains([]string{"ready", "active", "group", "done", "blocked", "failed"}, t.State) {
			return nil, fmt.Errorf("invalid task at position %d", i+1)
		}
		seen[t.UID] = true
	}
	for _, t := range p.Tasks {
		if t.Parent != "" && (p.taskRecord(t.Parent) == nil || p.taskRecord(t.Parent).ID != t.Parent) {
			return nil, fmt.Errorf("bad parent for %s", t.ID)
		}
		// Bound nesting in untrusted input before walking the graph.
		for n, u := 0, t; u != nil; u, n = p.taskRecord(u.Parent), n+1 {
			if n > 256 {
				return nil, fmt.Errorf("cyclic or excessive nesting")
			}
		}
	}
	for _, e := range p.Entries {
		if e.Private || e.Kind == "journal" || !slices.Contains(kinds, e.Kind) || uuid.Validate(e.ID) != nil || seen[e.ID] || e.Task != "" && p.taskRecord(e.Task) == nil {
			return nil, fmt.Errorf("invalid or private memory entry")
		}
		seen[e.ID] = true
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	return p, nil
}

const snapshotLimit = 16 << 20

func readSnapshot(path string) (Snapshot, error) {
	var s Snapshot
	info, e := os.Lstat(path)
	if e != nil {
		return s, e
	}
	if !info.Mode().IsRegular() || info.Size() > snapshotLimit {
		return s, fmt.Errorf("use a regular snapshot file up to 16 MiB")
	}
	file, e := os.Open(path)
	if e != nil {
		return s, e
	}
	defer file.Close()
	return DecodeSnapshot(file)
}
func DecodeSnapshot(input io.Reader) (Snapshot, error) {
	var s Snapshot
	data, e := io.ReadAll(io.LimitReader(input, snapshotLimit+1))
	if e != nil || len(data) > snapshotLimit {
		return s, fmt.Errorf("cannot read snapshot")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if e = dec.Decode(&s); e != nil {
		return s, e
	}
	if dec.Decode(new(any)) != io.EOF {
		return s, fmt.Errorf("trailing snapshot data")
	}
	if _, err := s.project(); err != nil {
		return s, err
	}
	return s, nil
}
func (a *App) snapshotCommands(root *cobra.Command) {
	cmd := a.projectCommand(root, "export", "Preview a portable project snapshot", cobra.NoArgs, a.export)
	cmd.Flags().String("out", "", "Write to a new JSON file")
	imp := &cobra.Command{Use: "import FILE", Short: "Preview a snapshot, then import with --yes", Args: cobra.ExactArgs(1), RunE: func(c *cobra.Command, args []string) error {
		s, e := readSnapshot(args[0])
		if e != nil {
			return e
		}
		p, e := s.project()
		if e != nil {
			return e
		}
		ps, e := a.projects()
		if e != nil {
			return e
		}
		for _, other := range ps {
			if other.ID == p.ID {
				local, _ := snapshot(other)
				x, _ := json.Marshal(local)
				y, _ := json.Marshal(s)
				if bytes.Equal(x, y) {
					return a.out(p.ID, "Already imported · %s", p.Name)
				}
				return fail(4, "project %s has different local changes, refusing to replace it", p.Name)
			}
			if strings.EqualFold(other.Name, p.Name) {
				return fail(4, "project name already belongs to another ID")
			}
		}
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return a.out(s, "Preview · %s · %d tasks · %d entries\nUse --yes to import without linking a folder.", p.Name, len(p.Tasks), len(p.Entries))
		}
		if e = a.save(p, "Imported snapshot", nil); e != nil {
			return e
		}
		return a.out(p.ID, "Imported %s · select with --project %q", p.Name, p.Name)
	}}
	imp.Flags().Bool("yes", false, "Import a validated new project")
	root.AddCommand(imp)
}
