package siltpm

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
)

const vcsMaxFileSize = 10 << 20 // 10 MiB per tracked file blob

// vcsSnapshot is an immutable content-addressed snapshot of the project tree,
// linked directly to a Silt task and agent actor without needing Git commits.
type vcsSnapshot struct {
	ID      string            `json:"id"`
	Parent  string            `json:"parent,omitempty"`
	Branch  string            `json:"branch"`
	Task    string            `json:"task,omitempty"`
	Agent   string            `json:"agent,omitempty"`
	Message string            `json:"message"`
	At      string            `json:"at"`
	Tree    map[string]string `json:"tree"` // slash-separated relpath -> sha256 hex
}

type vcsOp struct {
	At      string `json:"at"`
	Action  string `json:"action"`
	Branch  string `json:"branch,omitempty"`
	SnapID  string `json:"snap_id,omitempty"`
	Details string `json:"details,omitempty"`
}

func vcsDir(root string) string { return filepath.Join(root, ".siltpm", "vcs") }

func vcsInit(root string) error {
	base := vcsDir(root)
	for _, sub := range []string{"objects", "snapshots", "refs"} {
		if err := os.MkdirAll(filepath.Join(base, sub), 0700); err != nil {
			return err
		}
	}
	headPath := filepath.Join(base, "HEAD")
	if _, err := os.Stat(headPath); os.IsNotExist(err) {
		return os.WriteFile(headPath, []byte("main\n"), 0600)
	}
	return nil
}

func vcsHead(root string) (string, error) {
	b, err := os.ReadFile(filepath.Join(vcsDir(root), "HEAD"))
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(string(b))
	if name == "" {
		name = "main"
	}
	return name, nil
}

func vcsRefPath(root, branch string) (string, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" || strings.Contains(branch, "..") || strings.ContainsAny(branch, "\\:*?\"<>| \t\r\n") || strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") {
		return "", fmt.Errorf("invalid branch name %q", branch)
	}
	return filepath.Join(vcsDir(root), "refs", filepath.FromSlash(branch)), nil
}

func vcsBranchTip(root, branch string) string {
	p, err := vcsRefPath(root, branch)
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func vcsSetBranchTip(root, branch, snapID string) error {
	p, err := vcsRefPath(root, branch)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(snapID+"\n"), 0600)
}

func vcsAppendOp(root string, op vcsOp) {
	op.At = time.Now().UTC().Format(time.RFC3339Nano)
	data, err := json.Marshal(op)
	if err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(vcsDir(root), "oplog.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(data, '\n'))
}

func vcsWriteBlob(root string, data []byte) (string, error) {
	sum := sha256.Sum256(data)
	h := hex.EncodeToString(sum[:])
	dir := filepath.Join(vcsDir(root), "objects", h[:2])
	dst := filepath.Join(dir, h[2:])
	if _, err := os.Stat(dst); err == nil {
		return h, nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return h, os.WriteFile(dst, data, 0600)
}

func vcsReadBlob(root, h string) ([]byte, error) {
	if len(h) != 64 {
		return nil, fmt.Errorf("invalid blob hash %q", h)
	}
	return os.ReadFile(filepath.Join(vcsDir(root), "objects", h[:2], h[2:]))
}

func vcsShouldSkip(rel string) bool {
	slash := filepath.ToSlash(rel)
	parts := strings.Split(slash, "/")
	if len(parts) == 0 {
		return false
	}
	switch parts[0] {
	case ".git", ".siltpm", ".silt", "node_modules", "dist":
		return true
	}
	base := parts[len(parts)-1]
	if strings.HasSuffix(base, ".db") || strings.HasSuffix(base, ".db-shm") || strings.HasSuffix(base, ".db-wal") {
		return true
	}
	return false
}

// vcsScanTree hashes all eligible regular files inside root without modifying disk.
// When writeBlobs is true, blobs are persisted into .siltpm/vcs/objects/.
func vcsScanTree(root string, writeBlobs bool) (map[string]string, error) {
	tree := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == "." {
			return err
		}
		slash := filepath.ToSlash(rel)
		if vcsShouldSkip(slash) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > vcsMaxFileSize {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if writeBlobs {
			h, err := vcsWriteBlob(root, data)
			if err != nil {
				return err
			}
			tree[slash] = h
		} else {
			sum := sha256.Sum256(data)
			tree[slash] = hex.EncodeToString(sum[:])
		}
		return nil
	})
	return tree, err
}

func vcsCreateSnapshot(root, branch, taskID, agent, message string) (vcsSnapshot, error) {
	if err := vcsInit(root); err != nil {
		return vcsSnapshot{}, err
	}
	if branch == "" {
		var err error
		branch, err = vcsHead(root)
		if err != nil {
			return vcsSnapshot{}, err
		}
	}
	tree, err := vcsScanTree(root, true)
	if err != nil {
		return vcsSnapshot{}, err
	}
	parent := vcsBranchTip(root, branch)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	rawID := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%s|%s|%v", branch, parent, taskID, agent, now, tree)))
	id := "s" + hex.EncodeToString(rawID[:])[:11]
	snap := vcsSnapshot{
		ID: id, Parent: parent, Branch: branch, Task: taskID,
		Agent: agent, Message: strings.TrimSpace(message), At: now, Tree: tree,
	}
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return vcsSnapshot{}, err
	}
	if err = os.WriteFile(filepath.Join(vcsDir(root), "snapshots", id+".json"), data, 0600); err != nil {
		return vcsSnapshot{}, err
	}
	if err = vcsSetBranchTip(root, branch, id); err != nil {
		return vcsSnapshot{}, err
	}
	vcsAppendOp(root, vcsOp{Action: "save", Branch: branch, SnapID: id, Details: snap.Message})
	return snap, nil
}

