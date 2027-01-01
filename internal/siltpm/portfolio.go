package siltpm

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/spf13/cobra"
	"slices"
	"strings"
)

type Dependency struct{ Project, Task string }
type taskNode struct {
	p *Project
	t *Task
}

func indexPortfolio(ps []*Project) map[Dependency]taskNode {
	nodes := map[Dependency]taskNode{}
	for _, p := range ps {
		for _, t := range p.Tasks {
			if t.Deleted == nil {
				nodes[Dependency{p.ID, t.UID}] = taskNode{p, t}
			}
		}
	}
	return nodes
}
func attachDependencies(ps []*Project) {
	var nodes map[Dependency]taskNode
	for _, p := range ps {
		p.external = map[string]string{}
		for _, t := range p.Tasks {
			for _, d := range t.Links {
				if nodes == nil {
					nodes = indexPortfolio(ps)
				}
				n, ok := nodes[d]
				if !ok {
					p.external[t.UID] = "external dependency unavailable " + d.Project
					break
				}
				if n.t.State != "done" {
					p.external[t.UID] = "waiting for " + n.p.Name + "/" + n.t.ID
					break
				}
			}
		}
	}
}

type timeline struct {
	Hours float64
	Path  []string
}
type loadRow struct {
	Person                string
	Hours, Capacity, Over float64
	Tasks                 []string
}
type forecast struct {
	Critical             timeline
	Workload             []loadRow
	Unestimated, Blocked []string
}

func calculatePortfolio(ps []*Project, sprint string, capacity float64) (forecast, error) {
	var result forecast
	nodes := indexPortfolio(ps)
	visiting := map[Dependency]bool{}
	memo := map[Dependency]timeline{}
	var visit func(Dependency) (timeline, error)
	visit = func(id Dependency) (timeline, error) {
		if value, ok := memo[id]; ok {
			return value, nil
		}
		node, ok := nodes[id]
		if !ok {
			return timeline{}, nil
		}
		p, t := node.p, node.t
		if visiting[id] {
			return timeline{}, fail(4, "dependency cycle at %s/%s", p.Name, t.ID)
		}
		visiting[id] = true
		var best timeline
		deps := []Dependency{}
		for _, child := range p.children(t.ID) {
			deps = append(deps, Dependency{p.ID, child.UID})
		}
		for parent := t; parent != nil; parent = p.task(parent.Parent) {
			deps = append(deps, parent.Links...)
			for _, dep := range parent.After {
				if x := p.task(dep); x != nil {
					deps = append(deps, Dependency{p.ID, x.UID})
				}
			}
		}
		for _, d := range deps {
			path, e := visit(d)
			if e != nil {
				return best, e
			}
			if path.Hours > best.Hours {
				best = path
			}
		}
		if t.State != "done" && len(p.children(t.ID)) == 0 {
			best.Path = append(slices.Clone(best.Path), p.Name+"/"+t.ID)
			best.Hours += t.Hours
		}
		delete(visiting, id)
		memo[id] = best
		return best, nil
	}
	loads := map[string]*loadRow{}
	for _, p := range ps {
		for _, t := range p.Tasks {
			if t.Deleted != nil {
				continue
			}
			path, e := visit(Dependency{p.ID, t.UID})
			if e != nil {
				return result, e
			}
			if p.State != "active" || t.State == "done" || len(p.children(t.ID)) != 0 || sprint != "" && t.Sprint != sprint {
				continue
			}
			if path.Hours > result.Critical.Hours {
				result.Critical = path
			}
			key := p.Name + "/" + t.ID
			if t.Hours == 0 {
				result.Unestimated = append(result.Unestimated, key)
			}
			if b := p.blocked(t); b != "" {
				result.Blocked = append(result.Blocked, key+" "+b)
			}
			who := t.Assignee
			if who == "" {
				who = "(unassigned)"
			}
			if loads[who] == nil {
				loads[who] = &loadRow{Person: who, Capacity: capacity}
			}
			l := loads[who]
			l.Hours += t.Hours
			l.Over = max(0, l.Hours-capacity)
			l.Tasks = append(l.Tasks, key)
		}
	}
	for _, l := range loads {
		result.Workload = append(result.Workload, *l)
	}
	slices.SortFunc(result.Workload, func(a, b loadRow) int { return strings.Compare(a.Person, b.Person) })
	return result, nil
}

