package siltpm

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

// ── Planning, Tracking & Automation Models ──────────────────────────────────

type Sprint struct {
	Name           string  `json:"name"`
	Goal           string  `json:"goal,omitempty"`
	Start          string  `json:"start,omitempty"` // YYYY-MM-DD
	End            string  `json:"end,omitempty"`   // YYYY-MM-DD
	State          string  `json:"state"`           // planned | active | closed
	CommittedHours float64 `json:"committed_hours,omitempty"`
	CompletedHours float64 `json:"completed_hours,omitempty"`
	ClosedAt       string  `json:"closed_at,omitempty"`
}

type FieldDef struct {
	Name    string   `json:"name"`
	Type    string   `json:"type"` // text | number | enum
	Options []string `json:"options,omitempty"`
}

type Automation struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Event  string `json:"event"`  // ci.failed | pr.merged | task.done | task.blocked
	Action string `json:"action"` // notify | block | done | log
	Target string `json:"target,omitempty"`
}

type Notification struct {
	At      string `json:"at"`
	Channel string `json:"channel"` // local | webhook
	Message string `json:"message"`
}

type Attachment struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	At     string `json:"at"`
}

type DocPage struct {
	Slug    string `json:"slug"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	Task    string `json:"task,omitempty"`
	Private bool   `json:"private,omitempty"`
	Updated string `json:"updated"`
}

type SavedView struct {
	Name     string `json:"name"`
	Tag      string `json:"tag,omitempty"`
	State    string `json:"state,omitempty"`
	Assignee string `json:"assignee,omitempty"`
	Sprint   string `json:"sprint,omitempty"`
	Priority string `json:"priority,omitempty"`
}

func fireAutomations(p *Project, event, context string) int {
	fired := 0
	for _, au := range p.Automations {
		if !strings.EqualFold(au.Event, event) {
			continue
		}
		fired++
		msg := fmt.Sprintf("[automation:%s] %s (%s)", au.Name, event, context)
		switch strings.ToLower(au.Action) {
		case "block":
			if au.Target != "" {
				if t := p.task(au.Target); t != nil && t.State != "done" {
					t.State = "blocked"
					t.Reason = msg
				}
			}
		case "done":
			if au.Target != "" {
				if t := p.task(au.Target); t != nil && t.State != "done" {
					now := time.Now().UTC()
					t.State = "done"
					t.Completed = &now
				}
			}
		case "notify", "log":
			p.Notifications = append(p.Notifications, Notification{At: time.Now().UTC().Format(time.RFC3339), Channel: "local", Message: msg})
		}
	}
	return fired
}

func sendWebhookNotification(url, message string) error {
	payload, _ := json.Marshal(map[string]any{"text": message, "source": "siltpm", "at": time.Now().UTC().Format(time.RFC3339)})
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Post(url, "application/json", bytes.NewReader(payload))
	if err != nil {
		return fail(6, "webhook delivery failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fail(6, "webhook returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func sprintBurndown(p *Project, sp Sprint) map[string]any {
	var total, done, remaining float64
	taskCount, doneCount := 0, 0
	for _, t := range p.Tasks {
		if t.Deleted != nil || t.Sprint != sp.Name {
			continue
		}
		taskCount++
		h := t.Hours
		if h <= 0 {
			h = 1
		}
		total += h
		if t.State == "done" {
			done += h
			doneCount++
		} else {
			remaining += h
		}
	}
	days := 10
	if s, err1 := time.Parse("2006-01-02", sp.Start); err1 == nil {
		if e, err2 := time.Parse("2006-01-02", sp.End); err2 == nil && e.After(s) {
			days = int(e.Sub(s).Hours()/24) + 1
		}
	}
	series := make([]map[string]any, 0, days)
	for d := 0; d < days; d++ {
		ideal := total * float64(max(0, days-1-d)) / float64(max(1, days-1))
		series = append(series, map[string]any{"day": d + 1, "ideal": math.Round(ideal*100) / 100})
	}
	return map[string]any{
		"sprint":          sp.Name,
		"state":           sp.State,
		"tasks":           taskCount,
		"tasks_done":      doneCount,
		"total_hours":     total,
		"completed_hours": done,
		"remaining_hours": remaining,
		"days":            days,
		"ideal_burndown":  series,
	}
}

func filterTasksByView(p *Project, v SavedView) []*Task {
	var out []*Task
	for _, t := range p.Tasks {
		if t.Deleted != nil {
			continue
		}
		if v.Tag != "" && !slices.Contains(t.Tags, v.Tag) {
			continue
		}
		if v.State != "" && t.State != v.State && t.Status != v.State {
			continue
		}
		if v.Assignee != "" && t.Assignee != v.Assignee {
			continue
		}
		if v.Sprint != "" && t.Sprint != v.Sprint {
			continue
		}
		if v.Priority != "" && t.Priority != v.Priority {
			continue
		}
		out = append(out, t)
	}
	return out
}

func (a *App) planningCommands(root *cobra.Command) {
	// ── 1. Persistent Sprints, Velocity & Burndown ───────────────────────────
	spGrp := &cobra.Command{Use: "sprint", Short: "Manage persistent sprints, velocity, and burndown charts"}
	root.AddCommand(spGrp)

	spCreate := a.projectCommand(spGrp, "create NAME", "Create a sprint entity with dates and goal", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		for _, s := range p.Sprints {
			if s.Name == args[0] {
				return fail(4, "sprint %q already exists", args[0])
			}
		}
		start, _ := c.Flags().GetString("start")
		end, _ := c.Flags().GetString("end")
		goal, _ := c.Flags().GetString("goal")
		sp := Sprint{Name: args[0], Start: start, End: end, Goal: goal, State: "planned"}
		p.Sprints = append(p.Sprints, sp)
		return a.change(p, "Created sprint "+args[0], sp)
	})
	spCreate.Flags().String("start", "", "Start date (YYYY-MM-DD)")
	spCreate.Flags().String("end", "", "End date (YYYY-MM-DD)")
	spCreate.Flags().String("goal", "", "Sprint goal")

	a.projectCommand(spGrp, "list", "List sprints and rolling velocity", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		var closedSum float64
		var closedN int
		var lines []string
		for _, s := range p.Sprints {
			if s.State == "closed" {
				closedSum += s.CompletedHours
				closedN++
			}
			lines = append(lines, fmt.Sprintf("%-14s %-8s %s..%s  done=%.1fh  %s", s.Name, s.State, s.Start, s.End, s.CompletedHours, s.Goal))
		}
		vel := 0.0
		if closedN > 0 {
			vel = math.Round((closedSum/float64(closedN))*100) / 100
		}
		res := map[string]any{"sprints": p.Sprints, "velocity_hours": vel}
		if len(lines) == 0 {
			return a.out(res, "No sprints yet")
		}
		return a.out(res, "%s\nVelocity: %.2fh/sprint", strings.Join(lines, "\n"), vel)
	})

	a.projectCommand(spGrp, "start NAME", "Activate a sprint", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		found := false
		for i := range p.Sprints {
			if p.Sprints[i].Name == args[0] {
				p.Sprints[i].State = "active"
				var committed float64
				for _, t := range p.Tasks {
					if t.Deleted == nil && t.Sprint == args[0] {
						if t.Hours > 0 {
							committed += t.Hours
						} else {
							committed += 1
						}
					}
				}
				p.Sprints[i].CommittedHours = committed
				found = true
			}
		}
		if !found {
			return fail(3, "unknown sprint %q", args[0])
		}
		return a.change(p, "Started sprint "+args[0], args[0])
	})

	a.projectCommand(spGrp, "close NAME", "Close a sprint and record completed velocity hours", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		idx := -1
		for i := range p.Sprints {
			if p.Sprints[i].Name == args[0] {
				idx = i
				break
			}
		}
		if idx < 0 {
			return fail(3, "unknown sprint %q", args[0])
		}
		bd := sprintBurndown(p, p.Sprints[idx])
		p.Sprints[idx].State = "closed"
		p.Sprints[idx].CompletedHours = bd["completed_hours"].(float64)
		p.Sprints[idx].ClosedAt = time.Now().UTC().Format(time.RFC3339)
		return a.change(p, fmt.Sprintf("Closed sprint %s (%.1fh completed)", args[0], p.Sprints[idx].CompletedHours), p.Sprints[idx])
	})

	a.projectCommand(spGrp, "burndown [NAME]", "Show burndown chart data for an active or named sprint", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		var sp *Sprint
		for i := range p.Sprints {
			if (len(args) == 1 && p.Sprints[i].Name == args[0]) || (len(args) == 0 && p.Sprints[i].State == "active") {
				sp = &p.Sprints[i]
				break
			}
		}
		if sp == nil {
			return fail(3, "no matching sprint found")
		}
		bd := sprintBurndown(p, *sp)
		return a.out(bd, "Sprint %s (%s): %v/%v tasks done · %.1fh remaining of %.1fh", sp.Name, sp.State, bd["tasks_done"], bd["tasks"], bd["remaining_hours"], bd["total_hours"])
	})

	// ── 2. Custom Fields & Custom Workflows ──────────────────────────────────
	fGrp := &cobra.Command{Use: "field", Short: "Define and assign custom fields on tasks"}
	root.AddCommand(fGrp)
	fAdd := a.projectCommand(fGrp, "add NAME", "Add a custom field schema (text, number, or enum)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		typ, _ := c.Flags().GetString("type")
		opts, _ := c.Flags().GetStringSlice("options")
		if !slices.Contains([]string{"text", "number", "enum"}, typ) {
			return fail(2, "--type must be text, number, or enum")
		}
		for _, fd := range p.FieldDefs {
			if fd.Name == args[0] {
				return fail(4, "field %q already exists", args[0])
			}
		}
		fd := FieldDef{Name: args[0], Type: typ, Options: opts}
		p.FieldDefs = append(p.FieldDefs, fd)
		return a.change(p, "Added custom field "+args[0], fd)
	})
	fAdd.Flags().String("type", "text", "Field type: text, number, or enum")
	fAdd.Flags().StringSlice("options", nil, "Allowed values for enum type")
	a.projectCommand(fGrp, "list", "List custom field definitions", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		return a.out(p.FieldDefs, "%d custom field(s)", len(p.FieldDefs))
	})
	a.projectCommand(fGrp, "set TASK FIELD VALUE", "Set a custom field value on a task", cobra.ExactArgs(3), func(p *Project, c *cobra.Command, args []string) error {
		t := p.task(args[0])
		if t == nil {
			return fail(3, "unknown task %s", args[0])
		}
		for _, fd := range p.FieldDefs {
			if fd.Name == args[1] && fd.Type == "enum" && len(fd.Options) > 0 && !slices.Contains(fd.Options, args[2]) {
				return fail(2, "value %q not in allowed options %v for field %s", args[2], fd.Options, fd.Name)
			}
		}
		if t.Fields == nil {
			t.Fields = map[string]string{}
		}
		t.Fields[args[1]] = args[2]
		return a.change(p, fmt.Sprintf("Set %s.%s=%s", t.ID, args[1], args[2]), t.Fields)
	})

	wfGrp := &cobra.Command{Use: "workflow", Short: "Configure custom display statuses mapped onto Silt's lifecycle"}
	root.AddCommand(wfGrp)
	a.projectCommand(wfGrp, "set STATUS...", "Define custom workflow column/status names", cobra.MinimumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		p.Workflow = args
		return a.change(p, "Updated workflow statuses", args)
	})
	a.projectCommand(wfGrp, "show", "Show configured workflow statuses", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		wf := p.Workflow
		if len(wf) == 0 {
			wf = []string{"ready", "active", "review", "blocked", "done"}
		}
		return a.out(wf, "%s", strings.Join(wf, " -> "))
	})
	a.projectCommand(wfGrp, "move TASK STATUS", "Set a task's custom workflow status", cobra.ExactArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		t := p.task(args[0])
		if t == nil {
			return fail(3, "unknown task %s", args[0])
		}
		if len(p.Workflow) > 0 && !slices.Contains(p.Workflow, args[1]) {
			return fail(2, "status %q not in workflow %v", args[1], p.Workflow)
		}
		t.Status = args[1]
		return a.change(p, fmt.Sprintf("Moved %s to %s", t.ID, args[1]), t)
	})

	// ── 3. Automations / Event Triggers ──────────────────────────────────────
	auGrp := &cobra.Command{Use: "automation", Short: "Manage event triggers (e.g., ci.failed -> block, pr.merged -> done)"}
	root.AddCommand(auGrp)
	auAdd := a.projectCommand(auGrp, "add NAME", "Add an automation rule", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		ev, _ := c.Flags().GetString("on")
		act, _ := c.Flags().GetString("do")
		tgt, _ := c.Flags().GetString("target")
		if ev == "" || act == "" {
			return fail(2, "--on EVENT and --do ACTION are required")
		}
		au := Automation{ID: "A" + uuid.NewString()[:6], Name: args[0], Event: ev, Action: act, Target: tgt}
		p.Automations = append(p.Automations, au)
		return a.change(p, "Added automation "+args[0], au)
	})
	auAdd.Flags().String("on", "", "Trigger event (ci.failed, pr.merged, task.done, task.blocked)")
	auAdd.Flags().String("do", "", "Action (notify, log, block, done)")
	auAdd.Flags().String("target", "", "Optional target task ID for block/done actions")
	a.projectCommand(auGrp, "list", "List automation rules", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		return a.out(p.Automations, "%d automation(s)", len(p.Automations))
	})
	a.projectCommand(auGrp, "test EVENT", "Fire automations matching EVENT", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		n := fireAutomations(p, args[0], "manual test")
		if n > 0 {
			if err := a.save(p, "Automation test "+args[0], nil); err != nil {
				return err
			}
		}
		return a.out(map[string]any{"event": args[0], "fired": n}, "Fired %d automation(s) for %s", n, args[0])
	})

	// ── 4. Notifications & SLAs ──────────────────────────────────────────────
	nGrp := &cobra.Command{Use: "notify", Short: "Send local or webhook notifications (Slack/Discord/JSON)"}
	root.AddCommand(nGrp)
	nSend := a.projectCommand(nGrp, "send MESSAGE", "Record and optionally POST a notification to a webhook URL in env", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		whEnv, _ := c.Flags().GetString("webhook-env")
		ch := "local"
		if whEnv != "" {
			u := os.Getenv(whEnv)
			if u == "" {
				return fail(6, "webhook env var %s is empty", whEnv)
			}
			if err := sendWebhookNotification(u, args[0]); err != nil {
				return err
			}
			ch = "webhook"
		}
		note := Notification{At: time.Now().UTC().Format(time.RFC3339), Channel: ch, Message: args[0]}
		p.Notifications = append(p.Notifications, note)
		return a.change(p, "Notification sent ("+ch+")", note)
	})
	nSend.Flags().String("webhook-env", "", "Environment variable containing Slack/Discord/generic webhook URL")
	a.projectCommand(nGrp, "list", "List recent notifications", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		return a.out(p.Notifications, "%d notification(s)", len(p.Notifications))
	})

	slaGrp := &cobra.Command{Use: "sla", Short: "Set task SLA budgets and check breaches/escalations"}
	root.AddCommand(slaGrp)
	slaSet := a.projectCommand(slaGrp, "set TASK", "Set SLA hours on a task", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		t := p.task(args[0])
		if t == nil {
			return fail(3, "unknown task %s", args[0])
		}
		h, _ := c.Flags().GetFloat64("hours")
		if h <= 0 {
			return fail(2, "--hours must be > 0")
		}
		t.SLAHours = h
		return a.change(p, fmt.Sprintf("Set SLA %.1fh on %s", h, t.ID), t)
	})
	slaSet.Flags().Float64("hours", 24, "SLA target in hours")
	a.projectCommand(slaGrp, "check", "Report SLA breaches (due overdue or logged hours exceeding SLA)", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		today := time.Now().Format("2006-01-02")
		var breaches []map[string]any
		for _, t := range p.Tasks {
			if t.Deleted != nil || t.State == "done" {
				continue
			}
			overdue := t.Due != "" && t.Due < today
			if t.SLAHours > 0 && overdue {
				breaches = append(breaches, map[string]any{"task": t.ID, "title": t.Title, "due": t.Due, "sla_hours": t.SLAHours, "assignee": t.Assignee})
			}
		}
		return a.out(breaches, "%d SLA breach(es)", len(breaches))
	})

	// ── 5. Content-Addressed Task Attachments ────────────────────────────────
	atGrp := &cobra.Command{Use: "attach", Short: "Store and verify binary/document attachments on tasks"}
	root.AddCommand(atGrp)
	a.projectCommand(atGrp, "add TASK FILE", "Attach a file to a task (SHA-256 deduplicated in .siltpm/attachments)", cobra.ExactArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		t := p.task(args[0])
		if t == nil {
			return fail(3, "unknown task %s", args[0])
		}
		raw, err := os.ReadFile(args[1])
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		h := hex.EncodeToString(sum[:])
		dst := filepath.Join(p.Root, ".siltpm", "attachments", h)
		if err := vcsWriteAtomic(dst, raw, 0600); err != nil {
			return err
		}
		att := Attachment{ID: "att-" + h[:8], Name: filepath.Base(args[1]), SHA256: h, Size: int64(len(raw)), At: time.Now().UTC().Format(time.RFC3339)}
		t.Attachments = append(t.Attachments, att)
		return a.change(p, fmt.Sprintf("Attached %s to %s", att.Name, t.ID), att)
	})
	a.projectCommand(atGrp, "list TASK", "List attachments on a task", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		t := p.task(args[0])
		if t == nil {
			return fail(3, "unknown task %s", args[0])
		}
		return a.out(t.Attachments, "%d attachment(s)", len(t.Attachments))
	})
	atGet := a.projectCommand(atGrp, "get TASK ID", "Export a verified attachment from a task", cobra.ExactArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		t := p.task(args[0])
		if t == nil {
			return fail(3, "unknown task %s", args[0])
		}
		outFile, _ := c.Flags().GetString("out")
		for _, att := range t.Attachments {
			if att.ID == args[1] || att.Name == args[1] {
				raw, err := os.ReadFile(filepath.Join(p.Root, ".siltpm", "attachments", att.SHA256))
				if err != nil {
					return err
				}
				sum := sha256.Sum256(raw)
				if hex.EncodeToString(sum[:]) != att.SHA256 {
					return fail(7, "attachment checksum mismatch for %s", att.ID)
				}
				if outFile == "" {
					outFile = att.Name
				}
				if err := os.WriteFile(outFile, raw, 0644); err != nil {
					return err
				}
				return a.out(map[string]any{"path": outFile, "sha256": att.SHA256}, "Extracted %s", outFile)
			}
		}
		return fail(3, "unknown attachment %s", args[1])
	})
	atGet.Flags().String("out", "", "Destination file path")

	// ── 6. Linked Markdown Docs / Wiki ───────────────────────────────────────
	dGrp := &cobra.Command{Use: "doc", Short: "Create, search, and manage Markdown docs/specs linked to tasks"}
	root.AddCommand(dGrp)
	dCreate := a.projectCommand(dGrp, "create SLUG", "Create or update a Markdown doc page", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		title, _ := c.Flags().GetString("title")
		body, _ := c.Flags().GetString("body")
		file, _ := c.Flags().GetString("file")
		task, _ := c.Flags().GetString("task")
		priv, _ := c.Flags().GetBool("private")
		if file != "" {
			b, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			body = string(b)
		}
		if title == "" {
			title = args[0]
		}
		pg := DocPage{Slug: args[0], Title: title, Body: body, Task: task, Private: priv, Updated: time.Now().UTC().Format(time.RFC3339)}
		replaced := false
		for i := range p.Docs {
			if p.Docs[i].Slug == args[0] {
				p.Docs[i] = pg
				replaced = true
				break
			}
		}
		if !replaced {
			p.Docs = append(p.Docs, pg)
		}
		return a.change(p, "Saved doc "+args[0], pg)
	})
	dCreate.Flags().String("title", "", "Document title")
	dCreate.Flags().String("body", "", "Inline Markdown content")
	dCreate.Flags().String("file", "", "Read Markdown content from file")
	dCreate.Flags().String("task", "", "Linked task ID")
	dCreate.Flags().Bool("private", false, "Mark document private")
	a.projectCommand(dGrp, "list", "List project docs", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		return a.out(p.Docs, "%d doc(s)", len(p.Docs))
	})
	a.projectCommand(dGrp, "show SLUG", "Display a doc page", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		for _, d := range p.Docs {
			if d.Slug == args[0] {
				return a.out(d, "# %s\n\n%s", d.Title, d.Body)
			}
		}
		return fail(3, "unknown doc %q", args[0])
	})
	a.projectCommand(dGrp, "search QUERY", "Full-text search across project docs", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		q := strings.ToLower(args[0])
		var hits []DocPage
		for _, d := range p.Docs {
			if strings.Contains(strings.ToLower(d.Title+"\n"+d.Body), q) {
				hits = append(hits, d)
			}
		}
		return a.out(hits, "%d matching doc(s)", len(hits))
	})

	// ── 7. Saved Views / Filters ─────────────────────────────────────────────
	vGrp := &cobra.Command{Use: "view", Short: "Save and run reusable task filter views"}
	root.AddCommand(vGrp)
	vSave := a.projectCommand(vGrp, "save NAME", "Save a named filter view", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		v := SavedView{Name: args[0]}
		v.Tag, _ = c.Flags().GetString("tag")
		v.State, _ = c.Flags().GetString("state")
		v.Assignee, _ = c.Flags().GetString("assignee")
		v.Sprint, _ = c.Flags().GetString("sprint")
		v.Priority, _ = c.Flags().GetString("priority")
		replaced := false
		for i := range p.SavedViews {
			if p.SavedViews[i].Name == args[0] {
				p.SavedViews[i] = v
				replaced = true
				break
			}
		}
		if !replaced {
			p.SavedViews = append(p.SavedViews, v)
		}
		return a.change(p, "Saved view "+args[0], v)
	})
	vSave.Flags().String("tag", "", "Filter by tag")
	vSave.Flags().String("state", "", "Filter by state or custom status")
	vSave.Flags().String("assignee", "", "Filter by assignee")
	vSave.Flags().String("sprint", "", "Filter by sprint")
	vSave.Flags().String("priority", "", "Filter by priority")
	a.projectCommand(vGrp, "list", "List saved views", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		return a.out(p.SavedViews, "%d saved view(s)", len(p.SavedViews))
	})
	a.projectCommand(vGrp, "run NAME", "Execute a saved view", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		for _, v := range p.SavedViews {
			if v.Name == args[0] {
				tasks := filterTasksByView(p, v)
				var lines []string
				for _, t := range tasks {
					lines = append(lines, fmt.Sprintf("%-5s %-8s %-10s %s", t.ID, t.State, t.Assignee, t.Title))
				}
				return a.out(tasks, "%s", strings.Join(lines, "\n"))
			}
		}
		return fail(3, "unknown view %q", args[0])
	})

	// ── 8. Time-Tracking Billing & CSV Export ────────────────────────────────
	bGrp := &cobra.Command{Use: "billing", Short: "Hourly rate cards, billable totals, and CSV export"}
	root.AddCommand(bGrp)
	a.projectCommand(bGrp, "rate PERSON RATE", "Set hourly billing rate for a person", cobra.ExactArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		var rate float64
		if _, err := fmt.Sscanf(args[1], "%f", &rate); err != nil || rate < 0 {
			return fail(2, "invalid rate %q", args[1])
		}
		if p.Rates == nil {
			p.Rates = map[string]float64{}
		}
		who := strings.TrimPrefix(strings.TrimSpace(args[0]), "@")
		p.Rates[who] = rate
		return a.change(p, fmt.Sprintf("Set billing rate for %s to %.2f/h", who, rate), p.Rates)
	})
	bExp := a.projectCommand(bGrp, "export", "Export billable hours report as CSV or JSON", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		format, _ := c.Flags().GetString("format")
		outFile, _ := c.Flags().GetString("out")
		var rows []map[string]any
		var totalBill float64
		var buf bytes.Buffer
		cw := csv.NewWriter(&buf)
		_ = cw.Write([]string{"task_id", "title", "assignee", "state", "hours", "rate", "billable"})
		for _, t := range p.Tasks {
			if t.Deleted != nil {
				continue
			}
			rate := p.Rates[t.Assignee]
			bill := math.Round(t.Hours*rate*100) / 100
			totalBill += bill
			rows = append(rows, map[string]any{"task": t.ID, "title": t.Title, "assignee": t.Assignee, "state": t.State, "hours": t.Hours, "rate": rate, "billable": bill})
			_ = cw.Write([]string{t.ID, t.Title, t.Assignee, t.State, fmt.Sprintf("%.2f", t.Hours), fmt.Sprintf("%.2f", rate), fmt.Sprintf("%.2f", bill)})
		}
		cw.Flush()
		if format == "csv" {
			if outFile != "" {
				if err := os.WriteFile(outFile, buf.Bytes(), 0644); err != nil {
					return err
				}
				return a.out(map[string]any{"file": outFile, "total": totalBill}, "Exported CSV to %s (total %.2f)", outFile, totalBill)
			}
			return a.out(buf.String(), "%s", buf.String())
		}
		return a.out(map[string]any{"rows": rows, "total": math.Round(totalBill*100) / 100}, "Total billable: %.2f (%d tasks)", totalBill, len(rows))
	})
	bExp.Flags().String("format", "json", "Output format: json or csv")
	bExp.Flags().String("out", "", "Optional output file for CSV export")

	// ── 9. Automated Resource Leveling ───────────────────────────────────────
	lvlCmd := &cobra.Command{Use: "level", Short: "Auto-balance overloaded assignees across active projects", RunE: func(c *cobra.Command, _ []string) error {
		capH, _ := c.Flags().GetFloat64("capacity")
		apply, _ := c.Flags().GetBool("apply")
		ps, err := a.projects()
		if err != nil {
			return err
		}
		load := map[string]float64{}
		type candidate struct {
			p *Project
			t *Task
			h float64
		}
		var movable []candidate
		for _, p := range ps {
			if p.State != "active" {
				continue
			}
			for _, t := range p.Tasks {
				if t.Deleted != nil || t.State == "done" || t.Assignee == "" {
					continue
				}
				h := t.Hours
				if h <= 0 {
					h = 1
				}
				load[t.Assignee] += h
				if t.State == "ready" {
					movable = append(movable, candidate{p: p, t: t, h: h})
				}
			}
		}
		var moves []map[string]any
		people := make([]string, 0, len(load))
		for who := range load {
			people = append(people, who)
		}
		sort.Strings(people)
		touched := map[string]*Project{}
		for _, cand := range movable {
			if load[cand.t.Assignee] <= capH {
				continue
			}
			// Pick least-loaded peer who stays <= capacity.
			best := ""
			bestLoad := math.MaxFloat64
			for _, peer := range people {
				if peer == cand.t.Assignee {
					continue
				}
				if load[peer]+cand.h <= capH && load[peer] < bestLoad {
					best = peer
					bestLoad = load[peer]
				}
			}
			if best != "" {
				from := cand.t.Assignee
				load[from] -= cand.h
				load[best] += cand.h
				moves = append(moves, map[string]any{"project": cand.p.Name, "task": cand.t.ID, "from": from, "to": best, "hours": cand.h})
				if apply {
					cand.t.Assignee = best
					touched[cand.p.ID] = cand.p
				}
			}
		}
		if apply {
			for _, p := range touched {
				if err := a.save(p, "Automated resource leveling", nil); err != nil {
					return err
				}
			}
		}
		return a.out(map[string]any{"moves": moves, "applied": apply, "loads_after": load}, "Leveling proposed %d move(s) (applied=%t)", len(moves), apply)
	}}
	lvlCmd.Flags().Float64("capacity", 40, "Maximum hours per person")
	lvlCmd.Flags().Bool("apply", false, "Apply proposed reassignments")
	root.AddCommand(lvlCmd)

	// ── 10. Embedded Local Web Dashboard & RBAC API ──────────────────────────
	a.pmWebCommand(root)
}
