package siltpm

import (
	"fmt"
	"github.com/spf13/cobra"
	"slices"
	"strings"
	"time"
)

type Session struct {
	Task, Kind string
	Start, End time.Time
	Limit      time.Duration
}
type Routine struct {
	ID, Title, Kind, Every, Start string
	Days                          map[string]string
	Paused                        bool
}

func (r Routine) due(day time.Time) bool {
	if r.Paused || day.Format(time.DateOnly) < r.Start {
		return false
	}
	start, _ := time.Parse(time.DateOnly, r.Start)
	switch r.Every {
	case "weekly":
		return day.Weekday() == start.Weekday()
	case "weekdays":
		return day.Weekday() != time.Sunday && day.Weekday() != time.Saturday
	}
	return true
}
func (p *Project) routine(id string) *Routine {
	for _, r := range p.Routines {
		if strings.EqualFold(r.ID, id) {
			return r
		}
	}
	return nil
}
func (p *Project) materialize(now time.Time) int {
	day := now.Format(time.DateOnly)
	count := 0
	for _, r := range p.Routines {
		if r.Kind != "repeat" || !r.due(now) || r.Days[day] != "" {
			continue
		}
		t := p.add(r.Title)
		t.Tags = []string{"repeat", r.ID}
		t.Due = day
		r.Days[day] = t.ID
		count++
	}
	return count
}

// Materialize only today's work. Missing a day never creates a backlog.
func (a *App) refresh(p *Project) error {
	if p.State != "active" {
		return nil
	}
	if n := p.materialize(time.Now()); n > 0 {
		return a.save(p, fmt.Sprintf("Scheduled %d recurring tasks", n), nil)
	}
	return nil
}
func (a *App) routineAction(p *Project, c *cobra.Command, args []string) error {
	kind := c.Name()
	now := time.Now()
	day := now.Format(time.DateOnly)
	if len(args) == 0 {
		list := []Routine{}
		lines := []string{}
		for _, r := range p.Routines {
			if r.Kind != kind {
				continue
			}
			list = append(list, *r)
			status := "not due"
			if r.due(now) {
				status = "due"
			}
			if r.Days[day] != "" {
				status = r.Days[day]
			}
			if r.Paused {
				status = "paused"
			}
			lines = append(lines, fmt.Sprintf("%s  %-9s %-9s %s", r.ID, r.Every, status, r.Title))
		}
		if len(lines) == 0 {
			lines = append(lines, "No routines. Try siltpm "+kind+" add \"Read\"")
		}
		return a.out(list, "%s", strings.Join(lines, "\n"))
	}
	if len(args) != 2 {
		return fmt.Errorf("use add TITLE, pause ID, resume ID, or check ID for a habit")
	}
	if args[0] == "add" {
		title := strings.TrimSpace(args[1])
		every, _ := c.Flags().GetString("every")
		if title == "" || !slices.Contains([]string{"daily", "weekly", "weekdays"}, every) {
			return fmt.Errorf("supply a title and daily, weekdays or weekly")
		}
		prefix := "H"
		if kind == "repeat" {
			prefix = "R"
		}
		r := &Routine{ID: fmt.Sprintf("%s%d", prefix, len(p.Routines)+1), Kind: kind, Title: title, Every: every, Start: day, Days: map[string]string{}}
		p.Routines = append(p.Routines, r)
		if p.State == "active" {
			p.materialize(now)
		}
		return a.change(p, r.ID+" · "+title+" · "+every, r)
	}
	r := p.routine(args[1])
	if r == nil || r.Kind != kind {
		return fail(3, "unknown routine")
	}
	switch args[0] {
	case "check":
		if r.Kind != "habit" || !r.due(now) {
			return fail(4, "habit not due")
		}
		if r.Days[day] == "done" {
			return a.out(r, "Already checked today")
		}
		r.Days[day] = "done"
	case "undo":
		if kind != "habit" {
			return fmt.Errorf("use siltpm undo TASK for a repeated task")
		}
		delete(r.Days, day)
	case "pause":
		r.Paused = true
	case "resume":
		r.Paused = false
		if p.State == "active" {
			p.materialize(now)
		}
	default:
		return fmt.Errorf("use add, check, undo, pause or resume")
	}
	return a.change(p, r.ID+" · "+args[0]+" · "+day, r)
}
func (s Session) until(now time.Time) time.Time {
	end := s.End
	if end.IsZero() || end.After(now) {
		end = now
	}
	if s.Limit > 0 && end.After(s.Start.Add(s.Limit)) {
		end = s.Start.Add(s.Limit)
	}
	return end
}
func (p *Project) running() *Session {
	if len(p.Sessions) > 0 && p.Sessions[len(p.Sessions)-1].End.IsZero() {
		return &p.Sessions[len(p.Sessions)-1]
	}
	return nil
}
func (a *App) timer(p *Project, c *cobra.Command, args []string) error {
	now := time.Now()
	r := p.running()
	kind := c.Name()
	if len(args) == 0 || args[0] == "status" {
		if r == nil {
			return a.out(nil, "No active session")
		}
		return a.out(r, "%s · %s · %s", r.Kind, r.Task, r.until(now).Sub(r.Start).Round(time.Second))
	}
	if args[0] == "stop" {
		if r == nil {
			return fail(4, "no active session")
		}
		r.End = r.until(now)
		return a.change(p, fmt.Sprintf("Logged %s · %s", r.Task, r.End.Sub(r.Start).Round(time.Second)), r)
	}
	if args[0] == "start" {
		args = args[1:]
	}
	if len(args) != 1 {
		return fmt.Errorf("supply one task ID")
	}
	t := p.task(args[0])
	if t == nil {
		return fail(3, "unknown task")
	}
	if r != nil {
		return fail(4, "stop the current session first")
	}
	if p.status(t) != "ready" && p.status(t) != "active" {
		return fail(4, "choose an available task")
	}
	limit := time.Duration(0)
	if kind == "focus" {
		limit, _ = c.Flags().GetDuration("for")
		if limit <= 0 || limit > 24*time.Hour {
			return fmt.Errorf("focus duration must be positive and at most one day")
		}
	}
	s := Session{Task: t.ID, Kind: kind, Start: now, Limit: limit}
	p.Sessions = append(p.Sessions, s)
	return a.change(p, "Started "+kind+" · "+t.ID, s)
}

