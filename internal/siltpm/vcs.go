package siltpm

import (
	"bytes"
	"compress/gzip"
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

	"github.com/spf13/cobra"
)

const vcsMaxFileSize = 50 << 20 // 50 MiB per tracked file blob

// vcsSnapshot is an immutable content-addressed snapshot of the project tree,
// linked directly to a Silt task and agent actor without needing Git commits.
type vcsSnapshot struct {
	ID      string            `json:"id"`
	Parent  string            `json:"parent,omitempty"`
	Parents []string          `json:"parents,omitempty"`
	Branch  string            `json:"branch"`
	Task    string            `json:"task,omitempty"`
	Agent   string            `json:"agent,omitempty"`
	Message string            `json:"message"`
	At      string            `json:"at"`
	Tree    map[string]string `json:"tree"`            // slash-separated relpath -> sha256 hex
	Modes   map[string]uint32 `json:"modes,omitempty"` // optional POSIX file modes (e.g., 0755)
}

func (s vcsSnapshot) allParents() []string {
	if len(s.Parents) > 0 {
		return s.Parents
	}
	if s.Parent != "" {
		return []string{s.Parent}
	}
	return nil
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
	return vcsWriteAtomic(p, []byte(snapID+"\n"), 0600)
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

// vcsWriteBlob stores blobs gzip-compressed addressed by the uncompressed SHA-256.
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
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		return "", err
	}
	if err := zw.Close(); err != nil {
		return "", err
	}
	return h, vcsWriteAtomic(dst, buf.Bytes(), 0600)
}

// vcsReadBlob transparently reads both gzip-compressed and legacy raw blobs.
func vcsReadBlob(root, h string) ([]byte, error) {
	if len(h) != 64 {
		return nil, fmt.Errorf("invalid blob hash %q", h)
	}
	raw, err := os.ReadFile(filepath.Join(vcsDir(root), "objects", h[:2], h[2:]))
	if err != nil {
		return nil, err
	}
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		return io.ReadAll(io.LimitReader(zr, vcsMaxFileSize+1))
	}
	return raw, nil
}

func vcsShouldSkip(rel string) bool {
	slash := filepath.ToSlash(rel)
	parts := strings.Split(slash, "/")
	if len(parts) == 0 {
		return false
	}
	switch parts[0] {
	case ".git", ".siltpm", ".silt":
		return true
	}
	base := parts[len(parts)-1]
	if strings.HasSuffix(base, ".db") || strings.HasSuffix(base, ".db-shm") || strings.HasSuffix(base, ".db-wal") {
		return true
	}
	return false
}

// vcsScanTreeWithModes hashes eligible regular files respecting built-in
// exclusions plus nested .gitignore and .siltpmignore rules, capturing mode bits.
func vcsScanTreeWithModes(root string, writeBlobs bool) (map[string]string, map[string]uint32, error) {
	ig := loadVCSIgnore(root)
	tree := map[string]string{}
	modes := map[string]uint32{}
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
		if d.IsDir() {
			if ig.match(slash, true) {
				return filepath.SkipDir
			}
			// Load nested ignore rules scoped to this directory.
			ig.loadDir(root, slash)
			return nil
		}
		if ig.match(slash, false) {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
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
		if perm := info.Mode().Perm(); perm&0111 != 0 {
			modes[slash] = uint32(perm)
		}
		return nil
	})
	return tree, modes, err
}

func vcsScanTree(root string, writeBlobs bool) (map[string]string, error) {
	tree, _, err := vcsScanTreeWithModes(root, writeBlobs)
	return tree, err
}

func vcsSaveSnapshotObj(root string, branch string, parents []string, taskID, agent, message string, tree map[string]string, modes map[string]uint32) (vcsSnapshot, error) {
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
	parent := ""
	if len(parents) > 0 {
		parent = parents[0]
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	rawID := sha256.Sum256([]byte(fmt.Sprintf("%s|%v|%s|%s|%s|%v", branch, parents, taskID, agent, now, tree)))
	id := "s" + hex.EncodeToString(rawID[:])[:11]
	snap := vcsSnapshot{
		ID: id, Parent: parent, Parents: parents, Branch: branch,
		Task: taskID, Agent: agent, Message: strings.TrimSpace(message), At: now, Tree: tree, Modes: modes,
	}
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return vcsSnapshot{}, err
	}
	if err = vcsWriteAtomic(filepath.Join(vcsDir(root), "snapshots", id+".json"), data, 0600); err != nil {
		return vcsSnapshot{}, err
	}
	if err = vcsSetBranchTip(root, branch, id); err != nil {
		return vcsSnapshot{}, err
	}
	return snap, nil
}

