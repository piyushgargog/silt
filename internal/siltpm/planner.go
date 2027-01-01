package siltpm

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type PlannedTask struct {
	Title     string   `json:"title"`
	Priority  string   `json:"priority,omitempty"`
	Weight    float64  `json:"weight,omitempty"`
	Milestone bool     `json:"milestone,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	Check     string   `json:"check,omitempty"`
	After     []int    `json:"after,omitempty"` // 1-based indices into the returned plan
}

// countTaskAttempts counts how many runs have been recorded for a task.
func (a *App) countTaskAttempts(projectID, taskID string) (int, error) {
	var n int
	err := a.db.QueryRow("SELECT count(*) FROM runs WHERE project=? AND task=?", projectID, taskID).Scan(&n)
	return n, err
}

func (a *App) enforceAttemptBudget(projectID, taskID string, maxAttempts int) error {
	if maxAttempts <= 0 {
		return nil
	}
	used, err := a.countTaskAttempts(projectID, taskID)
	if err != nil {
		return err
	}
	if used >= maxAttempts {
		return fail(5, "attempt budget exhausted for %s (%d/%d runs used)", taskID, used, maxAttempts)
	}
	return nil
}

func parsePlanJSON(raw string) ([]PlannedTask, error) {
	text := strings.TrimSpace(raw)
	// Tolerate markdown code fences if a provider wraps its JSON response.
	if strings.HasPrefix(text, "```") {
		if idx := strings.Index(text, "\n"); idx >= 0 {
			text = text[idx+1:]
		}
		if idx := strings.LastIndex(text, "```"); idx >= 0 {
			text = text[:idx]
		}
		text = strings.TrimSpace(text)
	}
	var wrapper struct {
		Tasks []PlannedTask `json:"tasks"`
	}
	var tasks []PlannedTask
	if err := json.Unmarshal([]byte(text), &wrapper); err == nil && len(wrapper.Tasks) > 0 {
		tasks = wrapper.Tasks
	} else if err := json.Unmarshal([]byte(text), &tasks); err != nil {
		return nil, fail(7, "planner returned invalid JSON task array: %v", err)
	}
	if len(tasks) == 0 || len(tasks) > 32 {
		return nil, fail(7, "planner must return between 1 and 32 tasks")
	}
	for i := range tasks {
		t := &tasks[i]
		t.Title = strings.TrimSpace(t.Title)
		if t.Title == "" {
			return nil, fail(7, "planned task %d has empty title", i+1)
		}
		if t.Priority == "" {
			t.Priority = "normal"
		}
		if priority(t.Priority) < 0 {
			return nil, fail(7, "planned task %d has invalid priority %q", i+1, t.Priority)
		}
		if t.Weight == 0 {
			t.Weight = 1
		}
		if !valid(t.Weight) || t.Weight <= 0 || t.Weight > 1e9 {
			return nil, fail(7, "planned task %d has invalid weight %v", i+1, t.Weight)
		}
		if strings.HasPrefix(t.Check, "regex:") {
			pat := strings.TrimPrefix(t.Check, "regex:")
			if pat == "" {
				return nil, fail(7, "planned task %d has empty regex check", i+1)
			}
			if _, err := regexp.Compile(pat); err != nil {
				return nil, fail(7, "planned task %d has invalid regex check", i+1)
			}
		}
		for _, dep := range t.After {
			if dep < 1 || dep >= i+1 {
				return nil, fail(7, "planned task %d has invalid or forward/cyclic dependency index %d", i+1, dep)
			}
		}
	}
	return tasks, nil
}

func (a *App) plannerCommands(root *cobra.Command) {
	cmd := a.projectCommand(root, "plan-ai OBJECTIVE", "Convert an objective into a validated task plan (preview unless --apply)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		objective := strings.TrimSpace(args[0])
		if objective == "" {
			return fmt.Errorf("objective required")
		}
		agentName, _ := c.Flags().GetString("agent")
		limit, _ := c.Flags().GetDuration("timeout")
		if limit <= 0 || limit > 15*time.Minute {
			return fmt.Errorf("use a timeout up to 15m")
		}
		provider, err := pickAgent(agentName)
		if err != nil {
			return err
		}
		instruction := fmt.Sprintf(`Break the following project objective into 3 to 12 concrete, ordered tasks.
Return ONLY a valid JSON object matching:
{"tasks":[{"title":"...","priority":"high|normal|low","weight":1,"milestone":false,"tags":["..."],"check":"","after":[1]}]}
Rules: "after" uses 1-based indices referencing only EARLIER tasks. No markdown fences or prose.
Objective: %s`, objective)
		ctx, cancel := context.WithTimeout(c.Context(), limit)
		defer cancel()
		raw, err := provider.Propose(ctx, instruction, nil)
		if err != nil {
			return err
		}
		plan, err := parsePlanJSON(raw)
		if err != nil {
			return err
		}
		applyPlan, _ := c.Flags().GetBool("apply")
		if !applyPlan {
			var lines []string
			lines = append(lines, fmt.Sprintf("Proposed plan (%d tasks) — pass --apply to add to %s:", len(plan), p.Name))
			for i, t := range plan {
				dep := ""
				if len(t.After) > 0 {
					dep = fmt.Sprintf("  after %v", t.After)
				}
				lines = append(lines, fmt.Sprintf("  %d. [%s] %s%s", i+1, t.Priority, t.Title, dep))
			}
			return a.out(plan, "%s", strings.Join(lines, "\n"))
		}
		created := make([]*Task, 0, len(plan))
		for _, pt := range plan {
			t := p.add(pt.Title)
			t.Priority = pt.Priority
			t.Weight = pt.Weight
			t.Milestone = pt.Milestone
			t.Tags = pt.Tags
			t.Check = pt.Check
			for _, depIdx := range pt.After {
				t.After = append(t.After, created[depIdx-1].ID)
			}
			created = append(created, t)
		}
		_, _ = p.record("goal", "", objective, "", false)
		return a.change(p, fmt.Sprintf("Planned %d tasks via %s", len(created), agentName), created)
	})
	cmd.Flags().String("agent", "claude", "Planner adapter (claude default, codex, agy, opencode or custom)")
	cmd.Flags().Duration("timeout", 3*time.Minute, "Maximum planner duration")
	cmd.Flags().Bool("apply", false, "Add validated tasks to the project (default: preview only)")
}
