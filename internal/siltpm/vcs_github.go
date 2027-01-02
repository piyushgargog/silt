package siltpm

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func gitExec(dir string, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never")
	var out, diag limitedLog
	cmd.Stdout = &out
	cmd.Stderr = &diag
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(diag.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", fail(6, "git %s failed: %.500s", args[0], msg)
	}
	return strings.TrimSuffix(strings.TrimSuffix(out.String(), "\n"), "\r"), nil
}

func gitStageProject(root string) error {
	if _, err := gitRead(root, "check-ignore", "--quiet", "--", ".siltpm/project.json"); err != nil {
		return fail(4, "ensure .siltpm/ is ignored before staging")
	}
	if _, err := gitExec(root, 30*time.Second, "add", "-A"); err != nil {
		return err
	}
	// Git ignores empty submodule directories. Stage Silt's checked-out
	// pins explicitly without initializing a submodule or running a fetch.
	pins, err := checkoutPins(root)
	if err != nil {
		return err
	}
	for rel, oid := range pins {
		if err := vcsCheckPath(root, rel); err != nil {
			return err
		}
		full := filepath.Join(root, filepath.FromSlash(rel))
		if st, e := os.Lstat(full); e != nil || !st.IsDir() {
			continue
		}
		if _, e := os.Lstat(filepath.Join(full, ".git")); e == nil {
			continue
		}
		if !validPin(oid) {
			return fail(7, "invalid submodule pin at %s", rel)
		}
		if _, err := gitExec(root, 30*time.Second, "update-index", "--add", "--cacheinfo", "160000,"+oid+","+rel); err != nil {
			return err
		}
	}
	return checkSiltIndex(root)
}

func ensureSiltIgnored(root string) error {
	if err := checkSiltIndex(root); err != nil {
		return err
	}
	return ensureSiltIgnoreRule(root)
}

func checkSiltIndex(root string) error {
	tracked, err := gitRead(root, "ls-files", "--", ":(icase).siltpm")
	if err != nil {
		return err
	}
	if tracked != "" {
		return fail(4, "remove tracked .siltpm metadata from the Git index before committing")
	}
	return nil
}

func ensureSiltIgnoreRule(root string) error {
	path := filepath.Join(root, ".gitignore")
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return fail(4, "expected a regular .gitignore file")
	}
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == ".siltpm" || trimmed == ".siltpm/" || trimmed == "/.siltpm/" || trimmed == "/.siltpm" {
			return nil
		}
	}
	prefix := ""
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		prefix = "\n"
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(prefix + "/.siltpm/\n")
	return err
}

