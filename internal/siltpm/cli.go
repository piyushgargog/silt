package siltpm

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

var version = "dev"

func newLocalProject(name string) *Project {
	return &Project{ID: uuid.NewString(), Name: name, Mode: "tasks", State: "active", Priority: "normal", Tasks: []*Task{}}
}

func Main(args []string) int {
	if len(args) == 1 && (args[0] == "--version" || args[0] == "-v") {
		fmt.Printf("siltpm version %s\n", version)
		return 0
	}
	a := &App{machine: slices.Contains(args, "--json")}
	if code, handled := a.tryVCSFastPath(args); handled {
		return code
	}
	root := a.commands()
	root.SetArgs(args)
	defer func() {
		if a.db != nil {
			a.db.Close()
		}
	}()
	if e := root.Execute(); e != nil {
		code := 2
		var p problem
		if errors.As(e, &p) {
			code = p.Code
		}
		if a.machine {
			json.NewEncoder(os.Stdout).Encode(map[string]any{"schema": 1, "ok": false, "error": map[string]any{"code": code, "message": e.Error()}})
		} else {
			fmt.Fprintln(os.Stderr, "siltpm:", e)
		}
		return code
	}
	return 0
}
func (a *App) out(data any, format string, args ...any) error {
	if a.quiet {
		return nil
	}
	if a.machine {
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"schema": 1, "ok": true, "data": data})
	}
	// Do not pass terminal control sequences from a proposal to the terminal.
	line := strings.Map(func(r rune) rune {
		if (r < 32 && r != '\n' && r != '\t') || (r >= 127 && r <= 159) {
			return -1
		}
		return r
	}, fmt.Sprintf(format, args...))
	_, e := fmt.Fprintln(os.Stdout, line)
	return e
}
func (a *App) commands() *cobra.Command {
	root := &cobra.Command{Use: "siltpm", Short: "Track projects, pick up where you stopped, and review delegated work.", Version: version, SilenceUsage: true, SilenceErrors: true, Args: cobra.NoArgs, PersistentPreRunE: func(c *cobra.Command, args []string) error {
		if c.Name() == "completion" || (c.Parent() != nil && c.Parent().Name() == "completion") {
			return nil
		}
		return a.open()
	}, RunE: func(c *cobra.Command, args []string) error { return a.dashboard(false) }}
	root.Example = "  siltpm init Portfolio\n  siltpm add \"Fix mobile menu\" --priority high\n  siltpm add \"Publish\" --after T1\n  siltpm resume"
	flags := root.PersistentFlags()
	flags.StringVarP(&a.project, "project", "p", "", "Project name or UUID (default: linked folder)")
	flags.BoolVar(&a.machine, "json", a.machine, "Write a versioned JSON response")
	flags.Bool("no-input", false, "Use noninteractive mode (the default)")
	type handler func(*cobra.Command, []string) error
	add := func(parent *cobra.Command, use, help string, n int, f handler) *cobra.Command {
		cmd := &cobra.Command{Use: use, Short: help, Args: cobra.ExactArgs(n), RunE: f}
		parent.AddCommand(cmd)
		return cmd
	}
	type op func(*Project, *cobra.Command, []string) error
	local := func(use, help string, n int, f op) *cobra.Command {
		return add(root, use, help, n, func(c *cobra.Command, args []string) error {
			p, e := a.resolve()
			if e != nil {
				return e
			}
			return f(p, c, args)
		})
	}
	create := func(c *cobra.Command, args []string) error {
		name := filepath.Base(a.cwd)
		if len(args) > 0 {
			name = strings.TrimSpace(args[0])
		}
		p := newLocalProject(name)
		var e error
		if c.Name() == "init" {
			e = a.link(p)
		} else {
			e = a.save(p, "Created "+name, nil)
		}
		if e != nil {
			return e
		}
		return a.out(p, "Created %s  ·  %s", name, p.ID)
	}
	add(root, "init [name]", "Link this directory to a new project", 1, create).Args = cobra.MaximumNArgs(1)
	a.gitCommands(root)
	pc := &cobra.Command{Use: "project", Short: "Manage projects without a folder"}
	root.AddCommand(pc)
	add(pc, "create NAME", "Create a folderless project", 1, create)
	local("link", "Link the selected project to this folder", 0, func(p *Project, c *cobra.Command, args []string) error {
		if e := a.link(p); e != nil {
			return e
		}
		return a.out(p, "Linked %s", p.Name)
	})
	add(root, "list", "List all projects, including archived ones", 0, func(c *cobra.Command, args []string) error { return a.dashboard(true) })
	for _, name := range []string{"archive", "reopen", "complete", "pause", "plan"} {
		stateCmd := local(name, "Set project state: "+name, 0, func(p *Project, c *cobra.Command, args []string) error {
			if name == "complete" {
				allow, _ := c.Flags().GetBool("allow-open")
				for _, t := range p.Tasks {
					if t.Deleted != nil || t.State == "done" {
						continue
					}
					if t.held() || t.Run != "" {
						return fail(4, "resolve active claim or run on %s before completing", t.ID)
					}
					if !allow {
						return fail(4, "%s is unfinished, finish open tasks or pass --allow-open", t.ID)
					}
				}
			}
			p.State = map[string]string{"archive": "archived", "reopen": "active", "complete": "completed", "pause": "paused", "plan": "planning"}[name]
			return a.change(p, p.Name+" · "+p.State, p)
		})
		if name == "complete" {
			stateCmd.Flags().Bool("allow-open", false, "Close with unfinished tasks after resolving claims and runs")
		}
	}
	local("priority LEVEL", "Set project priority (high, normal, low)", 1, func(p *Project, c *cobra.Command, args []string) error {
		p.Priority = args[0]
		return a.change(p, "Priority "+p.Priority, p)
	})
	for _, name := range []string{"status", "resume", "next", "search"} {
		n := 0
		use := name
		if name == "search" {
			n = 1
			use += " QUERY"
		}
		x := local(use, "Show project "+name, n, a.show)
		x.Flags().String("tag", "", "Only matching tag")
		x.Flags().String("state", "", "Only matching state")
	}
	for _, name := range []string{"add", "edit"} {
		use := "add TITLE"
		if name == "edit" {
			use = "edit TASK"
		}
		x := local(use, "Set task details, weights and prerequisites", 1, a.edit)
		f := x.Flags()
		if name == "edit" {
			f.String("title", "", "New title")
		}
		f.String("parent", "", "Parent task ID or '-' for top level")
		f.StringSlice("after", nil, "Prerequisites (T1,T2 or '-' to clear)")
		f.StringSlice("tag", nil, "Comma-separated tags")
		f.Float64("hours", 0, "Estimated working hours")
		f.String("sprint", "", "Sprint name")
		f.String("assignee", "", "Assignee person ('-' to clear)")
		f.Float64("weight", 1, "Relative weight")
		f.String("priority", "normal", "high, normal or low")
		f.String("due", "", "Deadline (YYYY-MM-DD)")
		f.Bool("milestone", false, "Count as a milestone")
		f.String("check", "", "Required text or regex:PATTERN for verification")
	}
	for _, name := range []string{"start", "done", "block", "unblock", "undo", "depend", "verify", "review", "approve", "reject", "cancel", "delegate"} {
		n := 1
		use := name + " TASK"
		if name == "block" {
			n++
			use += " REASON"
		}
		if name == "depend" {
			n++
			use += " PREREQUISITE"
		}
		help := map[string]string{
			"start": "Start work on a ready task", "done": "Complete a manual task without a required check",
			"block": "Record what prevents progress", "unblock": "Remove a manual block",
			"undo": "Reopen a completed task", "depend": "Require another task to finish first",
			"verify": "Check a submission or manual answer", "review": "Read an agent proposal and check result",
			"approve": "Accept a verified proposal and apply its file change", "reject": "Discard the proposal and reopen the task",
			"cancel": "Invalidate a run and ignore any late result", "delegate": "Ask an agent (default: claude) for a text or file proposal",
			"context": "Read one task and its blockers",
		}
		x := local(use, help[name], n, a.action)
		if name == "delegate" {
			x.Flags().String("agent", "claude", "Agent adapter (claude, codex, agy/gemini, opencode or custom)")
			x.Flags().Bool("with-context", false, "Include a brief with nonprivate project memory")
			x.Flags().String("file", "", "One project-relative UTF-8 file to propose edits for")
			x.Flags().StringSlice("files", nil, "Project-relative UTF-8 files to supply with --lane")
			x.Flags().Bool("lane", false, "Run multi-file edits on an isolated agent/<TASK> VCS lane (merged on approve)")
			x.Flags().Duration("timeout", 3*time.Minute, "Time limit")
			x.Flags().Int("max-attempts", 0, "Maximum run attempts allowed for this task (0 = unlimited)")
		}
		if name == "verify" {
			x.Flags().String("answer", "", "Manual evidence for a required text check")
		}
	}
	local("log [NOTE]", "Read activity or record a decision", 0, func(p *Project, c *cobra.Command, args []string) error {
		if len(args) > 0 {
			return a.change(p, "Note · "+args[0], args[0])
		}
		h, e := a.history(p)
		if e != nil {
			return e
		}
		return a.out(h, "%s", strings.Join(h, "\n"))
	}).Args = cobra.MaximumNArgs(1)
	prog := local("progress [reset]", "Inspect progress or change calculation", 0, a.progress)
	prog.Args = cobra.MaximumNArgs(1)
	f := prog.Flags()
	f.String("mode", "", "tasks, milestones, numeric, manual")
	f.String("unit", "", "Numeric unit")
	for _, key := range []string{"current", "target", "manual", "set"} {
		f.Float64(key, 0, map[string]string{"current": "Numeric value", "target": "Goal", "manual": "Manual mode percent", "set": "Override displayed percent until reset"}[key])
	}
	a.projectCommand(root, "remove TASK", "Soft-delete a task (keeps tombstone for safe team sync)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if ok, _ := c.Flags().GetBool("yes"); !ok {
			return fail(5, "pass --yes to remove task %s", args[0])
		}
		t := p.task(args[0])
		if t == nil || t.Deleted != nil {
			return fail(3, "unknown task %s", args[0])
		}
		if e := t.writable(a.token); e != nil {
			return e
		}
		if t.Run != "" {
			return fail(4, "cancel or reject the active run on %s first", t.ID)
		}
		if len(p.children(t.ID)) > 0 {
			return fail(4, "remove subtasks of %s first", t.ID)
		}
		for _, other := range p.Tasks {
			if other.Deleted == nil && slices.Contains(other.After, t.ID) {
				return fail(4, "task %s still depends on %s", other.ID, t.ID)
			}
		}
		now := time.Now().UTC()
		t.Deleted = &now
		t.Lease = nil
		if parent := p.task(t.Parent); parent != nil && len(p.children(parent.ID)) == 0 && parent.State == "done" {
			parent.State, parent.Completed = "ready", nil
		}
		return a.change(p, "Removed "+t.ID, t)
	}).Flags().Bool("yes", false, "Confirm removal")
	a.plannerCommands(root)
	a.memoryCommands(root)
	a.bridgeCommands(root)
	a.runCommands(root)
	a.dailyCommands(root)
	a.devCommands(root)
	a.vcsCommands(root)
	a.tuiCommands(root)
	a.sandboxCommands(root)
	a.syncCommands(root)
	a.watchCommands(root)
	a.outboxCommands(root)
	a.opsCommands(root)
	a.plusViewCommands(root)
	a.gitStateAndTemplateCommands(root)
	a.snapshotCommands(root)
	a.bundleCommands(root)
	a.portfolioCommands(root)
	a.orchestrationCommands(root)
	a.ghBridgeCommands(root)
	a.planningCommands(root)
	add(root, "backup FILE", "Create a consistent backup of all local projects", 1, func(c *cobra.Command, args []string) error {
		if e := a.backup(args[0]); e != nil {
			return e
		}
		return a.out(args[0], "Backup · %s", args[0])
	})
	add(root, "restore FILE", "Replace local data after creating a safety backup", 1, func(c *cobra.Command, args []string) error {
		if ok, _ := c.Flags().GetBool("yes"); !ok {
			return fail(5, "pass --yes to replace all local data using a trusted Silt backup")
		}
		path := filepath.Join(a.home, "before-restore-"+uuid.NewString()+".db")
		if e := a.backup(path); e != nil {
			return e
		}
		if e := a.restore(args[0]); e != nil {
			return e
		}
		return a.out(path, "Restored · previous data saved at %s", path)
	}).Flags().Bool("yes", false, "Confirm replacement")
	return root
}