// Check the combined graph under the same database write lock as the mutation.
func validatePortfolio(tx *sql.Tx) error {
	var exists int
	if e := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM projects WHERE instr(body,'\"Links\":[')>0)").Scan(&exists); e != nil || exists == 0 {
		return e
	}
	rows, e := tx.Query("SELECT body FROM projects")
	if e != nil {
		return e
	}
	defer rows.Close()
	ps := []*Project{}
	for rows.Next() {
		var raw []byte
		var p Project
		if e = rows.Scan(&raw); e != nil {
			return e
		}
		if e = json.Unmarshal(raw, &p); e != nil {
			return e
		}
		ps = append(ps, &p)
	}
	if e = rows.Err(); e != nil {
		return e
	}
	attachDependencies(ps)
	for _, p := range ps {
		for _, t := range p.Tasks {
			if t.Deleted == nil && t.State == "done" && p.blocked(t) != "" {
				return fail(4, "reopen %s/%s before changing its prerequisites", p.Name, t.ID)
			}
		}
	}
	_, e = calculatePortfolio(ps, "", 0)
	return e
}
func (a *App) portfolioCommands(root *cobra.Command) {
	link := a.projectCommand(root, "depends-on TASK PROJECT PREREQUISITE", "Link a task in another registered project by stable ID", cobra.ExactArgs(3), func(p *Project, c *cobra.Command, args []string) error {
		t := p.task(args[0])
		if t == nil {
			return fail(3, "unknown task")
		}
		if t.Run != "" || t.held() || t.State == "done" {
			return fail(4, "choose an available unfinished task")
		}
		scope := *a
		scope.project = args[1]
		q, e := scope.resolve()
		if e != nil {
			return e
		}
		if q.ID == p.ID {
			return fail(4, "use depend for the same project")
		}
		dep := q.taskRecord(args[2])
		remove, _ := c.Flags().GetBool("remove")
		if dep == nil || dep.Deleted != nil && !remove {
			return fail(3, "unknown prerequisite")
		}
		d := Dependency{q.ID, dep.UID}
		if remove {
			t.Links = slices.DeleteFunc(t.Links, func(x Dependency) bool { return x == d })
		} else if !slices.Contains(t.Links, d) {
			t.Links = append(t.Links, d)
		}
		return a.change(p, "Updated external dependencies of "+t.ID, t.Links)
	})
	link.Flags().Bool("remove", false, "Remove the link")
	report := &cobra.Command{Use: "portfolio", Short: "Estimate remaining critical path and workload across active projects", Args: cobra.NoArgs, RunE: func(c *cobra.Command, args []string) error {
		ps, e := a.projects()
		if e != nil {
			return e
		}
		sprint, _ := c.Flags().GetString("sprint")
		hours, _ := c.Flags().GetFloat64("capacity")
		if !valid(hours) || hours <= 0 {
			return fail(2, "positive capacity required")
		}
		r, e := calculatePortfolio(ps, sprint, hours)
		if e != nil {
			return e
		}
		lines := []string{fmt.Sprintf("Critical path %.1fh  %s", r.Critical.Hours, strings.Join(r.Critical.Path, " -> "))}
		for _, l := range r.Workload {
			lines = append(lines, fmt.Sprintf("%s  %.1f/%.1fh  over %.1fh  %s", l.Person, l.Hours, l.Capacity, l.Over, strings.Join(l.Tasks, ", ")))
		}
		if len(r.Unestimated) > 0 {
			lines = append(lines, "Unestimated "+strings.Join(r.Unestimated, ", "))
		}
		lines = append(lines, r.Blocked...)
		return a.out(r, "%s", strings.Join(lines, "\n"))
	}}
	report.Flags().Float64("capacity", 40, "Available hours per person in the selected period")
	report.Flags().String("sprint", "", "Limit workload to a sprint")
	root.AddCommand(report)
	root.AddCommand(&cobra.Command{Use: "inbox PERSON", Short: "Show open assignments and shared mentions across projects", Args: cobra.ExactArgs(1), RunE: func(c *cobra.Command, args []string) error {
		ps, e := a.projects()
		if e != nil {
			return e
		}
		who := strings.TrimPrefix(args[0], "@")
		if who == "" {
			return fail(2, "person required")
		}
		lines := []string{}
		for _, q := range ps {
			if q.State != "active" {
				continue
			}
			for _, t := range q.Tasks {
				if t.Deleted == nil && t.State != "done" && strings.EqualFold(t.Assignee, who) {
					lines = append(lines, q.Name+"/"+t.ID+" "+q.status(t)+" "+t.Title)
				}
			}
			for _, v := range q.Entries {
				if !v.Private && v.Kind == "comment" && slices.Contains(strings.Fields(v.Body), "@"+who) {
					lines = append(lines, q.Name+"/"+v.Task+" "+v.Body)
				}
			}
		}
		return a.out(lines, "%s", strings.Join(lines, "\n"))
	}})
}