func (a *App) vcsPublish(p *Project, msg, remote, branch string, noAdd, dryRun bool) (map[string]any, error) {
	if p.Root == "" {
		return nil, fmt.Errorf("link a project directory first")
	}
	if _, err := os.Stat(filepath.Join(p.Root, ".git")); err != nil {
		remotes := vcsLoadRemotes(p.Root)
		if _, ok := remotes[remote]; ok || len(remotes) > 0 {
			hint := remote
			if !ok {
				for k := range remotes {
					hint = k
					break
				}
			}
			return nil, fail(3, "no .git repository in %s; for Silt-native publishing run `siltpm snap publish %q --native --remote %s` (or pass --native)", p.Root, msg, hint)
		}
		return nil, fail(3, "no .git repository or Silt remote in %s; add a native remote with `siltpm snap remote add origin <path-or-https-url>` and run with --native (or use the optional Git bridge via `git init`)", p.Root)
	}
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return nil, fmt.Errorf("commit message required")
	}
	if remote == "" {
		remote = "origin"
	}
	cur, err := gitRead(p.Root, "symbolic-ref", "--quiet", "HEAD")
	if err != nil || !strings.HasPrefix(cur, "refs/heads/") {
		return nil, fail(4, "check out a Git branch before publishing")
	}
	if branch == "" {
		branch = strings.TrimPrefix(cur, "refs/heads/")
	}
	if _, err := gitRead(p.Root, "check-ref-format", "--branch", branch); err != nil {
		return nil, fail(2, "invalid target branch")
	}
	if strings.HasPrefix(remote, "-") {
		return nil, fail(2, "invalid remote")
	}
	if _, err := gitRead(p.Root, "remote", "get-url", remote); err != nil {
		return nil, fail(3, "unknown Git remote %q", remote)
	}
	if dryRun {
		status, _ := gitRead(p.Root, "status", "--porcelain")
		return map[string]any{
			"dry_run": true,
			"remote":  remote,
			"branch":  branch,
			"message": msg,
			"changes": status,
		}, nil
	}
	if err := noPendingMerge(p.Root); err != nil {
		return nil, err
	}
	if err := vcsRunHook(p.Root, "pre-publish"); err != nil {
		return nil, err
	}
	if err := ensureSiltIgnored(p.Root); err != nil {
		return nil, err
	}
	if !noAdd {
		if err := gitStageProject(p.Root); err != nil {
			return nil, err
		}
	}
	// Commit only if there are staged changes; still push unpushed commits cleanly.
	staged, err := gitExec(p.Root, 15*time.Second, "diff", "--cached", "--name-only")
	if err != nil {
		return nil, err
	}
	committed := false
	var snap vcsSnapshot
	if err := vcsWithLock(p.Root, func() error {
		lane, err := vcsHead(p.Root)
		if err != nil {
			return err
		}
		if err := noPendingMerge(p.Root); err != nil {
			return err
		}
		if tip := vcsBranchTip(p.Root, lane); tip != "" {
			snap, err = vcsLoadSnapshot(p.Root, tip)
			if err != nil || staged == "" {
				return err
			}
			tree, modes, err := vcsScanTreeWithModes(p.Root, false)
			if err != nil {
				return err
			}
			if maps.Equal(tree, snap.Tree) && vcsEqualExec(modes, snap.Modes) {
				return nil
			}
		}
		return vcsCreateSnapshotLocked(p.Root, lane, "", "human", "publish: "+msg, &snap)
	}); err != nil {
		return nil, err
	}
	if strings.TrimSpace(staged) != "" {
		fullMsg := fmt.Sprintf("%s\n\nSilt-Snapshot: %s (%s)", msg, snap.ID, snap.Branch)
		if _, err = gitExec(p.Root, 30*time.Second, "commit", "-m", fullMsg); err != nil {
			return nil, err
		}
		committed = true
	}
	if _, err = gitExec(p.Root, 2*time.Minute, "push", "--no-follow-tags", "--", remote, "HEAD:refs/heads/"+branch); err != nil {
		return nil, err
	}
	// Auto-link & close matching local gh:#N tasks referenced via Fixes/Closes/Resolves #N.
	var closedIssues []int
	if nums := extractClosingIssues(msg); len(nums) > 0 {
		changed := false
		for _, n := range nums {
			marker := fmt.Sprintf("gh:#%d", n)
			for _, t := range p.Tasks {
				if t.Deleted == nil && t.State != "done" {
					for _, tag := range t.Tags {
						if tag == marker {
							now := time.Now().UTC()
							t.State = "done"
							t.Completed = &now
							changed = true
							closedIssues = append(closedIssues, n)
						}
					}
				}
			}
		}
		if changed {
			_ = a.save(p, "Auto-closed linked GitHub issue(s) on publish", nil)
		}
	}
	sha, _ := gitRead(p.Root, "rev-parse", "--short", "HEAD")
	vcsAppendOp(p.Root, vcsOp{
		Action:  "publish",
		Branch:  branch,
		SnapID:  snap.ID,
		Details: fmt.Sprintf("remote=%s commit=%s committed=%t", remote, sha, committed),
	})
	return map[string]any{
		"remote":     remote,
		"branch":     branch,
		"git_commit": sha,
		"snapshot":   snap.ID,
		"committed":  committed,
	}, nil
}