func vcsLoadSnapshot(root, id string) (vcsSnapshot, error) {
	var snap vcsSnapshot
	id = strings.TrimSpace(id)
	if id == "" || strings.ContainsAny(id, "/\\..") {
		return snap, fail(3, "invalid snapshot ID %q", id)
	}
	// Accept exact ID or branch tip name.
	path := filepath.Join(vcsDir(root), "snapshots", id+".json")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if tip := vcsBranchTip(root, id); tip != "" {
			path = filepath.Join(vcsDir(root), "snapshots", tip+".json")
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return snap, fail(3, "snapshot %q not found", id)
	}
	if err = json.Unmarshal(data, &snap); err != nil {
		return snap, err
	}
	return snap, nil
}

func vcsListSnapshots(root, branch, taskID string, limit int) ([]vcsSnapshot, error) {
	dir := filepath.Join(vcsDir(root), "snapshots")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return []vcsSnapshot{}, nil
	}
	if err != nil {
		return nil, err
	}
	var all []vcsSnapshot
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var s vcsSnapshot
		if json.Unmarshal(data, &s) != nil {
			continue
		}
		if branch != "" && s.Branch != branch {
			continue
		}
		if taskID != "" && !strings.EqualFold(s.Task, taskID) {
			continue
		}
		all = append(all, s)
	}
	slices.SortFunc(all, func(a, b vcsSnapshot) int { return strings.Compare(b.At, a.At) })
	if limit > 0 && len(all) > limit {
		all = all[:limit]
	}
	return all, nil
}

type vcsDiffResult struct {
	From     string   `json:"from"`
	To       string   `json:"to"`
	Added    []string `json:"added"`
	Modified []string `json:"modified"`
	Deleted  []string `json:"deleted"`
	Lines    []string `json:"lines,omitempty"`
}

func vcsCompareTrees(fromTree, toTree map[string]string) vcsDiffResult {
	d := vcsDiffResult{Added: []string{}, Modified: []string{}, Deleted: []string{}}
	for path, h := range toTree {
		old, ok := fromTree[path]
		if !ok {
			d.Added = append(d.Added, path)
		} else if old != h {
			d.Modified = append(d.Modified, path)
		}
	}
	for path := range fromTree {
		if _, ok := toTree[path]; !ok {
			d.Deleted = append(d.Deleted, path)
		}
	}
	slices.Sort(d.Added)
	slices.Sort(d.Modified)
	slices.Sort(d.Deleted)
	return d
}