type Stats struct {
	Since                                    string
	Tasks, Milestones, Habits, FocusSessions int
	HumanSeconds                             int64
}

func (p *Project) stats(now time.Time, days int) Stats {
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, 1-days)
	s := Stats{Since: start.Format(time.DateOnly)}
	for _, t := range p.Tasks {
		if t.Deleted == nil && t.Completed != nil && !t.Completed.Before(start) && !t.Completed.After(now) {
			if len(p.children(t.ID)) == 0 {
				s.Tasks++
			}
			if t.Milestone {
				s.Milestones++
			}
		}
	}
	for _, r := range p.Routines {
		if r.Kind == "habit" {
			for d, v := range r.Days {
				if d >= s.Since && d <= now.Format(time.DateOnly) && v == "done" {
					s.Habits++
				}
			}
		}
	}
	for _, r := range p.Sessions {
		end := r.until(now)
		from := r.Start
		if from.Before(start) {
			from = start
		}
		if end.After(from) {
			s.HumanSeconds += int64(end.Sub(from) / time.Second)
			if r.Kind == "focus" {
				s.FocusSessions++
			}
		}
	}
	return s
}
func (a *App) dailyCommands(root *cobra.Command) {
	for _, k := range []string{"habit", "repeat"} {
		cmd := a.projectCommand(root, k+" [ACTION] [TITLE_OR_ID]", "Daily, weekday or weekly "+k+" routines", cobra.MaximumNArgs(2), a.routineAction)
		cmd.Flags().String("every", "daily", "daily, weekly or weekdays")
	}
	a.projectCommand(root, "time [start TASK|stop|status]", "Track time across restarts", cobra.MaximumNArgs(2), a.timer)
	a.projectCommand(root, "focus [TASK|stop|status]", "Start a capped focus timer", cobra.MaximumNArgs(1), a.timer).Flags().Duration("for", 25*time.Minute, "Focus duration")
	a.projectCommand(root, "report", "Summarize task, habit and time history", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		days, _ := c.Flags().GetInt("days")
		if days < 1 || days > 3650 {
			return fmt.Errorf("days must be 1 to 3650")
		}
		s := p.stats(time.Now(), days)
		return a.out(s, "%s · since %s\n%d tasks · %d milestones · %d habit check-ins\n%d focus sessions · %s tracked", p.Name, s.Since, s.Tasks, s.Milestones, s.Habits, s.FocusSessions, time.Duration(s.HumanSeconds)*time.Second)
	}).Flags().Int("days", 7, "Calendar days including today")
}
