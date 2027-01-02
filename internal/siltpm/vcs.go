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
	a.recoveryCommand(grp)
	a.tagCommand(grp)
	a.historyCommands(grp)
	a.attributeCommand(grp)
	a.vcsToolsCommands(grp)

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
		var snap vcsSnapshot
		err := vcsWithLock(p.Root, func() error {
			return saveWithMerge(p.Root, taskID, agent, msg, &snap)
		})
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
		var baseModes map[string]uint32
		if tip != "" {
			s, err := vcsLoadSnapshot(p.Root, tip)
			if err != nil {
				return err
			}
			baseTree = s.Tree
			baseModes = s.Modes
		}
		curTree, curModes, err := vcsScanTreeWithModes(p.Root, false)
		if err != nil {
			return err
		}
		d := vcsCompareModes(baseTree, curTree, baseModes, curModes)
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

	logCmd := a.projectCommand(grp, "log", "List snapshots along the current lane ancestry (use --all for every object)", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		branch, _ := c.Flags().GetString("branch")
		taskID, _ := c.Flags().GetString("task")
		limit, _ := c.Flags().GetInt("limit")
		showAll, _ := c.Flags().GetBool("all")
		var (
			list []vcsSnapshot
			err  error
		)
		if showAll || (branch == "" && taskID != "") {
			list, err = vcsListSnapshots(p.Root, branch, taskID, limit)
		} else {
			target := branch
			if target == "" {
				if err := vcsInit(p.Root); err != nil {
					return err
				}
				target, err = vcsHead(p.Root)
				if err != nil {
					return err
				}
			}
			list, err = vcsListAncestry(p.Root, target, taskID, limit)
		}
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
	logCmd.Flags().String("branch", "", "Walk ancestry of a specific branch lane (or filter with --all)")
	logCmd.Flags().String("task", "", "Filter by task ID (searches all lanes unless --branch is set)")
	logCmd.Flags().Int("limit", 25, "Maximum snapshots to list")
	logCmd.Flags().Bool("all", false, "Include every immutable snapshot object in the store (pre-amend/squash)")

	a.projectCommand(grp, "diff [FROM] [TO]", "Show unified LCS diff between snapshots or tip vs working tree", cobra.MaximumNArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		if err := vcsInit(p.Root); err != nil {
			return err
		}
		d, err := vcsResolvePatch(p.Root, args)
		if err != nil {
			return err
		}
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
		d, err := vcsResolvePatch(p.Root, args)
		if err != nil {
			return err
		}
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

	branchCmd := a.projectCommand(grp, "branch [NAME]", "List agent lanes, create/switch a new lane, or delete with -d", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		if err := vcsInit(p.Root); err != nil {
			return err
		}
		return vcsWithLock(p.Root, func() error {
			del, _ := c.Flags().GetBool("delete")
			if len(args) > 0 {
				if e := noPendingMerge(p.Root); e != nil {
					return e
				}
			}
			forceDel, _ := c.Flags().GetBool("force")
			cur, _ := vcsHead(p.Root)
			if del || forceDel {
				if len(args) != 1 {
					return fail(2, "supply a lane name to delete")
				}
				target := args[0]
				refPath, err := vcsRefPath(p.Root, target)
				if err != nil {
					return err
				}
				if target == cur {
					return fail(4, "cannot delete the active lane %q; switch away first", target)
				}
				if target == "main" && !forceDel {
					return fail(4, "refusing to delete lane %q (pass -D to force)", target)
				}
				tip := vcsBranchTip(p.Root, target)
				if tip == "" {
					return fail(3, "lane %q not found", target)
				}
				headTip := vcsBranchTip(p.Root, cur)
				if !forceDel && headTip != "" && !vcsIsAncestor(p.Root, tip, headTip) {
					return fail(4, "lane %q is not merged into %q (pass -D to force delete)", target, cur)
				}
				if err := os.Remove(refPath); err != nil {
					return err
				}
				vcsAppendOp(p.Root, vcsOp{Action: "branch-delete", Branch: target, SnapID: tip})
				return a.out(map[string]any{"deleted": target, "tip": tip}, "Deleted lane %s (was %s)", target, tip)
			}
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
			tags, err := loadTags(p.Root)
			if err != nil {
				return err
			}
			if _, ok := tags[name]; ok {
				return fail(4, "tag %s already exists", name)
			}
			if name == cur || vcsBranchTip(p.Root, name) != "" {
				return fail(4, "lane %s already exists, use siltpm snap switch %s", name, name)
			}
			if _, err := vcsRefPath(p.Root, name); err != nil {
				return err
			}
			if tip := vcsBranchTip(p.Root, cur); tip != "" && vcsBranchTip(p.Root, name) == "" {
				if err := vcsSetBranchTip(p.Root, name, tip); err != nil {
					return err
				}
			}
			if err := vcsWriteAtomic(filepath.Join(vcsDir(p.Root), "HEAD"), []byte(name+"\n"), 0600); err != nil {
				return err
			}
			vcsAppendOp(p.Root, vcsOp{Action: "branch", Branch: name, SnapID: vcsBranchTip(p.Root, name)})
			return a.out(name, "Switched to lane %s", name)
		})
	})
	branchCmd.Flags().BoolP("delete", "d", false, "Delete a merged lane ref")
	branchCmd.Flags().BoolP("force", "D", false, "Force delete a lane ref even if unmerged")

	switchCmd := a.projectCommand(grp, "switch NAME", "Switch to another lane (auto-snapshots dirty tree first)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		if err := vcsInit(p.Root); err != nil {
			return err
		}
		return vcsWithLock(p.Root, func() error {
			target := args[0]
			tip := vcsBranchTip(p.Root, target)
			if e := noPendingMerge(p.Root); e != nil {
				return e
			}
			if tip == "" {
				return fail(3, "lane %q has no snapshots yet (create with: siltpm snap branch %s)", target, target)
			}
			cur, _ := vcsHead(p.Root)
			if cur == target {
				return a.out(map[string]any{"branch": target, "tip": tip}, "Already on %s", target)
			}
			{
				curTip := vcsBranchTip(p.Root, cur)
				needSave := curTip == ""
				if curTip != "" {
					curTree, curModes, err := vcsScanTreeWithModes(p.Root, false)
					if err != nil {
						return err
					}
					tipSnap, err := vcsLoadSnapshot(p.Root, curTip)
					if err != nil {
						needSave = true
					} else {
						d := vcsCompareModes(tipSnap.Tree, curTree, tipSnap.Modes, curModes)
						needSave = len(d.Added)+len(d.Modified)+len(d.Deleted) > 0
					}
				}
				if needSave {
					if err := vcsCreateSnapshotLocked(p.Root, cur, "", "auto", "auto-save before switching to "+target, &vcsSnapshot{}); err != nil {
						return err
					}
				}
			}
			noRestore, _ := c.Flags().GetBool("no-restore")
			move := func() error { return vcsWriteAtomic(filepath.Join(vcsDir(p.Root), "HEAD"), []byte(target+"\n"), 0600) }
			if !noRestore {
				snap, err := vcsLoadSnapshot(p.Root, tip)
				if err != nil {
					return err
				}
				if err = checkout(p.Root, vcsFilterTreeSparse(snap.Tree, vcsLoadSparse(p.Root)), snap.Modes, move); err != nil {
					return err
				}
			} else if err := move(); err != nil {
				return err
			}
			vcsAppendOp(p.Root, vcsOp{Action: "switch", Branch: target, SnapID: tip})
			return a.out(map[string]any{"branch": target, "tip": tip}, "Switched to %s (%s)", target, tip)
		})
	})
	switchCmd.Flags().Bool("no-restore", false, "Move HEAD without rewriting working tree files")

	mergeCmd := a.projectCommand(grp, "merge LANE", "3-way merge another lane into the current lane (inserts conflict markers on overlaps)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		if err := vcsInit(p.Root); err != nil {
			return err
		}
		otherName := args[0]
		agent, _ := c.Flags().GetString("agent")
		mergeSnap, _, err := vcsMergeLaneIntoCurrent(p.Root, otherName, agent)
		if err != nil {
			return err
		}
		return a.out(mergeSnap, "Merged %s into %s -> %s (clean)", otherName, mergeSnap.Branch, mergeSnap.ID)
	})
	mergeCmd.Flags().String("agent", "human", "Actor recording the merge")

	restoreCmd := a.projectCommand(grp, "restore SNAP_ID", "Restore all or selected --file paths from a snapshot (auto-saves safety snapshot first)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to restore snapshot %s (a safety snapshot is always saved first)", args[0])
		}
		return vcsWithLock(p.Root, func() error {
			target, err := vcsLoadSnapshot(p.Root, args[0])
			if err != nil {
				return err
			}
			var safety vcsSnapshot
			if err = vcsCreateSnapshotLocked(p.Root, "", "", "auto", "safety snapshot before restore to "+target.ID, &safety); err != nil {
				return err
			}
			files, _ := c.Flags().GetStringSlice("file")
			tree := vcsFilterTreeSparse(target.Tree, vcsLoadSparse(p.Root))
			modes := target.Modes
			if len(files) > 0 {
				tree, modes, err = vcsDiskTree(p.Root, false)
				if err != nil {
					return err
				}
				for _, f := range files {
					rel := filepath.ToSlash(filepath.Clean(f))
					if err := vcsCheckPath(p.Root, rel); err != nil {
						return err
					}
					if h, ok := target.Tree[rel]; ok {
						tree[rel], modes[rel] = h, target.Modes[rel]
					} else {
						delete(tree, rel)
						delete(modes, rel)
					}
				}
			}
			if err = vcsApplyTreeWithModes(p.Root, tree, modes); err != nil {
				return err
			}
			vcsAppendOp(p.Root, vcsOp{Action: "restore", Branch: safety.Branch, SnapID: target.ID, Details: "safety=" + safety.ID})
			return a.out(map[string]any{"restored": target.ID, "safety_snapshot": safety.ID, "files": files}, "Restored %s (safety %s)", target.ID, safety.ID)
		})
	})
	restoreCmd.Flags().Bool("yes", false, "Confirm restore")
	restoreCmd.Flags().StringSlice("file", nil, "Restore only the specified relative file path(s)")

	gcCmd := a.projectCommand(grp, "gc", "Garbage-collect unreferenced blobs from .siltpm/vcs/objects", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		dry, _ := c.Flags().GetBool("dry-run")
		removed := 0
		var bytesFreed int64
		liveCount := 0
		err := vcsWithLock(p.Root, func() error {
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
			liveCount = len(live)
			objRoot := filepath.Join(vcsDir(p.Root), "objects")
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
			if !dry && removed > 0 {
				vcsAppendOp(p.Root, vcsOp{Action: "gc", Details: fmt.Sprintf("removed=%d bytes=%d", removed, bytesFreed)})
			}
			return nil
		})
		if err != nil {
			return err
		}
		res := map[string]any{"live_blobs": liveCount, "removed_blobs": removed, "bytes_freed": bytesFreed, "dry_run": dry}
		if dry {
			return a.out(res, "GC preview: %d unreferenced blob(s) (%d bytes), %d live", removed, bytesFreed, liveCount)
		}
		return a.out(res, "GC complete: removed %d blob(s) (%d bytes freed), %d live", removed, bytesFreed, liveCount)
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