func (a *App) change(p *Project, summary string, data any) error {
	if e := a.save(p, summary, nil); e != nil {
		return e
	}
	return a.out(data, "%s", summary)
}
func (a *App) edit(p *Project, c *cobra.Command, args []string) error {
	f := c.Flags()
	var t *Task
	if c.Name() == "add" {
		t = p.add(args[0])
	} else {
		t = p.task(args[0])
		if t == nil {
			return fail(3, "unknown task")
		}
		if e := t.writable(a.token); e != nil {
			return e
		}
		if t.Run != "" || t.State == "done" {
			return fmt.Errorf("cancel, reject or undo before editing")
		}
	}
	for k, d := range map[string]*string{"due": &t.Due, "priority": &t.Priority, "check": &t.Check, "title": &t.Title} {
		if f.Changed(k) {
			*d, _ = f.GetString(k)
		}
	}
	if f.Changed("hours") {
		t.Hours, _ = f.GetFloat64("hours")
	}
	if f.Changed("sprint") {
		t.Sprint, _ = f.GetString("sprint")
	}
	if f.Changed("assignee") {
		who, _ := f.GetString("assignee")
		if who == "-" {
			t.Assignee = ""
		} else {
			t.Assignee = strings.TrimPrefix(strings.TrimSpace(who), "@")
		}
	}
	if f.Changed("weight") {
		t.Weight, _ = f.GetFloat64("weight")
	}
	if f.Changed("milestone") {
		t.Milestone, _ = f.GetBool("milestone")
	}
	if f.Changed("tag") {
		t.Tags, _ = f.GetStringSlice("tag")
	}
	if f.Changed("parent") {
		id, _ := f.GetString("parent")
		t.Parent = ""
		if id != "-" {
			par := p.task(id)
			if par == nil || par.held() || par.Run != "" || par.State == "done" || par.Check != "" {
				return fmt.Errorf("choose an open parent without a check or run")
			}
			t.Parent = par.ID
		}
		p.byID = nil
	}
	if f.Changed("after") {
		ids, _ := f.GetStringSlice("after")
		t.After = nil
		for _, id := range ids {
			if id == "-" {
				continue
			}
			d := p.task(id)
			if d == nil {
				return fail(3, "unknown task %s", id)
			}
			if !slices.Contains(t.After, d.ID) {
				t.After = append(t.After, d.ID)
			}
		}
	}
	if t.State == "group" && t.Check != "" {
		return fmt.Errorf("set checks on individual subtasks")
	}
	return a.change(p, t.ID+"  "+t.Title, t)
}
func (a *App) progress(p *Project, c *cobra.Command, args []string) error {
	f := c.Flags()
	if len(args) > 0 {
		if args[0] != "reset" {
			return fmt.Errorf("expected reset")
		}
		p.Override = nil
	}
	if f.Changed("mode") {
		p.Mode, _ = f.GetString("mode")
	}
	if f.Changed("unit") {
		p.Unit, _ = f.GetString("unit")
	}
	if f.Changed("set") {
		n, _ := f.GetFloat64("set")
		p.Override = &n
	}
	for k, d := range map[string]*float64{"manual": &p.Manual, "current": &p.Current, "target": &p.Target} {
		if f.Changed(k) {
			*d, _ = f.GetFloat64(k)
		}
	}
	for _, k := range []string{"mode", "current", "target", "manual", "unit", "set"} {
		if len(args) > 0 || f.Changed(k) {
			if e := a.save(p, "Progress · "+p.Mode, nil); e != nil {
				return e
			}
			break
		}
	}
	return a.out(p.progress(), "%s · %s", p.Name, p.progress())
}
func (a *App) export(p *Project, c *cobra.Command, args []string) error {
	snap, err := snapshot(p)
	if err != nil {
		return err
	}
	file, _ := c.Flags().GetString("out")
	b, e := json.MarshalIndent(snap, "", "  ")
	if e != nil {
		return e
	}
	if file == "" {
		return a.out(snap, "%s", b)
	}
	if e = exclusive(file, b); e != nil {
		return e
	}
	return a.out(file, "Exported %s", file)
}