func vcsSimpleLineDiff(path string, before, after []byte) []string {
	if !utf8.Valid(before) || !utf8.Valid(after) || bytes.IndexByte(before, 0) >= 0 || bytes.IndexByte(after, 0) >= 0 {
		return []string{"  (binary file changed)"}
	}
	bl := strings.Split(strings.ReplaceAll(string(before), "\r\n", "\n"), "\n")
	al := strings.Split(strings.ReplaceAll(string(after), "\r\n", "\n"), "\n")
	var out []string
	maxLen := max(len(bl), len(al))
	changed := 0
	for i := range maxLen {
		var l1, l2 string
		has1, has2 := i < len(bl), i < len(al)
		if has1 {
			l1 = bl[i]
		}
		if has2 {
			l2 = al[i]
		}
		if has1 && has2 && l1 == l2 {
			continue
		}
		changed++
		if changed > 40 {
			out = append(out, "  ... (diff truncated)")
			break
		}
		if has1 {
			out = append(out, fmt.Sprintf("- %s:%d: %s", path, i+1, l1))
		}
		if has2 {
			out = append(out, fmt.Sprintf("+ %s:%d: %s", path, i+1, l2))
		}
	}
	return out
}

func vcsApplyTree(root string, target map[string]string) error {
	current, err := vcsScanTree(root, false)
	if err != nil {
		return err
	}
	// Remove tracked files that don't exist in target.
	for rel := range current {
		if _, keep := target[rel]; !keep {
			full := filepath.Join(root, filepath.FromSlash(rel))
			_ = os.Remove(full)
		}
	}
	// Write target files from content-addressed blobs.
	for rel, h := range target {
		if current[rel] == h {
			continue
		}
		data, err := vcsReadBlob(root, h)
		if err != nil {
			return fmt.Errorf("missing blob for %s: %w", rel, err)
		}
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err = os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			return err
		}
		if err = os.WriteFile(full, data, 0644); err != nil {
			return err
		}
	}
	return nil
}