func vcsCreateSnapshot(root, branch, taskID, agent, message string) (vcsSnapshot, error) {
	var snap vcsSnapshot
	err := vcsWithLock(root, func() error {
		return vcsCreateSnapshotLocked(root, branch, taskID, agent, message, &snap)
	})
	return snap, err
}

func vcsCreateSnapshotLocked(root, branch, taskID, agent, message string, out *vcsSnapshot) error {
	if err := vcsInit(root); err != nil {
		return err
	}
	if branch == "" {
		var err error
		branch, err = vcsHead(root)
		if err != nil {
			return err
		}
	}
	tree, modes, err := vcsScanTreeWithModes(root, true)
	if err != nil {
		return err
	}
	var parents []string
	if tip := vcsBranchTip(root, branch); tip != "" {
		parents = []string{tip}
	}
	snap, err := vcsSaveSnapshotObj(root, branch, parents, taskID, agent, message, tree, modes)
	if err != nil {
		return err
	}
	vcsAppendOp(root, vcsOp{Action: "save", Branch: branch, SnapID: snap.ID, Details: snap.Message})
	*out = snap
	return nil
}

// vcsAutoSnapshot quietly captures a recovery point around agent delegation/approval.
func vcsAutoSnapshot(root, taskID, agent, message string) {
	if root == "" {
		return
	}
	_, _ = vcsCreateSnapshot(root, "", taskID, agent, message)
}

