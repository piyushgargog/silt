package siltpm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type AgentPolicy struct {
	Mode, Agent    string
	Jobs, Attempts int
	Timeout        time.Duration
	Routes         map[string]string
}

func policyFor(p *Project) *AgentPolicy {
	if p.Policy == nil {
		p.Policy = &AgentPolicy{Mode: "review", Agent: "claude", Jobs: 2, Attempts: 3, Timeout: 3 * time.Minute}
	}
	if p.Policy.Routes == nil {
		p.Policy.Routes = map[string]string{}
	}
	return p.Policy
}

type workflowReport struct {
	Runs                                                     []outcome
	Ready, Pending, Completed, Exhausted, Blocked, Recovered []string
}

func (a *App) orchestrationCommands(root *cobra.Command) {
	policy := a.projectCommand(root, "policy", "Inspect or set local orchestration limits and per-task adapters", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		cfg := policyFor(p)
		flags := c.Flags()
		changed := false
		if flags.Changed("mode") {
			changed = true
			cfg.Mode, _ = flags.GetString("mode")
		}
		if flags.Changed("agent") {
			changed = true
			cfg.Agent, _ = flags.GetString("agent")
		}
		if flags.Changed("jobs") {
			changed = true
			cfg.Jobs, _ = flags.GetInt("jobs")
		}
		if flags.Changed("attempts") {
			changed = true
			cfg.Attempts, _ = flags.GetInt("attempts")
		}
		if flags.Changed("timeout") {
			changed = true
			cfg.Timeout, _ = flags.GetDuration("timeout")
		}
		if !slices.Contains([]string{"paused", "review", "checked"}, cfg.Mode) || cfg.Jobs < 1 || cfg.Jobs > 8 || cfg.Attempts < 1 || cfg.Attempts > 100 || cfg.Timeout < time.Second || cfg.Timeout > 30*time.Minute {
			return fail(2, "choose paused, review or checked, 1–8 jobs, 1–100 attempts and timeout 1s–30m")
		}
		if _, e := pickAgent(cfg.Agent); e != nil {
			return e
		}
		routes, _ := flags.GetStringArray("route")
		for _, v := range routes {
			id, agent, ok := strings.Cut(v, "=")
			t := p.task(id)
			if !ok || t == nil {
				return fail(2, "use --route TASK=agent")
			}
			changed = true
			if agent == "-" {
				delete(cfg.Routes, t.UID)
				continue
			}
			if _, e := pickAgent(agent); e != nil {
				return e
			}
			cfg.Routes[t.UID] = agent
		}
		if changed {
			if e := a.save(p, "Updated local orchestration policy", nil); e != nil {
				return e
			}
		}
		return a.out(cfg, "%s · %s · %d workers · %d attempts · %s · %d routes", cfg.Mode, cfg.Agent, cfg.Jobs, cfg.Attempts, cfg.Timeout, len(cfg.Routes))
	})
	f := policy.Flags()
	f.String("mode", "review", "paused, review, or checked for auto-approval of checked text only")
	f.String("agent", "claude", "Default adapter")
	f.Int("jobs", 2, "Maximum concurrent workers")
	f.Int("attempts", 3, "Lifetime attempts per task")
	f.Duration("timeout", 3*time.Minute, "Deadline per attempt")
	f.StringArray("route", nil, "TASK=adapter, or TASK=- to clear")
	cmd := &cobra.Command{Use: "orchestrate [TASK...]", Short: "Preview or dispatch ready tasks in dependency order (pass --portfolio for cross-project)", Args: cobra.ArbitraryArgs, RunE: func(c *cobra.Command, args []string) error {
		portfolioMode, _ := c.Flags().GetBool("portfolio")
		apply, _ := c.Flags().GetBool("apply")
		contextFlag, _ := c.Flags().GetBool("with-context")
		budget, _ := c.Flags().GetInt("budget")
		if budget < 1 || budget > 1000 {
			return fail(2, "use a dispatch budget between 1 and 1000")
		}
		quota, _ := c.Flags().GetInt("per-project")
		if quota < 1 || quota > 1000 || (!portfolioMode && c.Flags().Changed("per-project")) {
			return fail(2, "use --per-project 1–1000 with --portfolio")
		}
		if portfolioMode {
			if len(args) > 0 {
				return fail(2, "do not pass task IDs with --portfolio")
			}
			rep, e := a.dispatchPortfolio(c.Context(), budget, quota, apply, contextFlag)
			if e != nil {
				return e
			}
			return a.out(rep, "Portfolio dispatch: %d runs · %d project(s) · remaining budget %d", rep.TotalRuns, len(rep.Projects), rep.RemainingBudget)
		}
		p, e := a.resolve()
		if e != nil {
			return e
		}
		selected := map[string]bool{}
		for _, id := range args {
			t := p.task(id)
			if t == nil {
				return fail(3, "unknown task %s", id)
			}
			selected[t.UID] = true
		}
		scope := *a
		scope.project = p.ID
		scope.quiet = true
		if apply {
			lock, e := os.OpenFile(filepath.Join(a.home, "dispatch-"+digest([]byte(p.ID))+".lock"), os.O_CREATE|os.O_RDWR, 0600)
			if e != nil {
				return e
			}
			defer lock.Close()
			ok, e := tryVCSLock(lock)
			if e != nil {
				return e
			}
			if !ok {
				return fail(4, "another dispatcher is running for this project")
			}
		}
		result, e := scope.dispatch(c.Context(), selected, budget, apply, contextFlag, p)
		if e != nil {
			return e
		}
		return a.out(result, "%d runs · ready %v · completed %v · review/running %v · blocked %v · exhausted %v · recovered %v", len(result.Runs), result.Ready, result.Completed, result.Pending, result.Blocked, result.Exhausted, result.Recovered)
	}}
	cmd.Flags().Bool("apply", false, "Start or resume dispatch under the current policy")
	cmd.Flags().Bool("with-context", false, "Send nonprivate project context")
	cmd.Flags().Int("budget", 32, "Maximum new attempts in this invocation")
	cmd.Flags().Int("per-project", 1000, "Maximum new attempts per project in a portfolio run")
	cmd.Flags().Bool("portfolio", false, "Dispatch across all active unpaused projects under one shared run budget")
	root.AddCommand(cmd)
}

