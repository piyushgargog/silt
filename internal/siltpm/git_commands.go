package siltpm

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

const gitNetworkTimeout = 2 * time.Minute

func (a *App) gitCommands(root *cobra.Command) {
	group := &cobra.Command{Use: "git", Short: "Exchange Git commits with a configured Git remote"}
	root.AddCommand(group)
	a.gitBridgeCommands(group)
	clone := &cobra.Command{Use: "clone URL [DIRECTORY]", Short: "Clone a repository and link it to a new Silt project", Args: cobra.RangeArgs(1, 2), RunE: a.gitClone}
	clone.Flags().String("branch", "", "Branch to check out")
	group.AddCommand(clone)
	for _, spec := range []struct{ name, help string }{
		{"fetch", "Refresh remote tracking refs without changing the checkout"},
		{"pull", "Fast-forward the current branch with Silt recovery snapshots"},
		{"push", "Push existing commits on the current branch without staging files"},
		{"sync", "Fetch, fast-forward and push the current branch if ahead"},
	} {
		cmd := a.projectCommand(group, spec.name, spec.help, cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
			remote, _ := c.Flags().GetString("remote")
			merge, _ := c.Flags().GetBool("merge")
			return a.gitExchange(p.Root, c.Name(), remote, merge)
		})
		if spec.name == "pull" || spec.name == "sync" {
			cmd.Flags().Bool("merge", false, "Merge cleanly diverged branches. Leave conflicts untouched")
		}
		cmd.Flags().String("remote", "origin", "Configured Git remote name")
	}
}

func (a *App) gitClone(c *cobra.Command, args []string) error {
	src := strings.TrimRight(args[0], "/\\")
	dir := strings.TrimSuffix(src[strings.LastIndexAny(src, "/\\:")+1:], ".git")
	if len(args) == 2 {
		dir = args[1]
	}
	if dir == "" || dir == "." || dir == ".." {
		return fmt.Errorf("provide a new clone directory")
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(a.cwd, dir)
	}
	dir = filepath.Clean(dir)
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		return fail(4, "choose a new directory for clone: %s", dir)
	}
	opts := []string{"clone"}
	if branch, _ := c.Flags().GetString("branch"); branch != "" {
		opts = append(opts, "--branch", branch)
	}
	if _, err := gitExec(a.cwd, gitNetworkTimeout, append(opts, "--", args[0], dir)...); err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Join(dir, ".siltpm")); !os.IsNotExist(err) {
		return fail(4, "cloned to %s but cannot link an existing .siltpm directory", dir)
	}
	// Keep local metadata out of Git without editing the project's .gitignore.
	exclude := filepath.Join(dir, ".git", "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(exclude), 0755); err != nil {
		return err
	}
	f, err := os.OpenFile(exclude, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	_, writeErr := f.WriteString("\n/.siltpm/\n")
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	p := newLocalProject(filepath.Base(dir))
	old := a.cwd
	a.cwd = dir
	defer func() { a.cwd = old }()
	if err = a.link(p); err != nil {
		return fmt.Errorf("cloned to %s but linking failed: %w", dir, err)
	}
	snap, err := vcsCreateSnapshot(dir, "", "", "git", "git clone")
	if err != nil {
		return fmt.Errorf("linked %s but snapshot failed: %w", dir, err)
	}
	return a.out(map[string]any{"directory": dir, "project_id": p.ID, "snapshot": snap.ID}, "Cloned and linked %s (snapshot %s)", dir, snap.ID)
}