func vcsListBranches(root string) ([]string, error) {
	refsDir := filepath.Join(vcsDir(root), "refs")
	var out []string
	err := filepath.WalkDir(refsDir, func(path string, d fs.DirEntry, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(refsDir, path)
		if err == nil {
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	slices.Sort(out)
	return out, err
}

func (a *App) vcsCommands(root *cobra.Command) {
	grp := &cobra.Command{Use: "snap", Short: "Built-in agent-native snapshot VCS (no staging, safe undo, task-linked lanes)"}
	root.AddCommand(grp)

	saveCmd := a.projectCommand(grp, "save [MESSAGE]", "Snapshot the current working tree (auto-deduplicated SHA-256 blobs)", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		msg := "snapshot"
		if len(args) > 0 {
			msg = args[0]
		}
		taskID, _ := c.Flags().GetString("task")
		agent, _ := c.Flags().GetString("agent")
		if taskID != "" {
			t := p.task(taskID)
			if t == nil {
				return fail(3, "unknown task %s", taskID)
			}
			taskID = t.ID
		}
		snap, err := vcsCreateSnapshot(p.Root, "", taskID, agent, msg)
		if err != nil {
			return err
		}
		if taskID != "" {
			_, _ = p.record("checkpoint", taskID, fmt.Sprintf("Snapshot %s on %s: %s", snap.ID, snap.Branch, snap.Message), "", false)
			_ = a.save(p, fmt.Sprintf("Snapshot %s (%s)", snap.ID, taskID), nil)
		}
		return a.out(snap, "%s  [%s]  %d files  %s", snap.ID, snap.Branch, len(snap.Tree), snap.Message)
	})
	saveCmd.Flags().String("task", "", "Link snapshot to a task ID (also records a checkpoint)")
	saveCmd.Flags().String("agent", "human", "Actor or agent name (claude, codex, agy, human, etc.)")

	a.projectCommand(grp, "status", "Compare working tree against current snapshot branch tip", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		if err := vcsInit(p.Root); err != nil {
			return err
		}
		branch, err := vcsHead(p.Root)
		if err != nil {
			return err
		}
		tip := vcsBranchTip(p.Root, branch)
		baseTree := map[string]string{}
		if tip != "" {
			s, err := vcsLoadSnapshot(p.Root, tip)
			if err != nil {
				return err
			}
			baseTree = s.Tree
		}
		curTree, err := vcsScanTree(p.Root, false)
		if err != nil {
			return err
		}
		d := vcsCompareTrees(baseTree, curTree)
		d.From = tip
		d.To = "working-tree"
		var lines []string
		tipLabel := tip
		if tipLabel == "" {
			tipLabel = "(no snapshots yet)"
		}
		lines = append(lines, fmt.Sprintf("Branch: %s  ·  Tip: %s", branch, tipLabel))
		for _, f := range d.Added {
			lines = append(lines, "  + "+f)
		}
		for _, f := range d.Modified {
			lines = append(lines, "  ~ "+f)
		}
		for _, f := range d.Deleted {
			lines = append(lines, "  - "+f)
		}
		if len(d.Added)+len(d.Modified)+len(d.Deleted) == 0 {
			lines = append(lines, "  clean (matches tip)")
		}
		return a.out(d, "%s", strings.Join(lines, "\n"))
	})

	logCmd := a.projectCommand(grp, "log", "List snapshots (filter by --branch or --task)", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		branch, _ := c.Flags().GetString("branch")
		taskID, _ := c.Flags().GetString("task")
		limit, _ := c.Flags().GetInt("limit")
		list, err := vcsListSnapshots(p.Root, branch, taskID, limit)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			return a.out([]vcsSnapshot{}, "No snapshots yet. Run: siltpm snap save \"message\"")
		}
		var lines []string
		for _, s := range list {
			meta := s.Branch
			if s.Task != "" {
				meta += " · " + s.Task
			}
			if s.Agent != "" {
				meta += " · " + s.Agent
			}
			lines = append(lines, fmt.Sprintf("%s  [%s]  %d files  %s", s.ID, meta, len(s.Tree), s.Message))
		}
		return a.out(list, "%s", strings.Join(lines, "\n"))
	})
	logCmd.Flags().String("branch", "", "Filter by branch lane")
	logCmd.Flags().String("task", "", "Filter by task ID")
	logCmd.Flags().Int("limit", 25, "Maximum snapshots to list")

	a.projectCommand(grp, "diff [FROM] [TO]", "Diff two snapshots, or tip vs working tree", cobra.MaximumNArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		if err := vcsInit(p.Root); err != nil {
			return err
		}
		branch, _ := vcsHead(p.Root)
		var fromTree, toTree map[string]string
		fromLabel, toLabel := "", "working-tree"
		if len(args) == 0 {
			tip := vcsBranchTip(p.Root, branch)
			fromLabel = tip
			if tip != "" {
				s, err := vcsLoadSnapshot(p.Root, tip)
				if err != nil {
					return err
				}
				fromTree = s.Tree
			}
			var err error
			toTree, err = vcsScanTree(p.Root, false)
			if err != nil {
				return err
			}
		} else {
			s1, err := vcsLoadSnapshot(p.Root, args[0])
			if err != nil {
				return err
			}
			fromLabel = s1.ID
			fromTree = s1.Tree
			if len(args) == 2 {
				s2, err := vcsLoadSnapshot(p.Root, args[1])
				if err != nil {
					return err
				}
				toLabel = s2.ID
				toTree = s2.Tree
			} else {
				toTree, err = vcsScanTree(p.Root, false)
				if err != nil {
					return err
				}
			}
		}
		d := vcsCompareTrees(fromTree, toTree)
		d.From = fromLabel
		d.To = toLabel
		for _, rel := range d.Modified {
			before, err1 := vcsReadBlob(p.Root, fromTree[rel])
			var after []byte
			var err2 error
			if toLabel == "working-tree" {
				after, err2 = os.ReadFile(filepath.Join(p.Root, filepath.FromSlash(rel)))
			} else {
				after, err2 = vcsReadBlob(p.Root, toTree[rel])
			}
			if err1 == nil && err2 == nil {
				d.Lines = append(d.Lines, vcsSimpleLineDiff(rel, before, after)...)
			}
		}
		var lines []string
		lines = append(lines, fmt.Sprintf("Diff %s -> %s  (+%d / ~%d / -%d)", d.From, d.To, len(d.Added), len(d.Modified), len(d.Deleted)))
		for _, f := range d.Added {
			lines = append(lines, "  + "+f)
		}
		for _, f := range d.Modified {
			lines = append(lines, "  ~ "+f)
		}
		for _, f := range d.Deleted {
			lines = append(lines, "  - "+f)
		}
		lines = append(lines, d.Lines...)
		return a.out(d, "%s", strings.Join(lines, "\n"))
	})

	a.projectCommand(grp, "branch [NAME]", "List agent lanes or create/switch to a new lane from current tip", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		if err := vcsInit(p.Root); err != nil {
			return err
		}
		cur, _ := vcsHead(p.Root)
		if len(args) == 0 {
			branches, err := vcsListBranches(p.Root)
			if err != nil {
				return err
			}
			if len(branches) == 0 {
				branches = []string{cur}
			}
			var lines []string
			for _, br := range branches {
				mark := "  "
				if br == cur {
					mark = "* "
				}
				tip := vcsBranchTip(p.Root, br)
				if tip == "" {
					tip = "(empty)"
				}
				lines = append(lines, fmt.Sprintf("%s%-20s %s", mark, br, tip))
			}
			return a.out(map[string]any{"current": cur, "branches": branches}, "%s", strings.Join(lines, "\n"))
		}
		name := args[0]
		if _, err := vcsRefPath(p.Root, name); err != nil {
			return err
		}
		if tip := vcsBranchTip(p.Root, cur); tip != "" && vcsBranchTip(p.Root, name) == "" {
			if err := vcsSetBranchTip(p.Root, name, tip); err != nil {
				return err
			}
		}
		if err := os.WriteFile(filepath.Join(vcsDir(p.Root), "HEAD"), []byte(name+"\n"), 0600); err != nil {
			return err
		}
		vcsAppendOp(p.Root, vcsOp{Action: "branch", Branch: name, SnapID: vcsBranchTip(p.Root, name)})
		return a.out(name, "Switched to lane %s", name)
	})

	switchCmd := a.projectCommand(grp, "switch NAME", "Switch to another lane (auto-snapshots dirty tree first so work is never lost)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		if err := vcsInit(p.Root); err != nil {
			return err
		}
		target := args[0]
		tip := vcsBranchTip(p.Root, target)
		if tip == "" {
			return fail(3, "lane %q has no snapshots yet (create with: siltpm snap branch %s)", target, target)
		}
		cur, _ := vcsHead(p.Root)
		if cur != target {
			if _, err := vcsCreateSnapshot(p.Root, cur, "", "auto", "auto-save before switching to "+target); err != nil {
				return err
			}
		}
		noRestore, _ := c.Flags().GetBool("no-restore")
		if !noRestore {
			snap, err := vcsLoadSnapshot(p.Root, tip)
			if err != nil {
				return err
			}
			if err = vcsApplyTree(p.Root, snap.Tree); err != nil {
				return err
			}
		}
		if err := os.WriteFile(filepath.Join(vcsDir(p.Root), "HEAD"), []byte(target+"\n"), 0600); err != nil {
			return err
		}
		vcsAppendOp(p.Root, vcsOp{Action: "switch", Branch: target, SnapID: tip})
		return a.out(map[string]any{"branch": target, "tip": tip}, "Switched to %s (%s)", target, tip)
	})
	switchCmd.Flags().Bool("no-restore", false, "Move HEAD without rewriting working tree files")

	restoreCmd := a.projectCommand(grp, "restore SNAP_ID", "Restore files from a snapshot (auto-saves a safety snapshot first)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to restore snapshot %s (a safety snapshot is always saved first)", args[0])
		}
		target, err := vcsLoadSnapshot(p.Root, args[0])
		if err != nil {
			return err
		}
		safety, err := vcsCreateSnapshot(p.Root, "", "", "auto", "safety snapshot before restore to "+target.ID)
		if err != nil {
			return err
		}
		if err = vcsApplyTree(p.Root, target.Tree); err != nil {
			return err
		}
		vcsAppendOp(p.Root, vcsOp{Action: "restore", Branch: safety.Branch, SnapID: target.ID, Details: "safety=" + safety.ID})
		return a.out(map[string]any{"restored": target.ID, "safety_snapshot": safety.ID}, "Restored %s (previous state saved as %s)", target.ID, safety.ID)
	})
	restoreCmd.Flags().Bool("yes", false, "Confirm restore")

	a.projectCommand(grp, "oplog", "Inspect the snapshot VCS operation log", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		data, err := os.ReadFile(filepath.Join(vcsDir(p.Root), "oplog.jsonl"))
		if os.IsNotExist(err) {
			return a.out([]vcsOp{}, "No VCS operations yet")
		}
		if err != nil {
			return err
		}
		var ops []vcsOp
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line == "" {
				continue
			}
			var op vcsOp
			if json.Unmarshal([]byte(line), &op) == nil {
				ops = append(ops, op)
			}
		}
		slices.Reverse(ops)
		if len(ops) > 50 {
			ops = ops[:50]
		}
		var lines []string
		for _, op := range ops {
			lines = append(lines, fmt.Sprintf("%s  %-8s %-14s %-12s %s", op.At, op.Action, op.Branch, op.SnapID, op.Details))
		}
		return a.out(ops, "%s", strings.Join(lines, "\n"))
	})

	_ = io.EOF
}
