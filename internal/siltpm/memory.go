package siltpm

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

type Entry struct {
	ID, Kind, Task, Body, Next string
	At                         time.Time
	Private                    bool `json:",omitempty"`
}

var kinds = []string{"goal", "note", "decide", "resource", "checkpoint", "handoff", "journal", "release", "comment"}

func (p *Project) record(kind, id, body, next string, private bool) (Entry, error) {
	body = strings.TrimSpace(body)
	if body == "" || len(body)+len(next) > 16384 {
		return Entry{}, fmt.Errorf("supply 1 to 16384 bytes of text")
	}
	if id != "" {
		t := p.task(id)
		if t == nil {
			return Entry{}, fail(3, "task not found")
		}
		id = t.ID
	}
	e := Entry{ID: uuid.NewString(), Kind: kind, Task: id, Body: body, Next: next, Private: private || kind == "journal", At: time.Now()}
	p.Entries = append(p.Entries, e)
	return e, nil
}
func (e Entry) line() string {
	label := e.Kind
	if e.Private {
		label += " (private)"
	}
	if e.Task != "" {
		label += " " + e.Task
	}
	s := fmt.Sprintf("%s  %-14s %s", e.At.Local().Format("02 Jan 15:04"), label, e.Body)
	if e.Next != "" {
		s += "\n                Next: " + e.Next
	}
	return s
}
func (p *Project) memories(task, kind, q string, private bool) []Entry {
	list := []Entry{}
	for i := len(p.Entries) - 1; i >= 0; i-- {
		e := p.Entries[i]
		if e.Private && !private || kind != "" && kind != e.Kind || task != "" && e.Task != "" && task != e.Task {
			continue
		}
		if strings.Contains(strings.ToLower(e.Body+" "+e.Next+" "+e.Kind+" "+e.Task), strings.ToLower(q)) {
			list = append(list, e)
		}
	}
	return list
}
func (a *App) memory(p *Project, c *cobra.Command, args []string) error {
	f := c.Flags()
	task, _ := f.GetString("task")
	private, _ := f.GetBool("private")
	if task != "" {
		t := p.task(task)
		if t == nil {
			return fail(3, "unknown task %s", task)
		}
		task = t.ID
	}
	kind := c.Name()
	if kind != "recall" && len(args) > 0 {
		next, _ := f.GetString("next")
		e, err := p.record(kind, task, args[0], next, private)
		if err != nil {
			return err
		}
		// Event summaries may be shared. Never copy private entry bodies there.
		if err = a.save(p, "Recorded "+kind+" "+task, nil); err != nil {
			return err
		}
		return a.out(e, "%s", e.line())
	}
	q := ""
	if kind == "recall" {
		kind, _ = f.GetString("kind")
		if len(args) > 0 {
			q = args[0]
		}
	}
	list := p.memories(task, kind, q, private || kind == "journal")
	limit, _ := f.GetInt("limit")
	if limit < 1 {
		return fmt.Errorf("limit must be positive")
	}
	list = list[:min(limit, len(list))]
	lines := []string{}
	for _, e := range list {
		lines = append(lines, e.line())
	}
	if len(lines) == 0 {
		lines = append(lines, "No matching entries")
	}
	return a.out(list, "%s", strings.Join(lines, "\n"))
}

// The budget is an estimate of four encoded bytes per token. Preserve
// required facts or return an explicit error instead of truncating checks.
type Brief struct {
	Project, ProjectID string
	Revision           int
	Progress           Progress
	Task               *row `json:",omitempty"`
	Prerequisites      []string
	Memory             []Entry
	Omitted            int
}