func (a *App) gitExchange(root, op, remote string, merge bool) error {
	if root == "" {
		return fail(3, "link a Git repository first")
	}
	top, err := gitRead(root, "rev-parse", "--show-toplevel")
	if err != nil || !samePath(filepath.FromSlash(top), root) {
		return fail(3, "link the Git repository root first")
	}
	if remote == "" || strings.HasPrefix(remote, "-") || strings.ContainsAny(remote, "\r\n") {
		return fmt.Errorf("invalid Git remote name")
	}
	if _, err = gitRead(root, "remote", "get-url", remote); err != nil {
		return fail(3, "unknown Git remote %q", remote)
	}
	result := map[string]any{"operation": op, "remote": remote}
	if op == "fetch" {
		if _, err = gitExec(root, gitNetworkTimeout, "fetch", "--", remote); err != nil {
			return err
		}
		return a.out(result, "Fetched %s", remote)
	}
	ref, err := gitRead(root, "symbolic-ref", "--quiet", "HEAD")
	if err != nil || !strings.HasPrefix(ref, "refs/heads/") {
		return fail(4, "check out a local branch first")
	}
	branch := strings.TrimPrefix(ref, "refs/heads/")
	head, err := gitRead(root, "rev-parse", "--verify", ref)
	if err != nil {
		return fail(4, "create a first commit before git %s", op)
	}
	result["branch"], result["before"] = branch, head
	state := "up to date"
	push := op == "push"
	if op != "push" {
		tracking := "refs/remotes/" + remote + "/" + branch
		if _, err = gitExec(root, gitNetworkTimeout, "fetch", "--", remote, "+"+ref+":"+tracking); err != nil {
			return err
		}
		target, err := gitRead(root, "rev-parse", "--verify", tracking)
		if err != nil {
			return err
		}
		result["remote_commit"] = target
		counts, err := gitRead(root, "rev-list", "--left-right", "--count", head+"..."+target)
		if err != nil {
			return err
		}
		var ahead, behind int
		if _, err = fmt.Sscan(counts, &ahead, &behind); err != nil {
			return err
		}
		result["ahead_before"], result["behind_before"] = ahead, behind
		switch {
		case ahead > 0 && behind > 0:
			if !merge {
				return fail(4, "Git histories diverged (%d ahead, %d behind), retry with --merge to combine clean changes", ahead, behind)
			}
			// Compute the merge without touching the index or starting a conflicted checkout.
			tree, e := gitExec(root, time.Minute, "merge-tree", "--write-tree", head, target)
			if e != nil || len(strings.Fields(tree)) != 1 {
				return fail(4, "Git could not merge cleanly. Checkout unchanged. %v", e)
			}
			merged, e := gitExec(root, time.Minute, "commit-tree", tree, "-p", head, "-p", target, "-m", "Merge "+remote+"/"+branch+" via Silt")
			if e != nil {
				return e
			}
			if err = gitFastForward(root, ref, head, merged, result); err != nil {
				return err
			}
			head, state, push = merged, "merged", op == "sync"
		case behind > 0:
			if err = gitFastForward(root, ref, head, target, result); err != nil {
				return err
			}
			head = target
			state = "fast-forwarded"
		case ahead > 0:
			push = op == "sync"
			state = fmt.Sprintf("%d ahead", ahead)
		}
	}
	if push {
		if _, err = gitExec(root, gitNetworkTimeout, "push", "--no-follow-tags", "--", remote, head+":"+ref); err != nil {
			return err
		}
		state = "pushed"
	}
	result["git_commit"], result["status"], result["pushed"] = head, state, push
	return a.out(result, "%s/%s %s (%s)", remote, branch, state, head[:12])
}

func gitFastForward(root, ref, head, target string, result map[string]any) error {
	return vcsWithLock(root, func() error {
		current, err := gitRead(root, "symbolic-ref", "--quiet", "HEAD")
		if err != nil || current != ref {
			return fail(4, "Git branch changed during fetch, retry")
		}
		sha, err := gitRead(root, "rev-parse", "HEAD")
		if err != nil || sha != head {
			return fail(4, "Git HEAD changed during fetch, retry")
		}
		status, err := gitRead(root, "status", "--porcelain", "--untracked-files=normal", "--", ".", ":(exclude).siltpm")
		if err != nil {
			return err
		}
		if status != "" {
			return fail(4, "working tree has local changes, commit or stash them before pulling")
		}
		for _, tree := range []string{head, target} {
			entries, err := gitRead(root, "ls-tree", "-z", "--name-only", tree)
			if err != nil {
				return err
			}
			for _, entry := range strings.Split(entries, "\x00") {
				if strings.EqualFold(entry, ".siltpm") {
					return fail(4, "Git tree contains reserved .siltpm metadata")
				}
			}
		}
		var before, after vcsSnapshot
		if err = vcsCreateSnapshotLocked(root, "", "", "git", "before git pull "+head, &before); err != nil {
			return err
		}
		if _, err = gitExec(root, 25*time.Second, "merge", "--ff-only", "--no-overwrite-ignore", "--no-autostash", target); err != nil {
			return fail(4, "fast-forward failed (safety snapshot %s): %v", before.ID, err)
		}
		if err = vcsCreateSnapshotLocked(root, "", "", "git", "after git pull "+target, &after); err != nil {
			return fmt.Errorf("Git updated to %s but snapshot failed (safety snapshot %s): %w", target, before.ID, err)
		}
		result["safety_snapshot"], result["snapshot"] = before.ID, after.ID
		return nil
	})
}