type portfolioDispatchReport struct {
	Projects        map[string]workflowReport `json:"projects"`
	TotalRuns       int                       `json:"total_runs"`
	RemainingBudget int                       `json:"remaining_budget"`
	SkippedPaused   []string                  `json:"skipped_paused,omitempty"`
}

func (a *App) dispatchPortfolio(ctx context.Context, budget, quota int, apply, include bool) (portfolioDispatchReport, error) {
	rep := portfolioDispatchReport{Projects: map[string]workflowReport{}, RemainingBudget: budget}
	ps, err := a.projects()
	if err != nil {
		return rep, err
	}
	slices.SortFunc(ps, func(x, y *Project) int { return strings.Compare(x.ID, y.ID) })
	locked := map[string]bool{}
	var locks []*os.File
	defer func() {
		for _, f := range locks {
			_ = f.Close()
		}
	}()
	if apply {
		for _, p := range ps {
			if p.State != "active" || policyFor(p).Mode == "paused" {
				continue
			}
			f, err := os.OpenFile(filepath.Join(a.home, "dispatch-"+digest([]byte(p.ID))+".lock"), os.O_CREATE|os.O_RDWR, 0600)
			if err != nil {
				return rep, err
			}
			ok, err := tryVCSLock(f)
			if err != nil {
				_ = f.Close()
				return rep, err
			}
			if !ok {
				_ = f.Close()
				return rep, fail(4, "another dispatcher is running for %s", p.Name)
			}
			locked[p.ID] = true
			locks = append(locks, f)
		}
	}
	used := map[string]int{}
	// Iteratively dispatch ready tasks across active projects until fixed point or budget exhausted.
	for {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		if apply {
			ps, err = a.projects()
			if err != nil {
				return rep, err
			}
			slices.SortFunc(ps, func(x, y *Project) int { return strings.Compare(x.ID, y.ID) })
		}
		progressed := false
		rep.SkippedPaused = nil
		for _, p := range ps {
			if p.State != "active" {
				continue
			}
			if policyFor(p).Mode == "paused" || (apply && !locked[p.ID]) {
				rep.SkippedPaused = append(rep.SkippedPaused, p.Name)
				continue
			}
			scope := *a
			scope.project = p.ID
			scope.quiet = true
			// Give each eligible project a worker wave before spending the rest.
			remaining := min(rep.RemainingBudget, quota-used[p.ID], p.Policy.Jobs)
			sub, err := scope.dispatch(ctx, nil, remaining, apply, include, p)
			if err != nil {
				return rep, err
			}
			prev := rep.Projects[p.Name]
			prev.Runs = append(prev.Runs, sub.Runs...)
			prev.Completed = append(prev.Completed, sub.Completed...)
			prev.Recovered = append(prev.Recovered, sub.Recovered...)
			prev.Ready = sub.Ready
			prev.Pending = sub.Pending
			prev.Blocked = sub.Blocked
			prev.Exhausted = sub.Exhausted
			rep.Projects[p.Name] = prev
			if len(sub.Runs) > 0 || len(sub.Completed) > 0 || len(sub.Recovered) > 0 {
				used[p.ID] += len(sub.Runs)
				rep.TotalRuns += len(sub.Runs)
				rep.RemainingBudget -= len(sub.Runs)
				progressed = true
			}

		}
		if !apply || !progressed || rep.RemainingBudget <= 0 {
			return rep, nil
		}
	}
}

