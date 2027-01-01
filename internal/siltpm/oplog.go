package siltpm

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type OpRecord struct {
	Rev     int    `json:"rev"`
	At      string `json:"at"`
	Summary string `json:"summary"`
	Tasks   int    `json:"tasks"`
}

type RevisionDiff struct {
	From    int      `json:"from"`
	To      int      `json:"to"`
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	Changed []string `json:"changed"`
}

func (a *App) loadRevision(projectID string, rev int) (*Project, error) {
	var body []byte
	err := a.db.QueryRow("SELECT body FROM revisions WHERE project=? AND rev=?", projectID, rev).Scan(&body)
	if err != nil {
		return nil, fail(3, "revision r%d not found", rev)
	}
	var p Project
	if err = json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func diffProjects(a, b *Project) RevisionDiff {
	d := RevisionDiff{From: a.Revision, To: b.Revision, Added: []string{}, Removed: []string{}, Changed: []string{}}
	am := make(map[string]*Task, len(a.Tasks))
	bm := make(map[string]*Task, len(b.Tasks))
	for _, t := range a.Tasks {
		am[t.UID] = t
	}
	for _, t := range b.Tasks {
		bm[t.UID] = t
	}
	for _, t := range b.Tasks {
		old, ok := am[t.UID]
		if !ok {
			d.Added = append(d.Added, fmt.Sprintf("+ %s  %s [%s]", t.ID, t.Title, t.State))
			continue
		}
		var parts []string
		if old.Title != t.Title {
			parts = append(parts, fmt.Sprintf("title: %q -> %q", old.Title, t.Title))
		}
		if old.State != t.State {
			parts = append(parts, fmt.Sprintf("state: %s -> %s", old.State, t.State))
		}
		if old.Priority != t.Priority {
			parts = append(parts, fmt.Sprintf("priority: %s -> %s", old.Priority, t.Priority))
		}
		if old.Due != t.Due {
			parts = append(parts, fmt.Sprintf("due: %q -> %q", old.Due, t.Due))
		}
		if old.Assignee != t.Assignee {
			parts = append(parts, fmt.Sprintf("assignee: %q -> %q", old.Assignee, t.Assignee))
		}
		if old.Weight != t.Weight {
			parts = append(parts, fmt.Sprintf("weight: %g -> %g", old.Weight, t.Weight))
		}
		if old.Parent != t.Parent {
			parts = append(parts, fmt.Sprintf("parent: %q -> %q", old.Parent, t.Parent))
		}
		if strings.Join(old.After, ",") != strings.Join(t.After, ",") {
			parts = append(parts, fmt.Sprintf("after: [%s] -> [%s]", strings.Join(old.After, ","), strings.Join(t.After, ",")))
		}
		if len(parts) > 0 {
			d.Changed = append(d.Changed, fmt.Sprintf("~ %s  %s (%s)", t.ID, t.Title, strings.Join(parts, "; ")))
		}
	}
	for _, t := range a.Tasks {
		if _, ok := bm[t.UID]; !ok {
			d.Removed = append(d.Removed, fmt.Sprintf("- %s  %s", t.ID, t.Title))
		}
	}
	return d
}

func (a *App) opsCommands(root *cobra.Command) {
	opsCmd := a.projectCommand(root, "ops", "Inspect the project operation log (jj-style revision history)", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		limit, _ := c.Flags().GetInt("limit")
		if limit < 1 || limit > 500 {
			return fmt.Errorf("limit must be 1 to 500")
		}
		rows, err := a.db.Query("SELECT rev,at,summary,body FROM revisions WHERE project=? ORDER BY rev DESC LIMIT ?", p.ID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		var list []OpRecord
		var lines []string
		for rows.Next() {
			var r OpRecord
			var body []byte
			if err = rows.Scan(&r.Rev, &r.At, &r.Summary, &body); err != nil {
				return err
			}
			var snap Project
			if json.Unmarshal(body, &snap) == nil {
				r.Tasks = len(snap.Tasks)
			}
			list = append(list, r)
			at := r.At
			if ts, perr := time.Parse(time.RFC3339, r.At); perr == nil {
				at = ts.Local().Format("02 Jan 15:04:05")
			}
			lines = append(lines, fmt.Sprintf("r%-4d %s  (%d tasks)  %s", r.Rev, at, r.Tasks, r.Summary))
		}
		if err = rows.Err(); err != nil {
			return err
		}
		if len(lines) == 0 {
			lines = append(lines, "No recorded operations yet")
		}
		return a.out(list, "%s", strings.Join(lines, "\n"))
	})
	opsCmd.Flags().Int("limit", 25, "Maximum revisions to list")

	a.projectCommand(root, "diff REV_FROM [REV_TO]", "Show task changes between two project revisions", cobra.RangeArgs(1, 2), func(p *Project, c *cobra.Command, args []string) error {
		from, err := strconv.Atoi(strings.TrimPrefix(strings.ToLower(args[0]), "r"))
		if err != nil || from < 1 {
			return fmt.Errorf("invalid revision %q", args[0])
		}
		to := p.Revision
		if len(args) == 2 {
			to, err = strconv.Atoi(strings.TrimPrefix(strings.ToLower(args[1]), "r"))
			if err != nil || to < 1 {
				return fmt.Errorf("invalid revision %q", args[1])
			}
		}
		pa, err := a.loadRevision(p.ID, from)
		if err != nil {
			return err
		}
		pb, err := a.loadRevision(p.ID, to)
		if err != nil {
			return err
		}
		d := diffProjects(pa, pb)
		var lines []string
		lines = append(lines, fmt.Sprintf("Diff r%d -> r%d  (+%d / ~%d / -%d)", d.From, d.To, len(d.Added), len(d.Changed), len(d.Removed)))
		lines = append(lines, d.Added...)
		lines = append(lines, d.Changed...)
		lines = append(lines, d.Removed...)
		if len(lines) == 1 {
			lines = append(lines, "No task differences")
		}
		return a.out(d, "%s", strings.Join(lines, "\n"))
	})

	a.projectCommand(root, "rollback [REV]", "Restore project state to an earlier revision (defaults to previous)", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		for _, t := range p.Tasks {
			if t.held() {
				return fail(4, "release active claim on %s before rolling back", t.ID)
			}
		}
		targetRev := p.Revision - 1
		if len(args) == 1 {
			var err error
			targetRev, err = strconv.Atoi(strings.TrimPrefix(strings.ToLower(args[0]), "r"))
			if err != nil || targetRev < 1 {
				return fmt.Errorf("invalid revision %q", args[0])
			}
		}
		if targetRev < 1 || targetRev >= p.Revision {
			return fail(4, "choose a revision between r1 and r%d", max(1, p.Revision-1))
		}
		restored, err := a.loadRevision(p.ID, targetRev)
		if err != nil {
			return err
		}
		// Keep monotonic revision number, current folder link, and remote binding.
		restored.Revision = p.Revision
		restored.Root = p.Root
		restored.Remote = p.Remote
		return a.change(restored, fmt.Sprintf("Rollback to r%d", targetRev), map[string]any{"restored_from": targetRev, "revision": restored.Revision + 1})
	})
}