func vcsLoadSnapshot(root, id string) (vcsSnapshot, error) {
	var snap vcsSnapshot
	id = strings.TrimSpace(id)
	if id == "" || strings.Contains(id, "..") || strings.ContainsRune(id, '\\') {
		return snap, fail(3, "invalid snapshot ID %q", id)
	}
	// Resolve branch lane names (including slashes like agent/feat) before snapshot IDs.
	var path string
	if tip := vcsBranchTip(root, id); tip != "" {
		path = filepath.Join(vcsDir(root), "snapshots", tip+".json")
	} else {
		if strings.ContainsRune(id, '/') {
			return snap, fail(3, "lane or snapshot %q not found", id)
		}
		path = filepath.Join(vcsDir(root), "snapshots", id+".json")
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

// vcsFindLCA finds the most recent common ancestor snapshot between two tips.
func vcsFindLCA(root, aID, bID string) (string, error) {
	ancA := map[string]bool{}
	queue := []string{aID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == "" || ancA[cur] {
			continue
		}
		ancA[cur] = true
		s, err := vcsLoadSnapshot(root, cur)
		if err != nil {
			continue
		}
		queue = append(queue, s.allParents()...)
	}
	visited := map[string]bool{}
	queue = []string{bID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == "" || visited[cur] {
			continue
		}
		if ancA[cur] {
			return cur, nil
		}
		visited[cur] = true
		s, err := vcsLoadSnapshot(root, cur)
		if err != nil {
			continue
		}
		queue = append(queue, s.allParents()...)
	}
	return "", nil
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
	Patch    string   `json:"patch,omitempty"`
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

func vcsBuildPatch(root string, fromTree, toTree map[string]string, toLabel string) (vcsDiffResult, error) {
	d := vcsCompareTrees(fromTree, toTree)
	paths := append(slices.Clone(d.Added), d.Modified...)
	paths = append(paths, d.Deleted...)
	slices.Sort(paths)
	var patch strings.Builder
	for _, rel := range paths {
		var before, after []byte
		if h, ok := fromTree[rel]; ok {
			b, err := vcsReadBlob(root, h)
			if err != nil {
				return d, err
			}
			before = b
		}
		if h, ok := toTree[rel]; ok {
			if toLabel == "working-tree" {
				b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
				if err != nil {
					return d, err
				}
				after = b
			} else {
				b, err := vcsReadBlob(root, h)
				if err != nil {
					return d, err
				}
				after = b
			}
		}
		patch.WriteString(vcsUnifiedDiff(rel, before, after, true))
	}
	d.Patch = patch.String()
	return d, nil
}

func vcsApplyTreeWithModes(root string, target map[string]string, modes map[string]uint32) error {
	current, err := vcsScanTree(root, false)
	if err != nil {
		return err
	}
	for rel := range current {
		if _, keep := target[rel]; !keep {
			_ = os.Remove(filepath.Join(root, filepath.FromSlash(rel)))
		}
	}
	for rel, h := range target {
		perm := os.FileMode(0644)
		if m, ok := modes[rel]; ok && m != 0 {
			perm = os.FileMode(m)
		}
		if current[rel] == h {
			if perm&0111 != 0 {
				_ = os.Chmod(filepath.Join(root, filepath.FromSlash(rel)), perm)
			}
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
		if err = vcsWriteAtomic(full, data, perm); err != nil {
			return err
		}
	}
	return nil
}

func vcsApplyTree(root string, target map[string]string) error {
	return vcsApplyTreeWithModes(root, target, nil)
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

func vcsResolveDiffTrees(root string, args []string) (map[string]string, map[string]string, string, string, error) {
	branch, _ := vcsHead(root)
	var fromTree, toTree map[string]string
	fromLabel, toLabel := "", "working-tree"
	if len(args) == 0 {
		tip := vcsBranchTip(root, branch)
		fromLabel = tip
		if tip != "" {
			s, err := vcsLoadSnapshot(root, tip)
			if err != nil {
				return nil, nil, "", "", err
			}
			fromTree = s.Tree
		}
		var err error
		toTree, err = vcsScanTree(root, false)
		return fromTree, toTree, fromLabel, toLabel, err
	}
	s1, err := vcsLoadSnapshot(root, args[0])
	if err != nil {
		return nil, nil, "", "", err
	}
	fromLabel = s1.ID
	fromTree = s1.Tree
	if len(args) == 2 {
		s2, err := vcsLoadSnapshot(root, args[1])
		if err != nil {
			return nil, nil, "", "", err
		}
		toLabel = s2.ID
		toTree = s2.Tree
	} else {
		toTree, err = vcsScanTree(root, false)
		if err != nil {
			return nil, nil, "", "", err
		}
	}
	return fromTree, toTree, fromLabel, toLabel, nil
}

func (a *App) vcsCommands(root *cobra.Command) {
	grp := &cobra.Command{Use: "snap", Short: "Built-in agent-native snapshot VCS (no staging, 3-way merge, safe undo, task-linked lanes)"}
	root.AddCommand(grp)

	saveCmd := a.projectCommand(grp, "save [MESSAGE]", "Snapshot the working tree (gzip-compressed SHA-256 blobs, respects .gitignore/.siltpmignore)", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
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
		tipLabel := tip
		if tipLabel == "" {
			tipLabel = "(no snapshots yet)"
		}
		lines := []string{fmt.Sprintf("Branch: %s  ·  Tip: %s", branch, tipLabel)}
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
			if len(s.allParents()) > 1 {
				meta += " · merge"
			}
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

	a.projectCommand(grp, "diff [FROM] [TO]", "Show unified LCS diff between snapshots or tip vs working tree", cobra.MaximumNArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		if err := vcsInit(p.Root); err != nil {
			return err
		}
		fromTree, toTree, fromLabel, toLabel, err := vcsResolveDiffTrees(p.Root, args)
		if err != nil {
			return err
		}
		d, err := vcsBuildPatch(p.Root, fromTree, toTree, toLabel)
		if err != nil {
			return err
		}
		d.From = fromLabel
		d.To = toLabel
		lines := []string{fmt.Sprintf("Diff %s -> %s  (+%d / ~%d / -%d)", d.From, d.To, len(d.Added), len(d.Modified), len(d.Deleted))}
		if d.Patch != "" {
			lines = append(lines, strings.TrimRight(d.Patch, "\n"))
		}
		return a.out(d, "%s", strings.Join(lines, "\n"))
	})

	patchCmd := a.projectCommand(grp, "patch [FROM] [TO]", "Export a clean Git-compatible unified diff patch", cobra.MaximumNArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		if err := vcsInit(p.Root); err != nil {
			return err
		}
		fromTree, toTree, fromLabel, toLabel, err := vcsResolveDiffTrees(p.Root, args)
		if err != nil {
			return err
		}
		d, err := vcsBuildPatch(p.Root, fromTree, toTree, toLabel)
		if err != nil {
			return err
		}
		d.From = fromLabel
		d.To = toLabel
		outFile, _ := c.Flags().GetString("out")
		if outFile != "" {
			if err = os.WriteFile(outFile, []byte(d.Patch), 0644); err != nil {
				return err
			}
			return a.out(map[string]any{"out": outFile, "bytes": len(d.Patch)}, "Wrote patch %s (%d bytes)", outFile, len(d.Patch))
		}
		return a.out(d, "%s", strings.TrimRight(d.Patch, "\n"))
	})
	patchCmd.Flags().String("out", "", "Write unified patch to a file")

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

	switchCmd := a.projectCommand(grp, "switch NAME", "Switch to another lane (auto-snapshots dirty tree first)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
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

	mergeCmd := a.projectCommand(grp, "merge LANE", "3-way merge another lane into the current lane (inserts conflict markers on overlaps)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		if err := vcsInit(p.Root); err != nil {
			return err
		}
		cur, err := vcsHead(p.Root)
		if err != nil {
			return err
		}
		otherName := args[0]
		if otherName == cur {
			return fail(2, "cannot merge lane %q into itself", cur)
		}
		theirs, err := vcsLoadSnapshot(p.Root, otherName)
		if err != nil {
			return err
		}
		// Auto-save current working tree so dirty edits participate safely.
		ours, err := vcsCreateSnapshot(p.Root, cur, "", "auto", "auto-save before merge from "+otherName)
		if err != nil {
			return err
		}
		lcaID, err := vcsFindLCA(p.Root, ours.ID, theirs.ID)
		if err != nil {
			return err
		}
		baseTree := map[string]string{}
		if lcaID != "" {
			if base, err := vcsLoadSnapshot(p.Root, lcaID); err == nil {
				baseTree = base.Tree
			}
		}
		allPaths := map[string]bool{}
		for _, tr := range []map[string]string{baseTree, ours.Tree, theirs.Tree} {
			for k := range tr {
				allPaths[k] = true
			}
		}
		paths := make([]string, 0, len(allPaths))
		for k := range allPaths {
			paths = append(paths, k)
		}
		slices.Sort(paths)

		mergedTree := map[string]string{}
		var conflicts []string
		for _, rel := range paths {
			bh, inB := baseTree[rel]
			oh, inO := ours.Tree[rel]
			th, inT := theirs.Tree[rel]
			if oh == th {
				if inO {
					mergedTree[rel] = oh
				}
				continue
			}
			if oh == bh && inO == inB {
				if inT {
					mergedTree[rel] = th
				}
				continue
			}
			if th == bh && inT == inB {
				if inO {
					mergedTree[rel] = oh
				}
				continue
			}
			// Modify vs delete conflict.
			if !inO || !inT {
				conflicts = append(conflicts, rel)
				if inO {
					mergedTree[rel] = oh
				} else if inT {
					mergedTree[rel] = th
				}
				continue
			}
			var bBytes, oBytes, tBytes []byte
			if inB {
				bBytes, _ = vcsReadBlob(p.Root, bh)
			}
			oBytes, err = vcsReadBlob(p.Root, oh)
			if err != nil {
				return err
			}
			tBytes, err = vcsReadBlob(p.Root, th)
			if err != nil {
				return err
			}
			merged, hasConflict := merge3Text(bBytes, oBytes, tBytes, cur, otherName)
			if hasConflict {
				conflicts = append(conflicts, rel)
			}
			mh, err := vcsWriteBlob(p.Root, merged)
			if err != nil {
				return err
			}
			mergedTree[rel] = mh
		}
		if err = vcsApplyTree(p.Root, mergedTree); err != nil {
			return err
		}
		if len(conflicts) > 0 {
			vcsAppendOp(p.Root, vcsOp{Action: "merge-conflict", Branch: cur, SnapID: theirs.ID, Details: strings.Join(conflicts, ",")})
			return fail(4, "merge conflict in %d file(s): %s (resolve conflict markers and run siltpm snap save)", len(conflicts), strings.Join(conflicts, ", "))
		}
		agent, _ := c.Flags().GetString("agent")
		mergeSnap, err := vcsSaveSnapshotObj(p.Root, cur, []string{ours.ID, theirs.ID}, "", agent, fmt.Sprintf("merge %s into %s", otherName, cur), mergedTree, ours.Modes)
		if err != nil {
			return err
		}
		vcsAppendOp(p.Root, vcsOp{Action: "merge", Branch: cur, SnapID: mergeSnap.ID, Details: "merged " + otherName})
		return a.out(mergeSnap, "Merged %s into %s -> %s (clean)", otherName, cur, mergeSnap.ID)
	})
	mergeCmd.Flags().String("agent", "human", "Actor recording the merge")

	restoreCmd := a.projectCommand(grp, "restore SNAP_ID", "Restore all or selected --file paths from a snapshot (auto-saves safety snapshot first)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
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
		files, _ := c.Flags().GetStringSlice("file")
		if len(files) > 0 {
			for _, f := range files {
				slash := filepath.ToSlash(filepath.Clean(f))
				if !filepath.IsLocal(f) {
					return fmt.Errorf("invalid path %q", f)
				}
				h, ok := target.Tree[slash]
				if !ok {
					_ = os.Remove(filepath.Join(p.Root, filepath.FromSlash(slash)))
					continue
				}
				data, err := vcsReadBlob(p.Root, h)
				if err != nil {
					return err
				}
				full := filepath.Join(p.Root, filepath.FromSlash(slash))
				if err = os.MkdirAll(filepath.Dir(full), 0755); err != nil {
					return err
				}
				if err = os.WriteFile(full, data, 0644); err != nil {
					return err
				}
			}
			vcsAppendOp(p.Root, vcsOp{Action: "restore", Branch: safety.Branch, SnapID: target.ID, Details: "files=" + strings.Join(files, ",") + " safety=" + safety.ID})
			return a.out(map[string]any{"restored": target.ID, "files": files, "safety_snapshot": safety.ID}, "Restored %d file(s) from %s (safety: %s)", len(files), target.ID, safety.ID)
		}
		if err = vcsApplyTreeWithModes(p.Root, target.Tree, target.Modes); err != nil {
			return err
		}
		vcsAppendOp(p.Root, vcsOp{Action: "restore", Branch: safety.Branch, SnapID: target.ID, Details: "safety=" + safety.ID})
		return a.out(map[string]any{"restored": target.ID, "safety_snapshot": safety.ID}, "Restored %s (previous state saved as %s)", target.ID, safety.ID)
	})
	restoreCmd.Flags().Bool("yes", false, "Confirm restore")
	restoreCmd.Flags().StringSlice("file", nil, "Restore only the specified relative file path(s)")

	gcCmd := a.projectCommand(grp, "gc", "Garbage-collect unreferenced blobs from .siltpm/vcs/objects", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		snaps, err := vcsListSnapshots(p.Root, "", "", 0)
		if err != nil {
			return err
		}
		live := map[string]bool{}
		for _, s := range snaps {
			for _, h := range s.Tree {
				live[h] = true
			}
		}
		objRoot := filepath.Join(vcsDir(p.Root), "objects")
		dry, _ := c.Flags().GetBool("dry-run")
		removed := 0
		var bytesFreed int64
		_ = filepath.WalkDir(objRoot, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(objRoot, path)
			if err != nil {
				return nil
			}
			h := strings.ReplaceAll(filepath.ToSlash(rel), "/", "")
			if len(h) != 64 || live[h] {
				return nil
			}
			if info, err := d.Info(); err == nil {
				bytesFreed += info.Size()
			}
			removed++
			if !dry {
				_ = os.Remove(path)
			}
			return nil
		})
		res := map[string]any{"live_blobs": len(live), "removed_blobs": removed, "bytes_freed": bytesFreed, "dry_run": dry}
		if dry {
			return a.out(res, "GC preview: %d unreferenced blob(s) (%d bytes), %d live", removed, bytesFreed, len(live))
		}
		vcsAppendOp(p.Root, vcsOp{Action: "gc", Details: fmt.Sprintf("removed=%d bytes=%d", removed, bytesFreed)})
		return a.out(res, "GC complete: removed %d blob(s) (%d bytes freed), %d live", removed, bytesFreed, len(live))
	})
	gcCmd.Flags().Bool("dry-run", false, "Report removable blobs without deleting them")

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
			lines = append(lines, fmt.Sprintf("%s  %-14s %-14s %-12s %s", op.At, op.Action, op.Branch, op.SnapID, op.Details))
		}
		return a.out(ops, "%s", strings.Join(lines, "\n"))
	})

	a.vcsExtraCommands(root, grp)
}
