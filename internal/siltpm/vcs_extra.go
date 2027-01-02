package siltpm

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// vcsWriteAtomic writes data via a temporary sibling file and atomic rename so
// crashes or parallel readers never observe half-written objects or refs.
func vcsWriteAtomic(dst string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(dst), ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err = f.Write(data); err == nil {
		err = f.Chmod(perm)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// vcsWithLock serializes mutating VCS operations across concurrent agents using
// an OS file lock with bounded wait and automatic release on exit.
func vcsWithLock(root string, fn func() error) error {
	return vcsLock(root, false, fn)
}
func vcsLock(root string, recovery bool, fn func() error) error {
	if err := vcsInit(root); err != nil {
		return err
	}
	// Hold the same inode for the whole operation. Closing it (including
	// process exit) releases the lock without expiring long downloads.
	file, err := os.OpenFile(filepath.Join(vcsDir(root), "operation.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	deadline := time.Now().Add(8 * time.Second)
	for {
		ok, err := tryVCSLock(file)
		if err != nil {
			return err
		}
		if ok {
			break
		}
		if time.Now().After(deadline) {
			return fail(4, "VCS lock busy, another agent operation is in progress")
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, err := os.Lstat(journalPath(root)); !recovery && !os.IsNotExist(err) {
		return fail(4, "pending checkout, run siltpm snap recover")
	}
	return fn()
}

func vcsIsAncestor(root, candidate, descendant string) bool {
	if candidate == "" {
		return true
	}
	if candidate == descendant {
		return true
	}
	seen := map[string]bool{}
	queue := []string{descendant}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == "" || seen[cur] {
			continue
		}
		if cur == candidate {
			return true
		}
		seen[cur] = true
		s, err := vcsLoadSnapshot(root, cur)
		if err != nil {
			continue
		}
		queue = append(queue, s.allParents()...)
	}
	return false
}

// vcsRemotes maps remote alias -> absolute local/network filesystem directory.
func vcsRemotesFile(root string) string {
	return filepath.Join(vcsDir(root), "remotes.json")
}

func vcsLoadRemotes(root string) map[string]string {
	m := map[string]string{}
	data, err := os.ReadFile(vcsRemotesFile(root))
	if err != nil {
		return m
	}
	_ = json.Unmarshal(data, &m)
	return m
}

func vcsSaveRemotes(root string, m map[string]string) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return vcsWriteAtomic(vcsRemotesFile(root), data, 0600)
}

func vcsCopyStore(srcRoot, dstRoot, branch string, force bool, sparse []string) (vcsSnapshot, int, int, error) {
	srcTip := vcsBranchTip(srcRoot, branch)
	if srcTip == "" {
		return vcsSnapshot{}, 0, 0, fail(3, "lane %q has no snapshots", branch)
	}
	if err := vcsInit(dstRoot); err != nil {
		return vcsSnapshot{}, 0, 0, err
	}
	// Fast-forward guard on destination lane.
	dstTip := vcsBranchTip(dstRoot, branch)
	if dstTip != "" && dstTip != srcTip && !force {
		if !vcsIsAncestor(srcRoot, dstTip, srcTip) {
			return vcsSnapshot{}, 0, 0, fail(4, "non-fast-forward update on %s (remote=%s local=%s); pull/merge first or pass --force", branch, dstTip, srcTip)
		}
	}
	return vcsCopyObjects(srcRoot, dstRoot, srcTip, sparse)
}

func vcsCopySigs(srcRoot, dstRoot string) {
	srcDir := filepath.Join(vcsDir(srcRoot), "sigs")
	ents, err := os.ReadDir(srcDir)
	if err != nil {
		return
	}
	dstDir := filepath.Join(vcsDir(dstRoot), "sigs")
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(srcDir, e.Name()))
		if err == nil {
			_ = vcsWriteAtomic(filepath.Join(dstDir, e.Name()), raw, 0600)
		}
	}
}

func vcsCopyObjects(srcRoot, dstRoot, srcTip string, sparse []string) (vcsSnapshot, int, int, error) {
	return vcsCopyObjectsDepth(srcRoot, dstRoot, srcTip, sparse, 0)
}

func vcsCopyObjectsDepth(srcRoot, dstRoot, srcTip string, sparse []string, maxDepth int) (vcsSnapshot, int, int, error) {
	// Walk reachable DAG from srcTip and copy missing snapshots + blobs.
	type item struct {
		id    string
		depth int
	}
	seenSnaps := map[string]bool{}
	queue := []item{{id: srcTip, depth: 1}}
	snapsCopied, blobsCopied := 0, 0
	var totalBytes int64
	const vcsMaxTransferBytes = int64(2 << 30) // 2 GiB cumulative pull cap
	var tipSnap vcsSnapshot
	var shallowBounds []string
	for len(queue) > 0 {
		curItem := queue[0]
		queue = queue[1:]
		cur := curItem.id
		if cur == "" || seenSnaps[cur] {
			continue
		}
		seenSnaps[cur] = true
		snap, err := vcsLoadSnapshot(srcRoot, cur)
		if err != nil {
			return vcsSnapshot{}, snapsCopied, blobsCopied, err
		}
		if snap.ID != cur || !filepath.IsLocal(cur) || filepath.Base(cur) != cur {
			return vcsSnapshot{}, snapsCopied, blobsCopied, fail(7, "invalid snapshot ID")
		}
		if cur == srcTip {
			tipSnap = snap
		}
		// Copy missing blobs atomically with SHA-256 verification.
		for rel, h := range snap.Tree {
			if _, err := hex.DecodeString(h); len(h) != 64 || err != nil {
				return vcsSnapshot{}, snapsCopied, blobsCopied, fail(7, "invalid blob ID")
			}
			if !vcsMatchesSparse(rel, sparse) {
				continue
			}
			dstBlob := filepath.Join(vcsDir(dstRoot), "objects", h[:2], h[2:])
			if vcsBlobExists(dstRoot, h) {
				continue
			}
			srcBlob := filepath.Join(vcsDir(srcRoot), "objects", h[:2], h[2:])
			raw, err := os.ReadFile(srcBlob)
			if err != nil {
				if os.IsNotExist(err) {
					plain, perr := vcsReadBlob(srcRoot, h)
					if perr != nil {
						return vcsSnapshot{}, snapsCopied, blobsCopied, fmt.Errorf("missing source blob %s: %w", h, err)
					}
					gz, gerr := gzipBytes(plain)
					if gerr != nil {
						return vcsSnapshot{}, snapsCopied, blobsCopied, gerr
					}
					raw = gz
				} else {
					return vcsSnapshot{}, snapsCopied, blobsCopied, fmt.Errorf("missing source blob %s: %w", h, err)
				}
			}
			if err = vcsVerifyBlobDigest(raw, h); err != nil {
				return vcsSnapshot{}, snapsCopied, blobsCopied, err
			}
			totalBytes += int64(len(raw))
			if totalBytes > vcsMaxTransferBytes {
				return vcsSnapshot{}, snapsCopied, blobsCopied, fail(7, "remote copy exceeds %d MiB transfer limit", vcsMaxTransferBytes/(1<<20))
			}
			if err = vcsWriteAtomic(dstBlob, raw, 0600); err != nil {
				return vcsSnapshot{}, snapsCopied, blobsCopied, err
			}
			blobsCopied++
		}
		dstSnap := filepath.Join(vcsDir(dstRoot), "snapshots", snap.ID+".json")
		if _, err := os.Stat(dstSnap); os.IsNotExist(err) {
			raw, err := json.MarshalIndent(snap, "", "  ")
			if err != nil {
				return vcsSnapshot{}, snapsCopied, blobsCopied, err
			}
			if err = vcsWriteAtomic(dstSnap, raw, 0600); err != nil {
				return vcsSnapshot{}, snapsCopied, blobsCopied, err
			}
			snapsCopied++
		}
		if maxDepth > 0 && curItem.depth >= maxDepth {
			if len(snap.allParents()) > 0 {
				shallowBounds = append(shallowBounds, snap.ID)
			}
			continue
		}
		for _, pid := range snap.allParents() {
			queue = append(queue, item{id: pid, depth: curItem.depth + 1})
		}
	}
	if len(shallowBounds) > 0 {
		if err := vcsAddShallow(dstRoot, shallowBounds); err != nil {
			return vcsSnapshot{}, snapsCopied, blobsCopied, err
		}
	}
	vcsCopySigs(srcRoot, dstRoot)
	return tipSnap, snapsCopied, blobsCopied, nil
}

// vcsRebaseDescendantsLocked replays any other lane whose ancestry references
// a snapshot replaced by amend/squash.
func vcsRebaseDescendantsLocked(root, editedBranch string, replaced map[string]bool, newParent string) ([]string, error) {
	branches, err := vcsListBranches(root)
	if err != nil {
		return nil, err
	}
	mapping := map[string]string{}
	for oldID := range replaced {
		mapping[oldID] = newParent
	}
	var rebased []string
	var replay func(id, targetBranch string) (string, error)
	replay = func(id, targetBranch string) (string, error) {
		if id == "" {
			return "", nil
		}
		if mapped, ok := mapping[id]; ok {
			return mapped, nil
		}
		s, err := vcsLoadSnapshot(root, id)
		if err != nil {
			return id, nil
		}
		parents := s.allParents()
		changed := false
		newParents := make([]string, len(parents))
		for i, pid := range parents {
			np, err := replay(pid, targetBranch)
			if err != nil {
				return "", err
			}
			newParents[i] = np
			if np != pid {
				changed = true
			}
		}
		if !changed {
			mapping[id] = id
			return id, nil
		}
		// Persist rewritten snapshot with full canonical 256-bit Merkle commit hash.
		rewritten, err := writeDetached(root, s.Branch, newParents, s.Task, s.Agent, s.Message, s.Tree, s.Modes)
		if err != nil {
			return "", err
		}
		mapping[id] = rewritten.ID
		return rewritten.ID, nil
	}
	for _, br := range branches {
		if br == editedBranch {
			continue
		}
		tip := vcsBranchTip(root, br)
		if tip == "" {
			continue
		}
		newTip, err := replay(tip, br)
		if err != nil {
			return rebased, err
		}
		if newTip != tip {
			if err = vcsSetBranchTip(root, br, newTip); err != nil {
				return rebased, err
			}
			vcsAppendOp(root, vcsOp{Action: "rebase", Branch: br, SnapID: newTip, Details: fmt.Sprintf("old=%s onto=%s", tip, newParent)})
			rebased = append(rebased, br)
		}
	}
	slices.Sort(rebased)
	return rebased, nil
}

func (a *App) vcsExtraCommands(root *cobra.Command, grp *cobra.Command) {
	// Amend tip snapshot in-place with current working tree (+ auto-rebase descendant lanes).
	amendCmd := a.projectCommand(grp, "amend [MESSAGE]", "Update the current lane tip snapshot with latest working tree changes", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		var result vcsSnapshot
		var rebased []string
		err := vcsWithLock(p.Root, func() error {
			if err := noPendingMerge(p.Root); err != nil {
				return err
			}
			branch, err := vcsHead(p.Root)
			if err != nil {
				return err
			}
			oldTip := vcsBranchTip(p.Root, branch)
			if oldTip == "" {
				return fail(3, "lane %q has no snapshot to amend", branch)
			}
			old, err := vcsLoadSnapshot(p.Root, oldTip)
			if err != nil {
				return err
			}
			msg := old.Message
			if len(args) > 0 && strings.TrimSpace(args[0]) != "" {
				msg = args[0]
			}
			tree, modes, err := vcsScanTreeWithModes(p.Root, true)
			if err != nil {
				return err
			}
			snap, err := vcsSaveSnapshotObj(p.Root, branch, old.allParents(), old.Task, old.Agent, msg, tree, modes)
			if err != nil {
				return err
			}
			vcsAppendOp(p.Root, vcsOp{Action: "amend", Branch: branch, SnapID: snap.ID, Details: "replaced=" + oldTip})
			rebased, err = vcsRebaseDescendantsLocked(p.Root, branch, map[string]bool{oldTip: true}, snap.ID)
			if err != nil {
				return err
			}
			result = snap
			return nil
		})
		if err != nil {
			return err
		}
		if len(rebased) > 0 {
			return a.out(map[string]any{"id": result.ID, "branch": result.Branch, "parents": result.allParents(), "message": result.Message, "rebased_lanes": rebased}, "Amended %s  [%s]  %d files  %s (rebased %s)", result.ID, result.Branch, len(result.Tree), result.Message, strings.Join(rebased, ", "))
		}
		return a.out(result, "Amended %s  [%s]  %d files  %s", result.ID, result.Branch, len(result.Tree), result.Message)
	})
	_ = amendCmd

	// Squash last N linear snapshots into one clean milestone snapshot (+ auto-rebase descendant lanes).
	a.projectCommand(grp, "squash COUNT [MESSAGE]", "Collapse the last N snapshots on the current lane into one milestone snapshot", cobra.RangeArgs(1, 2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		n, err := strconv.Atoi(args[0])
		if err != nil || n < 2 || n > 500 {
			return fmt.Errorf("COUNT must be an integer between 2 and 500")
		}
		var result vcsSnapshot
		var rebased []string
		err = vcsWithLock(p.Root, func() error {
			if err := noPendingMerge(p.Root); err != nil {
				return err
			}
			branch, err := vcsHead(p.Root)
			if err != nil {
				return err
			}
			tipID := vcsBranchTip(p.Root, branch)
			if tipID == "" {
				return fail(3, "lane %q has no snapshots", branch)
			}
			var chain []vcsSnapshot
			replaced := map[string]bool{}
			cur := tipID
			for i := 0; i < n; i++ {
				if cur == "" {
					return fail(2, "only %d snapshot(s) available on lane %q", len(chain), branch)
				}
				s, err := vcsLoadSnapshot(p.Root, cur)
				if err != nil {
					return err
				}
				ps := s.allParents()
				if len(ps) > 1 && i < n-1 {
					return fail(4, "cannot squash across merge snapshot %s", s.ID)
				}
				chain = append(chain, s)
				replaced[s.ID] = true
				if len(ps) == 1 {
					cur = ps[0]
				} else {
					cur = ""
				}
			}
			var newParents []string
			if cur != "" {
				newParents = []string{cur}
			}
			tip := chain[0]
			msg := tip.Message
			if len(args) == 2 && strings.TrimSpace(args[1]) != "" {
				msg = args[1]
			}
			squashed, err := vcsSaveSnapshotObj(p.Root, branch, newParents, tip.Task, tip.Agent, msg, tip.Tree, tip.Modes)
			if err != nil {
				return err
			}
			vcsAppendOp(p.Root, vcsOp{Action: "squash", Branch: branch, SnapID: squashed.ID, Details: fmt.Sprintf("count=%d from=%s", n, tip.ID)})
			rebased, err = vcsRebaseDescendantsLocked(p.Root, branch, replaced, squashed.ID)
			if err != nil {
				return err
			}
			result = squashed
			return nil
		})
		if err != nil {
			return err
		}
		if len(rebased) > 0 {
			return a.out(map[string]any{"id": result.ID, "branch": result.Branch, "parents": result.allParents(), "message": result.Message, "rebased_lanes": rebased}, "Squashed %d snapshots -> %s  [%s]  %s (rebased %s)", n, result.ID, result.Branch, result.Message, strings.Join(rebased, ", "))
		}
		return a.out(result, "Squashed %d snapshots -> %s  [%s]  %s", n, result.ID, result.Branch, result.Message)
	})

	// Integrity check (fsck): verify every snapshot Merkle tree, commit hash, parent link, tag, and blob SHA-256.
	a.projectCommand(grp, "fsck", "Verify SHA-256 integrity of every snapshot and compressed blob", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		report, err := vcsRunFsck(p.Root)
		if err != nil {
			return err
		}
		return a.out(report, "VCS fsck OK · %d snapshots · %d blobs verified", report["snapshots"], report["blobs_checked"])
	})

	// Bridge current lane changes directly into a single milestone Git commit (and optional push).
	toGitCmd := a.projectCommand(grp, "to-git MESSAGE", "Stage changes and create one clean Git commit referencing the current snapshot", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		push, _ := c.Flags().GetBool("push")
		noAdd, _ := c.Flags().GetBool("no-add")
		if push {
			remote, _ := c.Flags().GetString("remote")
			branch, _ := c.Flags().GetString("branch")
			res, err := a.vcsPublish(p, args[0], remote, branch, noAdd, false)
			if err != nil {
				return err
			}
			return a.out(res, "Committed & pushed %s -> %s/%s (snapshot %s)", res["git_commit"], res["remote"], res["branch"], res["snapshot"])
		}
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		if _, err := os.Stat(filepath.Join(p.Root, ".git")); err != nil {
			return fail(3, "no .git repository in %s", p.Root)
		}
		msg := strings.TrimSpace(args[0])
		if msg == "" {
			return fmt.Errorf("commit message required")
		}
		if err := ensureSiltIgnored(p.Root); err != nil {
			return err
		}
		var snap vcsSnapshot
		if err := vcsWithLock(p.Root, func() error {
			return vcsCreateSnapshotLocked(p.Root, "", "", "human", "before to-git: "+msg, &snap)
		}); err != nil {
			return err
		}
		if !noAdd {
			if err := gitStageProject(p.Root); err != nil {
				return err
			}
		}
		fullMsg := fmt.Sprintf("%s\n\nSilt-Snapshot: %s (%s)", msg, snap.ID, snap.Branch)
		if _, err := gitExec(p.Root, 30*time.Second, "commit", "-m", fullMsg); err != nil {
			return err
		}
		sha, _ := gitRead(p.Root, "rev-parse", "--short", "HEAD")
		return a.out(map[string]any{"git_commit": sha, "snapshot": snap.ID, "branch": snap.Branch}, "Committed %s (linked to snapshot %s)", sha, snap.ID)
	})
	toGitCmd.Flags().Bool("no-add", false, "Commit only already-staged Git changes")
	toGitCmd.Flags().Bool("push", false, "Also push the commit to the configured Git remote")
	toGitCmd.Flags().String("remote", "origin", "Git remote when --push is set")
	toGitCmd.Flags().String("branch", "", "Target branch when --push is set (default: current branch)")
	a.vcsGitHubCommands(grp)

	// Remote snapshot repositories (local path, shared drive, or synced folder).
	remGrp := &cobra.Command{Use: "remote", Short: "Manage snapshot VCS remotes (directory/shared-drive paths)"}
	grp.AddCommand(remGrp)
	a.projectCommand(remGrp, "list", "List configured snapshot remotes", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		remotes := vcsLoadRemotes(p.Root)
		names := make([]string, 0, len(remotes))
		for k := range remotes {
			names = append(names, k)
		}
		slices.Sort(names)
		if len(names) == 0 {
			return a.out(remotes, "No remotes configured. Add one with: siltpm snap remote add origin PATH")
		}
		var lines []string
		for _, n := range names {
			lines = append(lines, fmt.Sprintf("%-12s %s", n, remotes[n]))
		}
		return a.out(remotes, "%s", strings.Join(lines, "\n"))
	})
	a.projectCommand(remGrp, "add NAME PATH_OR_HTTPS_URL", "Register a filesystem directory or HTTPS siltpmd remote for push/pull", cobra.ExactArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		name := args[0]
		if !validAlias.MatchString(name) {
			return fmt.Errorf("invalid remote name %q", name)
		}
		target := args[1]
		if strings.HasPrefix(target, "https://") {
			target = strings.TrimRight(target, "/")
		} else {
			abs, err := filepath.Abs(target)
			if err != nil {
				return err
			}
			if err = os.MkdirAll(abs, 0700); err != nil {
				return err
			}
			target = abs
		}
		remotes := vcsLoadRemotes(p.Root)
		remotes[name] = target
		if err := vcsSaveRemotes(p.Root, remotes); err != nil {
			return err
		}
		return a.out(map[string]string{"name": name, "path": target}, "Added remote %s -> %s", name, target)
	})
	a.projectCommand(remGrp, "remove NAME", "Remove a configured snapshot remote", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		remotes := vcsLoadRemotes(p.Root)
		if _, ok := remotes[args[0]]; !ok {
			return fail(3, "unknown remote %q", args[0])
		}
		delete(remotes, args[0])
		if err := vcsSaveRemotes(p.Root, remotes); err != nil {
			return err
		}
		return a.out(args[0], "Removed remote %s", args[0])
	})

	pushCmd := a.projectCommand(grp, "push [REMOTE] [LANE]", "Push snapshots and compressed blobs to a configured remote", cobra.MaximumNArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		remoteName := "origin"
		if len(args) >= 1 {
			remoteName = args[0]
		}
		remotes := vcsLoadRemotes(p.Root)
		remoteDir, ok := remotes[remoteName]
		if !ok {
			return fail(3, "unknown remote %q (add with: siltpm snap remote add %s PATH)", remoteName, remoteName)
		}
		branch := ""
		if len(args) >= 2 {
			branch = args[1]
		} else {
			branch, _ = vcsHead(p.Root)
		}
		force, _ := c.Flags().GetBool("force")
		if tags, _ := c.Flags().GetBool("tags"); tags {
			return a.transferTags(p, c, args, remoteDir)
		}
		var tip vcsSnapshot
		var sc, bc int
		err := vcsWithLock(p.Root, func() error {
			var pushErr error
			tip, sc, bc, pushErr = pushLaneLocked(p, remoteName, remoteDir, branch, force)
			return pushErr

		})
		if err != nil {
			return err
		}
		return a.out(map[string]any{"remote": remoteName, "branch": branch, "tip": tip.ID, "snapshots": sc, "blobs": bc}, "Pushed %s -> %s (%s): %d snapshot(s), %d blob(s)", branch, remoteName, tip.ID, sc, bc)
	})
	pushCmd.Flags().Bool("force", false, "Allow non-fast-forward push")
	pushCmd.Flags().Bool("tags", false, "Transfer only tags and their snapshot history")
	pushCmd.MarkFlagsMutuallyExclusive("tags", "force")

	pullCmd := a.projectCommand(grp, "pull [REMOTE] [LANE]", "Pull snapshots and blobs from a remote and update local lane tip", cobra.MaximumNArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		remoteName := "origin"
		if len(args) >= 1 {
			remoteName = args[0]
		}
		remotes := vcsLoadRemotes(p.Root)
		remoteDir, ok := remotes[remoteName]
		if !ok {
			return fail(3, "unknown remote %q", remoteName)
		}
		branch := ""
		if len(args) >= 2 {
			branch = args[1]
		} else {
			branch, _ = vcsHead(p.Root)
		}
		force, _ := c.Flags().GetBool("force")
		noApply, _ := c.Flags().GetBool("no-apply")
		if tags, _ := c.Flags().GetBool("tags"); tags {
			return a.transferTags(p, c, args, remoteDir)
		}
		full, _ := c.Flags().GetBool("full")
		sparseFlags, _ := c.Flags().GetStringSlice("sparse")
		var tip vcsSnapshot
		var sc, bc int
		var activeSparse []string
		err := vcsWithLock(p.Root, func() error {
			cur, err := vcsHead(p.Root)
			if err != nil {
				return err
			}
			if _, err := vcsRefPath(p.Root, branch); err != nil {
				return err
			}
			apply := !noApply && cur == branch
			if apply {
				if e := noPendingMerge(p.Root); e != nil {
					return e
				}
			}
			tags, err := loadTags(p.Root)
			if err != nil {
				return err
			}
			if _, ok := tags[branch]; ok {
				return fail(4, "lane conflicts with tag %s", branch)
			}
			oldTip := vcsBranchTip(p.Root, branch)
			checkClean := func() error {
				var base vcsSnapshot
				if oldTip != "" {
					base, err = vcsLoadSnapshot(p.Root, oldTip)
					if err != nil {
						return err
					}
				}
				tree, modes, err := vcsScanTreeWithModes(p.Root, false)
				if err != nil {
					return err
				}
				if !maps.Equal(base.Tree, tree) || !vcsEqualExec(base.Modes, modes) {
					return fail(4, "local changes would be overwritten, save them on a lane before pulling")
				}
				return nil
			}
			if apply {
				if err := checkClean(); err != nil {
					return err
				}
			}
			switch {
			case full:
				activeSparse = nil
			case len(sparseFlags) > 0:
				activeSparse = vcsCleanSparse(sparseFlags)
			default:
				activeSparse = vcsLoadSparse(p.Root)
			}
			if strings.HasPrefix(remoteDir, "https://") {
				h, cerr := configured()
				if cerr != nil {
					return cerr
				}
				h.server = strings.TrimRight(remoteDir, "/")
				tip, sc, bc, err = vcsPullHTTP(p.Root, p.ID, branch, h, force, activeSparse)
			} else if depth, _ := c.Flags().GetInt("depth"); depth > 0 {
				srcTip := vcsBranchTip(remoteDir, branch)
				if srcTip == "" {
					return fail(3, "remote lane %q not found", branch)
				}
				tip, sc, bc, err = vcsCopyObjectsDepth(remoteDir, p.Root, srcTip, activeSparse, depth)
			} else {
				tip, sc, bc, err = vcsCopyStore(remoteDir, p.Root, branch, force, activeSparse)
			}
			if err != nil {
				return err
			}
			current, err := vcsHead(p.Root)
			if err != nil {
				return err
			}
			if current != cur || vcsBranchTip(p.Root, branch) != oldTip {
				return fail(4, "lane changed during pull, retry")
			}
			if apply {
				if err := checkClean(); err != nil {
					return err
				}
				treeToApply := vcsFilterTreeSparse(tip.Tree, activeSparse)
				err = checkout(p.Root, treeToApply, tip.Modes, func() error {
					if full || len(sparseFlags) > 0 {
						if e := vcsSaveSparse(p.Root, activeSparse); e != nil {
							return e
						}
					}
					return vcsSetBranchTip(p.Root, branch, tip.ID)
				})
				if err != nil {
					return err
				}
			}
			// Fetching into the active lane without applying must leave its
			// baseline intact, or the next pull sees phantom local edits.
			if cur != branch {
				if err = vcsSetBranchTip(p.Root, branch, tip.ID); err != nil {
					return err
				}
			}
			vcsAppendOp(p.Root, vcsOp{Action: "pull", Branch: branch, SnapID: tip.ID, Details: fmt.Sprintf("remote=%s snaps=%d blobs=%d sparse=%d", remoteName, sc, bc, len(activeSparse))})
			return nil
		})
		if err != nil {
			return err
		}
		return a.out(map[string]any{"remote": remoteName, "branch": branch, "tip": tip.ID, "snapshots": sc, "blobs": bc, "sparse": activeSparse}, "Pulled %s <- %s (%s): %d snapshot(s), %d blob(s)", branch, remoteName, tip.ID, sc, bc)
	})
	pullCmd.Flags().Bool("force", false, "Allow non-fast-forward pull")
	pullCmd.Flags().Bool("no-apply", false, "Fetch objects without changing the active lane tip or working files")
	pullCmd.Flags().StringSlice("sparse", nil, "Fetch and materialize only matching path prefixes")
	pullCmd.Flags().Bool("full", false, "Clear any saved sparse filter and pull the full tree")
	pullCmd.Flags().Int("depth", 0, "Shallow pull: fetch only the latest N reachable snapshots from a local remote")
	pullCmd.MarkFlagsMutuallyExclusive("full", "sparse")
	pullCmd.Flags().Bool("tags", false, "Fetch tags and history without changing checkout or lanes")
	for _, flag := range []string{"force", "no-apply", "sparse", "full"} {
		pullCmd.MarkFlagsMutuallyExclusive("tags", flag)
	}

	sparseCmd := a.projectCommand(grp, "sparse [PREFIX...]", "Inspect or update sparse checkout path prefixes", cobra.ArbitraryArgs, func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		clear, _ := c.Flags().GetBool("clear")
		if clear {
			if err := vcsWithLock(p.Root, func() error { return vcsSaveSparse(p.Root, nil) }); err != nil {
				return err
			}
			return a.out(map[string]any{"prefixes": []string{}}, "Sparse filter cleared (full checkout)")
		}
		if len(args) > 0 {
			if err := vcsWithLock(p.Root, func() error { return vcsSaveSparse(p.Root, args) }); err != nil {
				return err
			}
		}
		cur := vcsLoadSparse(p.Root)
		if cur == nil {
			cur = []string{}
		}
		if len(cur) == 0 {
			return a.out(map[string]any{"prefixes": cur}, "Sparse mode: off (full checkout)")
		}
		return a.out(map[string]any{"prefixes": cur}, "Sparse prefixes: %s", strings.Join(cur, ", "))
	})
	sparseCmd.Flags().Bool("clear", false, "Clear sparse checkout filter")

	remDiffCmd := a.projectCommand(remGrp, "diff REMOTE FROM TO", "Compute changed paths server-side on an HTTPS siltpmd remote without downloading blobs", cobra.ExactArgs(3), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		remoteDir, ok := vcsLoadRemotes(p.Root)[args[0]]
		if !ok {
			return fail(3, "unknown remote %q", args[0])
		}
		if !strings.HasPrefix(remoteDir, "https://") {
			return fail(2, "remote diff requires an https:// siltpmd remote")
		}
		prefix, _ := c.Flags().GetString("prefix")
		h, err := configured()
		if err != nil {
			return err
		}
		h.server = strings.TrimRight(remoteDir, "/")
		d, err := vcsDiffHTTP(p.ID, args[1], args[2], prefix, h)
		if err != nil {
			return err
		}
		var lines []string
		for _, f := range d.Added {
			lines = append(lines, "  + "+f)
		}
		for _, f := range d.Modified {
			lines = append(lines, "  ~ "+f)
		}
		for _, f := range d.Deleted {
			lines = append(lines, "  - "+f)
		}
		if len(lines) == 0 {
			lines = append(lines, "  clean (no differences)")
		}
		return a.out(d, "%s", strings.Join(lines, "\n"))
	})
	remDiffCmd.Flags().String("prefix", "", "Limit server-side diff to a path prefix")

	a.vcsGitBackendCommands(grp)
	a.vcsAdvancedCommands(grp)
	a.vcsNativeCommands(grp)

	_ = bytes.Equal
	_ = fs.ModePerm
}