func (a *App) vcsGitHubCommands(grp *cobra.Command) {
	pub := a.projectCommand(grp, "publish MESSAGE", "Publish a milestone to a Silt remote (--native) or the Git bridge", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		remote, _ := c.Flags().GetString("remote")
		branch, _ := c.Flags().GetString("branch")
		noAdd, _ := c.Flags().GetBool("no-add")
		dryRun, _ := c.Flags().GetBool("dry-run")
		if native, _ := c.Flags().GetBool("native"); native {
			if noAdd || c.Flags().Changed("branch") {
				return fail(2, "native publish uses the current lane and full snapshot")
			}
			return a.publishNative(p, args[0], remote, dryRun)
		}
		res, err := a.vcsPublish(p, args[0], remote, branch, noAdd, dryRun)
		if err != nil {
			return err
		}
		if dryRun {
			return a.out(res, "Preview publish -> %s/%s (%s)\n%s", remote, branch, args[0], res["changes"])
		}
		return a.out(res, "Published %s -> %s/%s (snapshot %s)", res["git_commit"], res["remote"], res["branch"], res["snapshot"])
	})
	pub.Aliases = []string{"gh-push"}
	pub.Flags().Bool("native", false, "Publish the current Silt lane to a native remote")
	pub.Flags().String("remote", "origin", "Configured remote name")
	pub.Flags().String("branch", "", "Target Git branch (default: current branch)")
	pub.Flags().Bool("no-add", false, "Commit only already-staged Git changes")
	pub.Flags().Bool("dry-run", false, "Preview changes without committing or pushing")
}

func (a *App) publishNative(p *Project, message, remote string, dry bool) error {
	if p.Root == "" {
		return fail(3, "link a directory first")
	}
	if strings.TrimSpace(message) == "" || len(message) > 1000 {
		return fail(2, "use a nonempty milestone message up to 1000 bytes")
	}
	dst := vcsLoadRemotes(p.Root)[remote]
	if dst == "" {
		return fail(3, "configure a Silt remote with snap remote add")
	}
	if !strings.HasPrefix(dst, "https://") && samePath(p.Root, dst) {
		return fail(4, "remote points to this project")
	}
	return vcsWithLock(p.Root, func() error {
		if e := noPendingMerge(p.Root); e != nil {
			return e
		}
		lane, e := vcsHead(p.Root)
		if e != nil {
			return e
		}
		id := vcsBranchTip(p.Root, lane)
		var tip vcsSnapshot
		var preloaded *vcsSnapshot
		if id != "" {
			tip, e = vcsLoadSnapshot(p.Root, id)
			if e != nil {
				return e
			}
			preloaded = &tip
		}
		tree, modes, e := vcsScanTreeWithBase(p.Root, false, preloaded)
		if e != nil {
			return e
		}
		changes := vcsCompareModes(tip.Tree, tree, tip.Modes, modes)
		save := id == "" || len(changes.Added)+len(changes.Modified)+len(changes.Deleted) > 0
		if dry {
			return a.out(map[string]any{"remote": remote, "branch": lane, "snapshot": id, "changes": changes, "would_save": save, "dry_run": true}, "Preview %s -> %s (new snapshot: %t)", lane, remote, save)
		}
		if save {
			if e = vcsCreateSnapshotLocked(p.Root, lane, "", "human", message, &tip); e != nil {
				return e
			}
		}
		pushed, sc, bc, e := pushLaneLocked(p, remote, dst, lane, false)
		if e != nil {
			return e
		}
		return a.out(map[string]any{"remote": remote, "branch": lane, "snapshot": pushed.ID, "saved": save, "snapshots": sc, "blobs": bc}, "Published %s -> %s (%s)", lane, remote, pushed.ID)
	})
}
