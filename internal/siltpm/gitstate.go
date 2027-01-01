package siltpm

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

type jsonlRecord struct {
	Type string `json:"type"` // "meta", "task", "entry"
	Meta *struct {
		Schema                                int
		ID, Name, State, Priority, Mode, Unit string
		Current, Target, Manual               float64
		Override                              *float64
	} `json:"meta,omitempty"`
	Task  *Task  `json:"task,omitempty"`
	Entry *Entry `json:"entry,omitempty"`
}

func exportJSONL(p *Project) ([]byte, error) {
	snap, err := snapshot(p)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	meta := jsonlRecord{Type: "meta", Meta: &struct {
		Schema                                int
		ID, Name, State, Priority, Mode, Unit string
		Current, Target, Manual               float64
		Override                              *float64
	}{snap.Schema, snap.ID, snap.Name, snap.State, snap.Priority, snap.Mode, snap.Unit, snap.Current, snap.Target, snap.Manual, snap.Override}}
	if err = enc.Encode(meta); err != nil {
		return nil, err
	}
	tasks := slices.Clone(snap.Tasks)
	slices.SortFunc(tasks, func(a, b *Task) int { return strings.Compare(a.UID, b.UID) })
	for _, t := range tasks {
		if err = enc.Encode(jsonlRecord{Type: "task", Task: t}); err != nil {
			return nil, err
		}
	}
	entries := slices.Clone(snap.Entries)
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.ID, b.ID) })
	for _, e := range entries {
		copy := e
		if err = enc.Encode(jsonlRecord{Type: "entry", Entry: &copy}); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

func decodeJSONL(data []byte) (Snapshot, error) {
	var snap Snapshot
	seenMeta := false
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 64*1024), snapshotLimit)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec jsonlRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return snap, fmt.Errorf("invalid JSONL line: %w", err)
		}
		switch rec.Type {
		case "meta":
			if rec.Meta == nil || seenMeta {
				return snap, fmt.Errorf("invalid or duplicate meta record")
			}
			seenMeta = true
			snap.Schema = rec.Meta.Schema
			snap.ID = rec.Meta.ID
			snap.Name = rec.Meta.Name
			snap.State = rec.Meta.State
			snap.Priority = rec.Meta.Priority
			snap.Mode = rec.Meta.Mode
			snap.Unit = rec.Meta.Unit
			snap.Current = rec.Meta.Current
			snap.Target = rec.Meta.Target
			snap.Manual = rec.Meta.Manual
			snap.Override = rec.Meta.Override
		case "task":
			if rec.Task == nil {
				return snap, fmt.Errorf("missing task payload")
			}
			snap.Tasks = append(snap.Tasks, rec.Task)
		case "entry":
			if rec.Entry == nil {
				return snap, fmt.Errorf("missing entry payload")
			}
			snap.Entries = append(snap.Entries, *rec.Entry)
		default:
			return snap, fmt.Errorf("unknown record type %q", rec.Type)
		}
	}
	if err := scanner.Err(); err != nil {
		return snap, err
	}
	if !seenMeta {
		return snap, fmt.Errorf("missing meta record")
	}
	// Restore canonical ID order (T1, T2, ...) so Snapshot validation matches.
	slices.SortFunc(snap.Tasks, func(a, b *Task) int {
		na, nb := 0, 0
		fmt.Sscanf(a.ID, "T%d", &na)
		fmt.Sscanf(b.ID, "T%d", &nb)
		return na - nb
	})
	if _, err := snap.project(); err != nil {
		return snap, err
	}
	return snap, nil
}