func (p *Project) brief(id string, budget int) (Brief, error) {
	b := Brief{Project: p.Name, ProjectID: p.ID, Revision: p.Revision, Progress: p.progress(), Memory: []Entry{}, Prerequisites: []string{}}
	if budget < 1 || budget > 65536 {
		return b, fmt.Errorf("budget must be 1–65536")
	}
	t := p.next()
	if id != "" {
		t = p.task(id)
		if t == nil {
			return b, fail(3, "unknown task")
		}
	}
	if t != nil {
		id = t.ID
		b.Task = &row{t, p.status(t), p.blocked(t)}
		for parent := t; parent != nil; parent = p.task(parent.Parent) {
			for _, dep := range parent.After {
				d := p.task(dep)
				b.Prerequisites = append(b.Prerequisites, d.ID+" "+p.status(d)+" "+d.Title)
			}
		}
	}
	entries := p.memories(id, "", "", false)
	rank := func(e Entry) int {
		switch e.Kind {
		case "handoff", "checkpoint":
			return 0
		case "goal", "decide":
			return 1
		}
		return 2
	}
	// Surface the freshest record of each key kind before older chatter.
	slices.SortStableFunc(entries, func(x, y Entry) int { return rank(x) - rank(y) })
	seen := map[string]bool{}
	ordered := make([]Entry, 0, len(entries))
	for _, e := range entries {
		if !seen[e.Kind] {
			seen[e.Kind] = true
			ordered = append(ordered, e)
		}
	}
	for _, e := range entries {
		if seen[e.Kind] {
			seen[e.Kind] = false
			continue
		}
		ordered = append(ordered, e)
	}
	b.Omitted = len(ordered)
	data, _ := json.Marshal(b)
	space := 4*budget - len(data)
	if space < 0 {
		return b, fmt.Errorf("required facts exceed budget, increase --budget")
	}
	for _, e := range ordered {
		data, _ = json.Marshal(e)
		if len(data)+1 <= space {
			space -= len(data) + 1
			b.Memory = append(b.Memory, e)
			b.Omitted--
		}
	}
	return b, nil
}
func (a *App) contextView(p *Project, c *cobra.Command, args []string) error {
	id := ""
	if len(args) > 0 {
		id = args[0]
	}
	budget, _ := c.Flags().GetInt("budget")
	b, e := p.brief(id, budget)
	if e != nil {
		return e
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%s · %s\n", b.Project, b.Progress)
	if t := b.Task; t != nil {
		fmt.Fprintf(&out, "%s  %s  [%s]\n", t.ID, t.Title, t.Status)
		for _, x := range []string{t.BlockedBy, t.Reason} {
			if x != "" {
				fmt.Fprintln(&out, x)
			}
		}
		if t.Check != "" {
			fmt.Fprintln(&out, "Required:", t.Check)
		}
	}
	for _, x := range b.Prerequisites {
		fmt.Fprintln(&out, "Needs:", x)
	}
	for _, x := range b.Memory {
		fmt.Fprintln(&out, x.line())
	}
	if b.Omitted > 0 {
		fmt.Fprintf(&out, "+ %d more · siltpm recall\n", b.Omitted)
	}
	return a.out(b, "%s", strings.TrimSpace(out.String()))
}
func (a *App) projectCommand(root *cobra.Command, use, help string, check cobra.PositionalArgs, fn func(*Project, *cobra.Command, []string) error) *cobra.Command {
	cmd := &cobra.Command{Use: use, Short: help, Args: check, RunE: func(c *cobra.Command, args []string) error {
		p, e := a.resolve()
		if e != nil {
			return e
		}
		return fn(p, c, args)
	}}
	root.AddCommand(cmd)
	return cmd
}
func (a *App) memoryCommands(root *cobra.Command) {
	for _, kind := range append(slices.Clone(kinds), "recall") {
		use := kind + " [TEXT]"
		help := "Record or list " + kind + " entries"
		if kind == "recall" {
			use = "recall [QUERY]"
			help = "Search project memory"
		}
		cmd := a.projectCommand(root, use, help, cobra.MaximumNArgs(1), a.memory)
		if kind == "release" {
			a.releaseCommands(root, cmd)
		}
		f := cmd.Flags()
		f.String("task", "", "Filter or link to a task")
		f.Bool("private", false, "Keep local or include private records when listing")
		f.Int("limit", 20, "Maximum entries to show")
		if kind == "recall" {
			f.String("kind", "", "Entry type")
		} else {
			f.String("next", "", "Next action")
		}
	}
	a.projectCommand(root, "context [TASK]", "Compact project and task brief for an agent", cobra.MaximumNArgs(1), a.contextView).Flags().Int("budget", 1500, "Estimated tokens, four bytes each")
}
