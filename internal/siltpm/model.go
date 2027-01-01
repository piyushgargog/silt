package siltpm

import (
	"fmt"
	"github.com/google/uuid"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type Project struct {
	Policy                                      *AgentPolicy `json:",omitempty"`
	external                                    map[string]string
	Remote                                      *Remote             `json:",omitempty"`
	Repos                                       map[string]string   `json:",omitempty"`
	Commands                                    map[string]Shortcut `json:",omitempty"`
	Sessions                                    []Session           `json:",omitempty"`
	Routines                                    []*Routine          `json:",omitempty"`
	Entries                                     []Entry             `json:",omitempty"`
	Sprints                                     []Sprint            `json:",omitempty"`
	FieldDefs                                   []FieldDef          `json:",omitempty"`
	Workflow                                    []string            `json:",omitempty"`
	Automations                                 []Automation        `json:",omitempty"`
	Notifications                               []Notification      `json:",omitempty"`
	Docs                                        []DocPage           `json:",omitempty"`
	SavedViews                                  []SavedView         `json:",omitempty"`
	Rates                                       map[string]float64  `json:",omitempty"`
	ID, Name, Root, State, Priority, Mode, Unit string
	Current, Target, Manual                     float64
	Override                                    *float64
	Tasks                                       []*Task
	Revision                                    int
	Updated                                     time.Time
	byID                                        map[string]*Task
	byParent                                    map[string][]*Task
}
type Task struct {
	Sprint                                                           string            `json:",omitempty"`
	Status                                                           string            `json:",omitempty"`
	Hours                                                            float64           `json:",omitempty"`
	SLAHours                                                         float64           `json:",omitempty"`
	Fields                                                           map[string]string `json:",omitempty"`
	Attachments                                                      []Attachment      `json:",omitempty"`
	Links                                                            []Dependency      `json:",omitempty"`
	Assignee                                                         string            `json:",omitempty"`
	Lease                                                            *Claim            `json:",omitempty"`
	ID, UID, Title, State, Priority, Due, Parent, Reason, Check, Run string
	Weight                                                           float64
	Milestone                                                        bool
	After, Tags                                                      []string
	Completed                                                        *time.Time
	Deleted                                                          *time.Time `json:",omitempty"`
}

// Indexes live for one CLI invocation and are never persisted.
func (p *Project) index() {
	if p.byID != nil {
		return
	}
	p.byID = make(map[string]*Task, len(p.Tasks)*2)
	p.byParent = make(map[string][]*Task)
	for _, t := range p.Tasks {
		p.byID[t.ID] = t
		p.byID[t.UID] = t
		p.byParent[t.Parent] = append(p.byParent[t.Parent], t)
	}
}
func (p *Project) task(id string) *Task {
	t := p.taskRecord(id)
	if t != nil && t.Deleted != nil {
		return nil
	}
	return t
}

// Historical entries and portable snapshots can still reference tombstones.
func (p *Project) taskRecord(id string) *Task {
	if id == "" {
		return nil
	}
	p.index()
	if id[0] == 't' {
		id = strings.ToUpper(id)
	}
	return p.byID[id]
}
func (p *Project) children(id string) []*Task {
	p.index()
	var active []*Task
	for _, t := range p.byParent[id] {
		if t.Deleted == nil {
			active = append(active, t)
		}
	}
	return active
}
func (p *Project) add(title string) *Task {
	t := &Task{ID: fmt.Sprintf("T%d", len(p.Tasks)+1), UID: uuid.NewString(), Title: strings.TrimSpace(title), State: "ready", Weight: 1, Priority: "normal"}
	p.Tasks = append(p.Tasks, t)
	p.byID = nil
	return t
}
func priority(s string) int    { return slices.Index([]string{"high", "normal", "low"}, s) }
func valid(value float64) bool { return !math.IsNaN(value) && !math.IsInf(value, 0) }
func (p *Project) validate() error {
	p.byID = nil
	p.index()
	if p.Name == "" || priority(p.Priority) < 0 {
		return fmt.Errorf("name required and priority must be high, normal or low")
	}
	if !slices.Contains([]string{"tasks", "milestones", "numeric", "manual"}, p.Mode) {
		return fmt.Errorf("unknown progress mode")
	}
	if !valid(p.Current) || !valid(p.Target) || p.Current < 0 || p.Target < 0 || (p.Mode == "numeric" && p.Target <= 0) {
		return fmt.Errorf("numeric goals require current >= 0 and target > 0")
	}
	if !valid(p.Manual) || p.Manual < 0 || p.Manual > 100 || p.Override != nil && (!valid(*p.Override) || *p.Override < 0 || *p.Override > 100) {
		return fmt.Errorf("percent must be between 0 and 100")
	}
	// A parent depends on all its children. A child also inherits the
	// prerequisites of every ancestor, so validate the combined graph.
	visiting := map[string]int{}
	var visit func(*Task) error
	visit = func(t *Task) error {
		if visiting[t.ID] == 1 {
			return fmt.Errorf("dependency or nesting cycle at %s", t.ID)
		}
		if visiting[t.ID] == 2 {
			return nil
		}
		visiting[t.ID] = 1
		for _, c := range p.children(t.ID) {
			if err := visit(c); err != nil {
				return err
			}
		}
		for a, n := t, 0; a != nil; a, n = p.task(a.Parent), n+1 {
			if n > len(p.Tasks) {
				return fmt.Errorf("parent cycle")
			}
			for _, id := range a.After {
				d := p.task(id)
				if d == nil {
					return fmt.Errorf("unknown prerequisite %s", id)
				}
				if err := visit(d); err != nil {
					return err
				}
			}
		}
		visiting[t.ID] = 2
		return nil
	}
	for _, t := range p.Tasks {
		if t.Deleted != nil {
			continue
		}
		if !valid(t.Hours) || t.Hours < 0 || len(t.Sprint) > 120 {
			return fmt.Errorf("invalid estimate or sprint")
		}
		if utf8.RuneCountInString(t.Title) > 256 {
			return fmt.Errorf("task title exceeds 256 characters")
		}
		for _, ref := range t.Links {
			if uuid.Validate(ref.Project) != nil || uuid.Validate(ref.Task) != nil || ref.Project == p.ID {
				return fmt.Errorf("invalid external dependency")
			}
		}
		if t.Parent != "" && p.task(t.Parent) == nil {
			return fmt.Errorf("unknown parent %s", t.Parent)
		}
		if strings.HasPrefix(t.Check, "regex:") {
			pattern := strings.TrimPrefix(t.Check, "regex:")
			if _, err := regexp.Compile(pattern); err != nil || pattern == "" {
				return fmt.Errorf("invalid regex check on %s", t.ID)
			}
		}
		if t.Title == "" || !valid(t.Weight) || t.Weight <= 0 || t.Weight > 1e9 || priority(t.Priority) < 0 {
			return fmt.Errorf("%s needs a title, positive weight (max 1e9) and high/normal/low priority", t.ID)
		}
		if t.Due != "" {
			if _, err := time.Parse(time.DateOnly, t.Due); err != nil {
				return fmt.Errorf("use YYYY-MM-DD for due dates")
			}
		}
		if err := visit(t); err != nil {
			return err
		}
	}
	return nil
}
func (p *Project) blocked(t *Task) string {
	for a := t; a != nil; a = p.task(a.Parent) {
		if reason := p.external[a.UID]; reason != "" {
			return reason
		}
		if a.State == "blocked" {
			return a.Reason
		}
		for _, id := range a.After {
			if dep := p.task(id); dep == nil || dep.State != "done" {
				return "waiting for " + id
			}
		}
	}
	return ""
}
func (p *Project) status(t *Task) string {
	if t.held() {
		return "claimed"
	}
	if t.State != "done" && p.blocked(t) != "" {
		return "blocked"
	}
	return t.State
}

// Derived parents have no independent completion credit.
func (p *Project) rollup() {
	var walk func(*Task)
	walk = func(t *Task) {
		cs := p.children(t.ID)
		if len(cs) == 0 {
			if t.State == "group" {
				t.State = "ready"
			}
			return
		}
		complete := true
		for _, c := range cs {
			walk(c)
			complete = complete && c.State == "done"
		}
		if complete && t.State != "blocked" {
			if t.State != "done" {
				now := time.Now()
				t.Completed = &now
			}
			t.State = "done"
		} else {
			t.Completed = nil
			if t.State != "blocked" {
				t.State = "group"
			}
		}
	}
	for _, t := range p.children("") {
		walk(t)
	}
}

type Progress struct {
	Mode                  string
	Calculated, Displayed *float64
	Overridden            bool
	Current, Target       float64
	Unit                  string
}

func (p *Project) progress() Progress {
	var avg func([]*Task) float64
	avg = func(ts []*Task) float64 {
		var total, earned float64
		for _, t := range ts {
			total += t.Weight
			if cs := p.children(t.ID); len(cs) > 0 {
				earned += t.Weight * avg(cs)
			} else if t.State == "done" {
				earned += t.Weight
			}
		}
		if total == 0 {
			return 0
		}
		return earned / total
	}
	x := Progress{Mode: p.Mode, Current: p.Current, Target: p.Target, Unit: p.Unit}
	var n float64
	defined := true
	switch p.Mode {
	case "numeric":
		n = math.Min(100, p.Current/p.Target*100)
	case "manual":
		n = p.Manual
	case "milestones":
		var count, done int
		for _, t := range p.Tasks {
			if t.Deleted != nil {
				continue
			}
			if t.Milestone {
				count++
				if t.State == "done" {
					done++
				}
			}
		}
		defined = count > 0
		if defined {
			n = 100 * float64(done) / float64(count)
		}
	default:
		live := 0
		for _, t := range p.Tasks {
			if t.Deleted == nil {
				live++
			}
		}
		defined = live > 0
		n = avg(p.children("")) * 100
	}
	if defined {
		x.Calculated = &n
		x.Displayed = &n
	}
	if p.Override != nil {
		x.Displayed = p.Override
		x.Overridden = true
	}
	return x
}
func percent(n *float64) string {
	if n == nil {
		return "—"
	}
	return strconv.FormatFloat(math.Round(*n*10)/10, 'f', -1, 64) + "%"
}
func (x Progress) String() string {
	if x.Overridden {
		return percent(x.Displayed) + " override (calculated " + percent(x.Calculated) + ")"
	}
	if x.Displayed == nil {
		return "No " + x.Mode + " yet"
	}
	if x.Mode == "numeric" {
		return fmt.Sprintf("%s (%g/%g %s)", percent(x.Displayed), x.Current, x.Target, x.Unit)
	}
	return percent(x.Displayed)
}
func (p *Project) next() *Task {
	if p.State != "" && p.State != "active" {
		return nil
	}
	var out *Task
	key := func(t *Task) string {
		due := t.Due
		if due == "" {
			due = "9999-12-31"
		}
		return fmt.Sprintf("%t%s%d", t.State != "active", due, priority(t.Priority))
	}
	for _, t := range p.Tasks {
		if t.Deleted != nil {
			continue
		}
		if t.Run == "" && slices.Contains([]string{"ready", "active", "failed"}, p.status(t)) && (out == nil || key(t) < key(out)) {
			out = t
		}
	}
	return out
}
