package siltpm

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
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
// an exclusive lock file with bounded wait and stale-lock recovery.
func vcsWithLock(root string, fn func() error) error {
	if err := vcsInit(root); err != nil {
		return err
	}
	lockPath := filepath.Join(vcsDir(root), ".lock")
	deadline := time.Now().Add(8 * time.Second)
	var acquired bool
	for time.Now().Before(deadline) {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d %s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339Nano))
			_ = f.Close()
			acquired = true
			break
		}
		if info, serr := os.Stat(lockPath); serr == nil && time.Since(info.ModTime()) > 30*time.Second {
			_ = os.Remove(lockPath)
			continue
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !acquired {
		return fail(4, "VCS lock busy; another agent operation is in progress")
	}
	defer os.Remove(lockPath)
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

func vcsCopyStore(srcRoot, dstRoot, branch string, force bool) (vcsSnapshot, int, int, error) {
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
	// Walk reachable DAG from srcTip and copy missing snapshots + blobs.
	seenSnaps := map[string]bool{}
	queue := []string{srcTip}
	snapsCopied, blobsCopied := 0, 0
	var tipSnap vcsSnapshot
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == "" || seenSnaps[cur] {
			continue
		}
		seenSnaps[cur] = true
		snap, err := vcsLoadSnapshot(srcRoot, cur)
		if err != nil {
			return vcsSnapshot{}, snapsCopied, blobsCopied, err
		}
		if cur == srcTip {
			tipSnap = snap
		}
		// Copy missing blobs atomically.
		for _, h := range snap.Tree {
			if len(h) != 64 {
				continue
			}
			dstBlob := filepath.Join(vcsDir(dstRoot), "objects", h[:2], h[2:])
			if _, err := os.Stat(dstBlob); err == nil {
				continue
			}
			srcBlob := filepath.Join(vcsDir(srcRoot), "objects", h[:2], h[2:])
			raw, err := os.ReadFile(srcBlob)
			if err != nil {
				return vcsSnapshot{}, snapsCopied, blobsCopied, fmt.Errorf("missing source blob %s: %w", h, err)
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
		queue = append(queue, snap.allParents()...)
	}
	if err := vcsSetBranchTip(dstRoot, branch, srcTip); err != nil {
		return vcsSnapshot{}, snapsCopied, blobsCopied, err
	}
	return tipSnap, snapsCopied, blobsCopied, nil
}

func (a *App) vcsExtraCommands(root *cobra.Command, grp *cobra.Command) {
	// Amend tip snapshot in-place with current working tree.
	amendCmd := a.projectCommand(grp, "amend [MESSAGE]", "Update the current lane tip snapshot with latest working tree changes", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		var result vcsSnapshot
		err := vcsWithLock(p.Root, func() error {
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
			result = snap
			return nil
		})
		if err != nil {
			return err
		}
		return a.out(result, "Amended %s  [%s]  %d files  %s", result.ID, result.Branch, len(result.Tree), result.Message)
	})
	_ = amendCmd

	// Squash last N linear snapshots into one clean milestone snapshot.
	a.projectCommand(grp, "squash COUNT [MESSAGE]", "Collapse the last N snapshots on the current lane into one milestone snapshot", cobra.RangeArgs(1, 2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		n, err := strconv.Atoi(args[0])
		if err != nil || n < 2 || n > 500 {
			return fmt.Errorf("COUNT must be an integer between 2 and 500")
		}
		var result vcsSnapshot
		err = vcsWithLock(p.Root, func() error {
			branch, err := vcsHead(p.Root)
			if err != nil {
				return err
			}
			tipID := vcsBranchTip(p.Root, branch)
			if tipID == "" {
				return fail(3, "lane %q has no snapshots", branch)
			}
			var chain []vcsSnapshot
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
			result = squashed
			return nil
		})
		if err != nil {
			return err
		}
		return a.out(result, "Squashed %d snapshots -> %s  [%s]  %s", n, result.ID, result.Branch, result.Message)
	})

	// Integrity check (fsck): verify every snapshot JSON, parent link, and blob SHA-256.
	a.projectCommand(grp, "fsck", "Verify SHA-256 integrity of every snapshot and compressed blob", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		snaps, err := vcsListSnapshots(p.Root, "", "", 0)
		if err != nil {
			return err
		}
		var problems []string
		checkedBlobs := map[string]bool{}
		for _, s := range snaps {
			for _, parent := range s.allParents() {
				if _, err := vcsLoadSnapshot(p.Root, parent); err != nil {
					problems = append(problems, fmt.Sprintf("snapshot %s missing parent %s", s.ID, parent))
				}
			}
			for rel, h := range s.Tree {
				if checkedBlobs[h] {
					continue
				}
				checkedBlobs[h] = true
				data, err := vcsReadBlob(p.Root, h)
				if err != nil {
					problems = append(problems, fmt.Sprintf("snapshot %s missing/unreadable blob %s (%s)", s.ID, h[:12], rel))
					continue
				}
				sum := sha256.Sum256(data)
				actual := hex.EncodeToString(sum[:])
				if actual != h {
					problems = append(problems, fmt.Sprintf("corrupt blob %s (%s): got %s", h[:12], rel, actual[:12]))
				}
			}
		}
		report := map[string]any{
			"ok":            len(problems) == 0,
			"snapshots":     len(snaps),
			"blobs_checked": len(checkedBlobs),
			"problems":      problems,
		}
		if len(problems) > 0 {
			return fail(7, "VCS integrity check failed (%d issue(s)):\n%s", len(problems), strings.Join(problems, "\n"))
		}
		return a.out(report, "VCS fsck OK · %d snapshots · %d blobs verified", len(snaps), len(checkedBlobs))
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
			if _, err := gitRead(p.Root, "add", "-A"); err != nil {
				return err
			}
		}
		fullMsg := fmt.Sprintf("%s\n\nSilt-Snapshot: %s (%s)", msg, snap.ID, snap.Branch)
		if _, err := gitRead(p.Root, "commit", "-m", fullMsg); err != nil {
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
		var tip vcsSnapshot
		var sc, bc int
		err := vcsWithLock(p.Root, func() error {
			var err error
			if strings.HasPrefix(remoteDir, "https://") {
				h, cerr := configured()
				if cerr != nil {
					return cerr
				}
				h.server = strings.TrimRight(remoteDir, "/")
				tip, sc, bc, err = vcsPushHTTP(p.Root, p.ID, branch, h, force)
			} else {
				tip, sc, bc, err = vcsCopyStore(p.Root, remoteDir, branch, force)
			}
			if err == nil {
				vcsAppendOp(p.Root, vcsOp{Action: "push", Branch: branch, SnapID: tip.ID, Details: fmt.Sprintf("remote=%s snaps=%d blobs=%d", remoteName, sc, bc)})
			}
			return err
		})
		if err != nil {
			return err
		}
		return a.out(map[string]any{"remote": remoteName, "branch": branch, "tip": tip.ID, "snapshots": sc, "blobs": bc}, "Pushed %s -> %s (%s): %d snapshot(s), %d blob(s)", branch, remoteName, tip.ID, sc, bc)
	})
	pushCmd.Flags().Bool("force", false, "Allow non-fast-forward push")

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
		var tip vcsSnapshot
		var sc, bc int
		err := vcsWithLock(p.Root, func() error {
			var err error
			if strings.HasPrefix(remoteDir, "https://") {
				h, cerr := configured()
				if cerr != nil {
					return cerr
				}
				h.server = strings.TrimRight(remoteDir, "/")
				tip, sc, bc, err = vcsPullHTTP(p.Root, p.ID, branch, h, force)
			} else {
				tip, sc, bc, err = vcsCopyStore(remoteDir, p.Root, branch, force)
			}
			if err != nil {
				return err
			}
			if !noApply {
				if cur, _ := vcsHead(p.Root); cur == branch {
					if err = vcsApplyTreeWithModes(p.Root, tip.Tree, tip.Modes); err != nil {
						return err
					}
				}
			}
			vcsAppendOp(p.Root, vcsOp{Action: "pull", Branch: branch, SnapID: tip.ID, Details: fmt.Sprintf("remote=%s snaps=%d blobs=%d", remoteName, sc, bc)})
			return nil
		})
		if err != nil {
			return err
		}
		return a.out(map[string]any{"remote": remoteName, "branch": branch, "tip": tip.ID, "snapshots": sc, "blobs": bc}, "Pulled %s <- %s (%s): %d snapshot(s), %d blob(s)", branch, remoteName, tip.ID, sc, bc)
	})
	pullCmd.Flags().Bool("force", false, "Allow non-fast-forward pull")
	pullCmd.Flags().Bool("no-apply", false, "Fetch snapshots without updating working tree files")

	_ = bytes.Equal
	_ = fs.ModePerm
}
