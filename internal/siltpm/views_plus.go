package siltpm

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type UrgencyItem struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Status   string   `json:"status"`
	Score    float64  `json:"score"`
	Reasons  []string `json:"reasons"`
	Priority string   `json:"priority"`
	Due      string   `json:"due,omitempty"`
}

func progressBar(pct float64, width int) string {
	if width <= 0 {
		width = 10
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	filled := int(math.Round((pct / 100.0) * float64(width)))
	return strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
}

// urgency computes a Taskwarrior-inspired urgency score for actionable tasks.
func (p *Project) urgency(t *Task, now time.Time) (float64, []string) {
	score := 0.0
	var reasons []string
	today := now.Format(time.DateOnly)

	switch t.Priority {
	case "high":
		score += 4
		reasons = append(reasons, "high")
	case "low":
		score -= 1
		reasons = append(reasons, "low")
	}
	if t.State == "active" {
		score += 3
		reasons = append(reasons, "active")
	}
	if t.State == "failed" {
		score += 3.5
		reasons = append(reasons, "failed-check")
	}
	if t.Milestone {
		score += 2
		reasons = append(reasons, "milestone")
	}
	if t.Due != "" {
		if t.Due < today {
			score += 6
			reasons = append(reasons, "overdue")
		} else if t.Due == today {
			score += 5
			reasons = append(reasons, "due-today")
		} else if dueTime, err := time.Parse(time.DateOnly, t.Due); err == nil {
			days := int(dueTime.Sub(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())).Hours() / 24)
			if days <= 3 {
				score += 3
				reasons = append(reasons, fmt.Sprintf("due-in-%dd", days))
			} else if days <= 7 {
				score += 1.5
				reasons = append(reasons, fmt.Sprintf("due-in-%dd", days))
			}
		}
	}
	blocking := 0
	for _, other := range p.Tasks {
		if other.Deleted == nil && other.State != "done" && slices.Contains(other.After, t.ID) {
			blocking++
		}
	}
	if blocking > 0 {
		score += float64(min(blocking, 4)) * 2.5
		reasons = append(reasons, fmt.Sprintf("unblocks-%d", blocking))
	}
	return math.Round(score*10) / 10, reasons
}

func (p *Project) readyItems(now time.Time, tag string) []UrgencyItem {
	if p.State != "" && p.State != "active" {
		return nil
	}
	var items []UrgencyItem
	for _, t := range p.Tasks {
		if t.Deleted != nil || t.Run != "" || len(p.children(t.ID)) > 0 {
			continue
		}
		if tag != "" && !slices.Contains(t.Tags, tag) {
			continue
		}
		st := p.status(t)
		if !slices.Contains([]string{"ready", "active", "failed"}, st) {
			continue
		}
		score, reasons := p.urgency(t, now)
		items = append(items, UrgencyItem{
			ID: t.ID, Title: t.Title, Status: st, Score: score, Reasons: reasons, Priority: t.Priority, Due: t.Due,
		})
	}
	slices.SortStableFunc(items, func(x, y UrgencyItem) int {
		if c := cmp.Compare(y.Score, x.Score); c != 0 {
			return c
		}
		return cmp.Compare(x.ID, y.ID)
	})
	return items
}

