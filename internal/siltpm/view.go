package siltpm

import (
	"cmp"
	"fmt"
	"github.com/spf13/cobra"
	"slices"
	"strings"
	"time"
)

type summary struct {
	ID, Name, State, Priority string
	Progress                  Progress
	Next                      string
}
type daily struct {
	Projects              []summary
	Today, Attention      []string
	Completed, Milestones int
}

func (a *App) dashboard(all bool) error {
	ps, e := a.projects()
	if e != nil {
		return e
	}
	now := time.Now()
	today := now.Format(time.DateOnly)
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, -(int(now.Weekday())+6)%7)
	d := daily{Projects: []summary{}, Today: []string{}, Attention: []string{}}
	slices.SortStableFunc(ps, func(x, y *Project) int { return cmp.Compare(priority(x.Priority), priority(y.Priority)) })
	for _, p := range ps {
		if !all {
			if err := a.refresh(p); err != nil {
				return err
			}
		}
		for _, t := range p.Tasks {
			if t.Deleted == nil && t.Completed != nil && !t.Completed.Before(start) {
				if len(p.children(t.ID)) == 0 {
					d.Completed++
				}
				if t.Milestone {
					d.Milestones++
				}
			}
		}
		if !all && (p.State == "archived" || p.State == "completed") {
			continue
		}
		s := summary{ID: p.ID, Name: p.Name, State: p.State, Priority: p.Priority, Progress: p.progress()}
		if n := p.next(); n != nil && p.State == "active" {
			s.Next = n.ID + " " + n.Title
		}
		d.Projects = append(d.Projects, s)
		if p.State != "active" {
			continue
		}
		for _, habit := range p.Routines {
			if habit.Kind == "habit" && habit.due(now) && habit.Days[today] == "" {
				d.Today = append(d.Today, today+"  habit  "+p.Name+"  "+habit.ID+"  "+habit.Title)
			}
		}
		if r := p.running(); r != nil {
			label := "running"
			if r.Limit != 0 && !now.Before(r.Start.Add(r.Limit)) {
				label = "finished · siltpm focus stop"
			}
			d.Attention = append(d.Attention, fmt.Sprintf("%s  %s  %s  %s · %s", p.Name, r.Task, r.Kind, r.until(now).Sub(r.Start).Round(time.Second), label))
		}
		if now.Sub(p.Updated) >= 14*24*time.Hour {
			d.Attention = append(d.Attention, p.Name+" · quiet for 14+ days")
		}
		for _, t := range p.Tasks {
			if t.Deleted != nil || t.State == "done" {
				continue
			}
			line := p.Name + "  " + t.ID + "  " + t.Title
			if t.Due != "" && t.Due <= today {
				when := "today"
				if t.Due < today {
					when = "overdue"
				}
				d.Today = append(d.Today, t.Due+"  "+when+"  "+line)
			}
			if b := p.blocked(t); b != "" {
				d.Attention = append(d.Attention, line+" · "+b)
			} else if t.State == "review" || t.State == "failed" {
				d.Attention = append(d.Attention, line+" · "+t.State+" "+t.Reason)
			}
		}
	}
	slices.Sort(d.Today)
	var b strings.Builder
	fmt.Fprintf(&b, "SILT   /   %s\n", now.Format("Mon, 02 Jan 2006"))
	if !all {
		fmt.Fprintln(&b, "\nTODAY")
		if len(d.Today) == 0 {
			fmt.Fprintln(&b, "  Nothing due")
		} else {
			for _, v := range d.Today {
				fmt.Fprintln(&b, "  "+v)
			}
		}
	}
	fmt.Fprintln(&b, "\nPROJECTS")
	if len(d.Projects) == 0 {
		fmt.Fprintln(&b, "  Start with siltpm init or siltpm project create \"Learn Go\"")
	}
	for _, p := range d.Projects {
		bar := "          "
		if p.Progress.Displayed != nil {
			bar = progressBar(*p.Progress.Displayed, 10)
		}
		fmt.Fprintf(&b, "  %-19s %-10s %-9s %s %-15s %s\n", p.Name, p.State, p.Priority, bar, p.Progress.String(), p.Next)
	}
	if !all {
		fmt.Fprintln(&b, "\nNEEDS ATTENTION")
		if len(d.Attention) == 0 {
			fmt.Fprintln(&b, "  All clear")
		}
		for _, v := range d.Attention {
			fmt.Fprintln(&b, "  "+v)
		}
		fmt.Fprintf(&b, "\nTHIS WEEK   %d tasks completed · %d milestones reached\n", d.Completed, d.Milestones)
	}
	return a.out(d, "%s", strings.TrimSpace(b.String()))
}

type row struct {
	*Task
	Status, BlockedBy string
}

func (a *App) show(p *Project, c *cobra.Command, args []string) error {
	if err := a.refresh(p); err != nil {
		return err
	}
	n := p.next()
	if c.Name() == "next" {
		if n == nil {
			return a.out(nil, "No ready tasks")
		}
		return a.out(n, "%s  %s", n.ID, n.Title)
	}
	var b strings.Builder
	var history []string
	rows := []row{}
	fmt.Fprintf(&b, "%s   /   %s   /   %s\n", p.Name, p.State, p.progress())
	tag, _ := c.Flags().GetString("tag")
	state, _ := c.Flags().GetString("state")
	for _, t := range p.Tasks {
		if t.Deleted != nil {
			continue
		}
		if tag != "" && !slices.Contains(t.Tags, tag) || state != "" && state != p.status(t) {
			continue
		}
		if len(args) > 0 && !strings.Contains(strings.ToLower(t.Title+" "+t.ID+" "+strings.Join(t.Tags, " ")), strings.ToLower(args[0])) {
			continue
		}
		reason := p.blocked(t)
		rows = append(rows, row{t, p.status(t), reason})
		extras := []string{}
		if t.Assignee != "" {
			extras = append(extras, "@"+t.Assignee)
		}
		if t.Parent != "" {
			extras = append(extras, "in "+t.Parent)
		}
		if t.Milestone {
			extras = append(extras, "milestone")
		}
		if t.Due != "" {
			extras = append(extras, "due "+t.Due)
		}
		if t.Priority != "normal" {
			extras = append(extras, t.Priority)
		}
		if len(t.Tags) > 0 {
			extras = append(extras, "#"+strings.Join(t.Tags, " #"))
		}
		if reason == "" {
			reason = t.Reason
		}
		if reason != "" {
			extras = append(extras, reason)
		}
		fmt.Fprintf(&b, "  %-5s %-9s %s  %s\n", t.ID, p.status(t), t.Title, strings.Join(extras, " · "))
	}
	var memory []Entry
	if c.Name() == "resume" {
		memory = p.memories("", "", "", false)
		memory = memory[:min(6, len(memory))]
		if len(memory) > 0 {
			fmt.Fprintln(&b, "\nPROJECT MEMORY")
			for _, m := range memory {
				fmt.Fprintln(&b, m.line())
			}
		}
		var e error
		history, e = a.history(p)
		if e != nil {
			return e
		}
		history = history[:min(5, len(history))]
		fmt.Fprintln(&b, "\nRECENT\n"+strings.Join(history, "\n"))
	}
	if n != nil && c.Name() != "search" {
		fmt.Fprintln(&b, "\nNEXT  "+n.ID+"  "+n.Title)
	}
	return a.out(map[string]any{"project": p.Name, "id": p.ID, "revision": p.Revision, "progress": p.progress(), "tasks": rows, "next": n, "recent": history, "memory": memory}, "%s", strings.TrimSpace(b.String()))
}
