package siltpm

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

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