type TemplateTask struct {
	Key       string   `json:"key"`
	Title     string   `json:"title"`
	Priority  string   `json:"priority"`
	Weight    float64  `json:"weight"`
	Milestone bool     `json:"milestone,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	Check     string   `json:"check,omitempty"`
	Parent    string   `json:"parent,omitempty"`
	After     []string `json:"after,omitempty"`
}

func (a *App) gitStateAndTemplateCommands(root *cobra.Command) {
	// Beads-inspired deterministic JSONL export/import for Git-tracked task diffs.
	jsonlGrp := &cobra.Command{Use: "jsonl", Short: "Export or import Git-friendly sorted JSONL task logs"}
	root.AddCommand(jsonlGrp)
	expCmd := a.projectCommand(jsonlGrp, "export", "Write deterministic task JSONL (excludes private data)", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		data, err := exportJSONL(p)
		if err != nil {
			return err
		}
		outPath, _ := c.Flags().GetString("out")
		if outPath == "" {
			if p.Root == "" {
				return fmt.Errorf("specify --out FILE for a folderless project")
			}
			outPath = filepath.Join(p.Root, ".siltpm", "tasks.jsonl")
		}
		if err = os.MkdirAll(filepath.Dir(outPath), 0700); err != nil {
			return err
		}
		if err = os.WriteFile(outPath, data, 0600); err != nil {
			return err
		}
		return a.out(outPath, "Exported JSONL · %s (%d tasks)", outPath, len(p.Tasks))
	})
	expCmd.Flags().String("out", "", "Output path (default: .siltpm/tasks.jsonl)")

	impCmd := &cobra.Command{Use: "import [FILE]", Short: "Preview or import a deterministic JSONL project file", Args: cobra.MaximumNArgs(1), RunE: func(c *cobra.Command, args []string) error {
		path := filepath.Join(a.cwd, ".siltpm", "tasks.jsonl")
		if len(args) > 0 {
			path = args[0]
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		snap, err := decodeJSONL(raw)
		if err != nil {
			return err
		}
		p, err := snap.project()
		if err != nil {
			return err
		}
		ps, err := a.projects()
		if err != nil {
			return err
		}
		for _, other := range ps {
			if other.ID == p.ID {
				local, _ := exportJSONL(other)
				incoming, _ := exportJSONL(p)
				if bytes.Equal(local, incoming) {
					return a.out(p.ID, "Already up to date · %s", p.Name)
				}
				return fail(4, "project %s has different local state; refusing to overwrite", p.Name)
			}
		}
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return a.out(snap, "Preview · %s · %d tasks · %d entries\nPass --yes to import.", p.Name, len(p.Tasks), len(p.Entries))
		}
		if err = a.save(p, "Imported JSONL snapshot", nil); err != nil {
			return err
		}
		return a.out(p.ID, "Imported %s", p.Name)
	}}
	impCmd.Flags().Bool("yes", false, "Confirm import")
	jsonlGrp.AddCommand(impCmd)

	// Reusable task-graph templates stored in SQLite.
	tplGrp := &cobra.Command{Use: "template", Short: "Save, list, apply, or remove reusable task templates"}
	root.AddCommand(tplGrp)
	tplGrp.AddCommand(&cobra.Command{Use: "list", Short: "List saved templates", Args: cobra.NoArgs, RunE: func(c *cobra.Command, args []string) error {
		rows, err := a.db.Query("SELECT name,body,updated FROM templates ORDER BY name")
		if err != nil {
			return err
		}
		defer rows.Close()
		var out []map[string]any
		var lines []string
		for rows.Next() {
			var name, body, updated string
			if err = rows.Scan(&name, &body, &updated); err != nil {
				return err
			}
			var items []TemplateTask
			_ = json.Unmarshal([]byte(body), &items)
			out = append(out, map[string]any{"name": name, "tasks": len(items), "updated": updated})
			lines = append(lines, fmt.Sprintf("%-20s %d tasks  (%s)", name, len(items), updated))
		}
		if len(lines) == 0 {
			lines = append(lines, "No templates saved yet. Save one with: siltpm template save NAME")
		}
		return a.out(out, "%s", strings.Join(lines, "\n"))
	}})
	a.projectCommand(tplGrp, "save NAME", "Save the current project's task graph as a reusable template", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		name := strings.TrimSpace(args[0])
		if !validAlias.MatchString(name) {
			return fmt.Errorf("use letters, digits, - or _ for template name")
		}
		items := make([]TemplateTask, 0, len(p.Tasks))
		for _, t := range p.Tasks {
			if t.Deleted != nil {
				continue
			}
			items = append(items, TemplateTask{
				Key: t.ID, Title: t.Title, Priority: t.Priority, Weight: t.Weight,
				Milestone: t.Milestone, Tags: slices.Clone(t.Tags), Check: t.Check,
				Parent: t.Parent, After: slices.Clone(t.After),
			})
		}
		if len(items) == 0 {
			return fmt.Errorf("project has no tasks to save")
		}
		body, err := json.Marshal(items)
		if err != nil {
			return err
		}
		now := time.Now().UTC().Format(time.RFC3339)
		_, err = a.db.Exec("INSERT INTO templates(name,body,updated) VALUES (?,?,?) ON CONFLICT(name) DO UPDATE SET body=excluded.body,updated=excluded.updated", name, string(body), now)
		if err != nil {
			return err
		}
		return a.out(name, "Saved template %q (%d tasks)", name, len(items))
	})
	applyCmd := a.projectCommand(tplGrp, "apply NAME", "Append a saved template's tasks with remapped dependencies", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		var body []byte
		if err := a.db.QueryRow("SELECT body FROM templates WHERE name=?", args[0]).Scan(&body); err != nil {
			return fail(3, "template %q not found", args[0])
		}
		var items []TemplateTask
		if err := json.Unmarshal(body, &items); err != nil {
			return err
		}
		if dry, _ := c.Flags().GetBool("dry-run"); dry {
			return a.out(items, "Preview · would add %d tasks from template %q", len(items), args[0])
		}
		idMap := map[string]string{}
		created := make([]*Task, 0, len(items))
		for _, it := range items {
			t := p.add(it.Title)
			t.Priority = it.Priority
			if t.Priority == "" {
				t.Priority = "normal"
			}
			t.Weight = it.Weight
			if t.Weight <= 0 {
				t.Weight = 1
			}
			t.Milestone = it.Milestone
			t.Tags = slices.Clone(it.Tags)
			t.Check = it.Check
			t.UID = uuid.NewString()
			idMap[it.Key] = t.ID
			created = append(created, t)
		}
		for i, it := range items {
			if it.Parent != "" {
				created[i].Parent = idMap[it.Parent]
			}
			for _, dep := range it.After {
				if mapped := idMap[dep]; mapped != "" {
					created[i].After = append(created[i].After, mapped)
				}
			}
		}
		p.byID = nil
		return a.change(p, fmt.Sprintf("Applied template %s (%d tasks)", args[0], len(created)), created)
	})
	applyCmd.Flags().Bool("dry-run", false, "Preview without modifying the project")
	tplGrp.AddCommand(&cobra.Command{Use: "remove NAME", Short: "Delete a saved template", Args: cobra.ExactArgs(1), RunE: func(c *cobra.Command, args []string) error {
		res, err := a.db.Exec("DELETE FROM templates WHERE name=?", args[0])
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fail(3, "template %q not found", args[0])
		}
		return a.out(args[0], "Removed template %q", args[0])
	}})

	// Environment & database health diagnostics.
	root.AddCommand(&cobra.Command{Use: "doctor", Short: "Check database integrity, adapters, Git, and Docker readiness", Args: cobra.NoArgs, RunE: func(c *cobra.Command, args []string) error {
		var integrity string
		if err := a.db.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil {
			return err
		}
		var projects, outboxPending int
		_ = a.db.QueryRow("SELECT count(*) FROM projects").Scan(&projects)
		_ = a.db.QueryRow("SELECT count(*) FROM outbox WHERE state='pending'").Scan(&outboxPending)
		adapters := map[string]string{}
		for _, bin := range []string{"claude", "codex", "agy", "opencode", "git"} {
			if path, err := exec.LookPath(bin); err == nil {
				adapters[bin] = path
			} else {
				adapters[bin] = "missing"
			}
		}
		if custom := os.Getenv("SILTPM_CUSTOM_AGENT"); custom != "" {
			adapters["custom"] = custom
		} else {
			adapters["custom"] = "not configured"
		}
		dockerSt, _ := checkDocker(c.Context())
		report := map[string]any{
			"version":        version,
			"db_path":        filepath.Join(a.home, "siltpm.db"),
			"integrity":      integrity,
			"projects":       projects,
			"outbox_pending": outboxPending,
			"tools":          adapters,
			"docker_sandbox": dockerSt,
		}
		var lines []string
		lines = append(lines, fmt.Sprintf("Silt %s  ·  DB %s  ·  %d projects  ·  %d pending outbox", version, integrity, projects, outboxPending))
		for _, k := range []string{"claude", "codex", "agy", "opencode", "custom", "git"} {
			lines = append(lines, fmt.Sprintf("  %-10s %s", k, adapters[k]))
		}
		if dockerSt.Available {
			lines = append(lines, "  docker     ready ("+dockerSt.Version+")")
		} else {
			lines = append(lines, "  docker     unavailable (sandbox fails closed)")
		}
		return a.out(report, "%s", strings.Join(lines, "\n"))
	}})
}