func (a *App) plusViewCommands(root *cobra.Command) {
	readyCmd := a.projectCommand(root, "ready", "List unblocked, actionable tasks ranked by urgency", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		if err := a.refresh(p); err != nil {
			return err
		}
		tag, _ := c.Flags().GetString("tag")
		items := p.readyItems(time.Now(), tag)
		if len(items) == 0 {
			return a.out([]UrgencyItem{}, "No ready tasks")
		}
		var lines []string
		for _, it := range items {
			why := ""
			if len(it.Reasons) > 0 {
				why = "  (" + strings.Join(it.Reasons, ", ") + ")"
			}
			lines = append(lines, fmt.Sprintf("%-5s %5.1f  %-8s %s%s", it.ID, it.Score, it.Status, it.Title, why))
		}
		return a.out(items, "%s", strings.Join(lines, "\n"))
	})
	readyCmd.Flags().String("tag", "", "Only matching tag")

	boardCmd := a.projectCommand(root, "board", "Show tasks grouped into Kanban columns", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		if err := a.refresh(p); err != nil {
			return err
		}
		tag, _ := c.Flags().GetString("tag")
		cols := map[string][]string{"READY": {}, "ACTIVE": {}, "REVIEW": {}, "BLOCKED": {}, "DONE": {}}
		order := []string{"READY", "ACTIVE", "REVIEW", "BLOCKED", "DONE"}
		for _, t := range p.Tasks {
			if t.Deleted != nil || len(p.children(t.ID)) > 0 {
				continue
			}
			if tag != "" && !slices.Contains(t.Tags, tag) {
				continue
			}
			st := p.status(t)
			label := fmt.Sprintf("%s %s", t.ID, t.Title)
			if t.Assignee != "" {
				label += " @" + t.Assignee
			}
			switch st {
			case "active", "running", "claimed":
				cols["ACTIVE"] = append(cols["ACTIVE"], label)
			case "review", "failed":
				cols["REVIEW"] = append(cols["REVIEW"], label)
			case "blocked":
				cols["BLOCKED"] = append(cols["BLOCKED"], label)
			case "done":
				cols["DONE"] = append(cols["DONE"], label)
			default:
				cols["READY"] = append(cols["READY"], label)
			}
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s  ·  %s\n", p.Name, p.progress())
		for _, col := range order {
			items := cols[col]
			fmt.Fprintf(&b, "\n%s (%d)\n", col, len(items))
			if len(items) == 0 {
				fmt.Fprintln(&b, "  —")
				continue
			}
			for _, it := range items {
				fmt.Fprintln(&b, "  "+it)
			}
		}
		return a.out(cols, "%s", strings.TrimSpace(b.String()))
	})
	boardCmd.Flags().String("tag", "", "Only matching tag")

	a.projectCommand(root, "graph", "Render the task dependency and hierarchy tree", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		if len(p.Tasks) == 0 {
			return a.out([]string{}, "No tasks yet")
		}
		var lines []string
		downstream := map[string][]string{}
		for _, t := range p.Tasks {
			if t.Deleted != nil {
				continue
			}
			for _, dep := range t.After {
				downstream[dep] = append(downstream[dep], t.ID)
			}
		}
		var render func(t *Task, prefix string)
		render = func(t *Task, prefix string) {
			st := p.status(t)
			extra := ""
			if len(t.After) > 0 {
				extra += "  <- " + strings.Join(t.After, ",")
			}
			if ds := downstream[t.ID]; len(ds) > 0 {
				extra += "  -> " + strings.Join(ds, ",")
			}
			lines = append(lines, fmt.Sprintf("%s%s [%s] %s%s", prefix, t.ID, st, t.Title, extra))
			for _, ch := range p.children(t.ID) {
				render(ch, prefix+"  ├─ ")
			}
		}
		for _, t := range p.children("") {
			render(t, "")
		}
		return a.out(lines, "%s", strings.Join(lines, "\n"))
	})

	chartCmd := a.projectCommand(root, "chart", "Show daily completion bar chart and remaining work", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		days, _ := c.Flags().GetInt("days")
		if days < 1 || days > 90 {
			return fmt.Errorf("days must be 1 to 90")
		}
		now := time.Now()
		counts := map[string]int{}
		remaining := 0
		for _, t := range p.Tasks {
			if t.Deleted != nil || len(p.children(t.ID)) > 0 {
				continue
			}
			if t.State == "done" && t.Completed != nil {
				counts[t.Completed.Local().Format(time.DateOnly)]++
			} else if t.State != "done" {
				remaining++
			}
		}
		type dayBar struct {
			Date  string `json:"date"`
			Count int    `json:"count"`
		}
		var bars []dayBar
		maxCount := 1
		total := 0
		start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, 1-days)
		for i := range days {
			key := start.AddDate(0, 0, i).Format(time.DateOnly)
			n := counts[key]
			total += n
			if n > maxCount {
				maxCount = n
			}
			bars = append(bars, dayBar{Date: key, Count: n})
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s  ·  last %d days  ·  %d completed  ·  %d remaining\n", p.Name, days, total, remaining)
		for _, bar := range bars {
			width := int(math.Round(float64(bar.Count) / float64(maxCount) * 20))
			fmt.Fprintf(&b, "%s  %-20s %d\n", bar.Date[5:], strings.Repeat("█", width), bar.Count)
		}
		return a.out(map[string]any{"days": bars, "total": total, "remaining": remaining}, "%s", strings.TrimSpace(b.String()))
	})
	chartCmd.Flags().Int("days", 14, "Calendar days to chart (1-90)")
}