func (a *App) dispatch(ctx context.Context, selected map[string]bool, budget int, apply, include bool, preview *Project) (workflowReport, error) {
	var report workflowReport
	for {
		if e := ctx.Err(); e != nil {
			return report, e
		}
		p := preview
		if apply {
			var e error
			p, e = a.resolve()
			if e != nil {
				return report, e
			}
		}
		cfg := policyFor(p)
		if p.State != "active" || cfg.Mode == "paused" {
			return report, fail(4, "dispatch is paused")
		}
		report.Ready = nil
		report.Pending = nil
		report.Exhausted = nil
		report.Blocked = nil
		changed := false
		attempts, e := a.projectAttempts(p.ID)
		if e != nil {
			return report, e
		}
		for _, t := range p.Tasks {
			if t.Deleted != nil || t.State == "done" || len(p.children(t.ID)) != 0 || len(selected) > 0 && !selected[t.UID] {
				continue
			}
			if p.blocked(t) != "" || t.held() {
				report.Blocked = append(report.Blocked, t.ID)
				continue
			}
			if t.Run != "" {
				r, e := a.run(p, t)
				if e != nil {
					return report, e
				}
				report.Pending = append(report.Pending, t.ID)
				if !apply || !r.Managed {
					continue
				}
				if r.State == "running" && !r.Deadline.IsZero() && time.Now().After(r.Deadline) {
					if e = a.action(p, &cobra.Command{Use: "cancel"}, []string{t.ID}); e != nil {
						return report, e
					}
					report.Recovered = append(report.Recovered, t.ID)
					changed = true
					break
				}
				if cfg.Mode == "checked" && t.Check != "" && r.File == "" && r.Lane == "" {
					op := ""
					switch r.State {
					case "review":
						op = "verify"
					case "verified":
						op = "approve"
					case "failed":
						op = "reject"
					}
					if op != "" {
						if e = a.action(p, &cobra.Command{Use: op}, []string{t.ID}); e != nil {
							var failure problem
							if op != "verify" || !errors.As(e, &failure) || failure.Code != 7 {
								return report, e
							}
						}
						if op == "approve" {
							report.Completed = append(report.Completed, t.ID)
						}
						changed = true
						break
					}
				}
				continue
			}
			if t.State != "ready" && t.State != "failed" {
				report.Blocked = append(report.Blocked, t.ID)
				continue
			}
			if attempts[t.ID] >= cfg.Attempts {
				report.Exhausted = append(report.Exhausted, t.ID)
				continue
			}
			report.Ready = append(report.Ready, t.ID)
		}
		if changed {
			continue
		}
		if !apply || budget == 0 || len(report.Ready) == 0 {
			return report, nil
		}
		ids := report.Ready[:min(len(report.Ready), cfg.Jobs, budget)]
		rows, e := a.batch(ctx, p, ids, nil, cfg.Agent, cfg.Jobs, cfg.Timeout, include)
		if e != nil {
			return report, e
		}
		report.Runs = append(report.Runs, rows...)
		budget -= len(rows)
	}
}

func (a *App) projectAttempts(id string) (map[string]int, error) {
	rows, e := a.db.Query("SELECT task,count(*) FROM runs WHERE project=? GROUP BY task", id)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var task string
		var n int
		if e = rows.Scan(&task, &n); e != nil {
			return nil, e
		}
		counts[task] = n
	}
	return counts, rows.Err()
}