func pushLaneLocked(p *Project, remoteName, remoteDir, branch string, force bool) (vcsSnapshot, int, int, error) {
	var tip vcsSnapshot
	var sc, bc int
	e := func() error {
		var err error
		if strings.HasPrefix(remoteDir, "https://") {
			h, cerr := configured()
			if cerr != nil {
				return cerr
			}
			h.server = strings.TrimRight(remoteDir, "/")
			tip, sc, bc, err = vcsPushHTTP(p.Root, p.ID, branch, h, force)
		} else {
			if samePath(p.Root, remoteDir) {
				return fail(4, "remote points to this project")
			}
			err = vcsWithLock(remoteDir, func() error {
				tags, e := loadTags(remoteDir)
				if e != nil {
					return e
				}
				if _, ok := tags[branch]; ok {
					return fail(4, "remote tag conflicts with lane %s", branch)
				}
				tip, sc, bc, e = vcsCopyStore(p.Root, remoteDir, branch, force, nil)
				if e != nil {
					return e
				}
				return vcsSetBranchTip(remoteDir, branch, tip.ID)
			})
		}
		if err == nil {
			vcsAppendOp(p.Root, vcsOp{Action: "push", Branch: branch, SnapID: tip.ID, Details: fmt.Sprintf("remote=%s snaps=%d blobs=%d", remoteName, sc, bc)})
		}
		return err
	}()
	return tip, sc, bc, e
}
