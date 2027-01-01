package siltpm

import (
	"context"
	"fmt"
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

// ensureSiltIgnored prevents .siltpm/ local VCS objects from ever leaking into Git commits.
func ensureSiltIgnored(root string) error {
	path := filepath.Join(root, ".gitignore")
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
		return nil, fail(3, "no .git repository in %s (run git init and add origin remote first)", p.Root)
	}
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return nil, fmt.Errorf("commit message required")
	}
	if remote == "" {
		remote = "origin"
	}
	if branch == "" {
		cur, err := gitRead(p.Root, "symbolic-ref", "--quiet", "--short", "HEAD")
		if err != nil || cur == "" {
			branch = "main"
		} else {
			branch = cur
		}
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
	if err := ensureSiltIgnored(p.Root); err != nil {
		return nil, err
	}
	var snap vcsSnapshot
	if err := vcsWithLock(p.Root, func() error {
		return vcsCreateSnapshotLocked(p.Root, "", "", "human", "publish: "+msg, &snap)
	}); err != nil {
		return nil, err
	}
	if !noAdd {
		if _, err := gitExec(p.Root, 30*time.Second, "add", "-A"); err != nil {
			return nil, err
		}
	}
	// Commit only if there are staged changes; still push unpushed commits cleanly.
	staged, err := gitExec(p.Root, 15*time.Second, "diff", "--cached", "--name-only")
	if err != nil {
		return nil, err
	}
	committed := false
	if strings.TrimSpace(staged) != "" {
		fullMsg := fmt.Sprintf("%s\n\nSilt-Snapshot: %s (%s)", msg, snap.ID, snap.Branch)
		if _, err = gitExec(p.Root, 30*time.Second, "commit", "-m", fullMsg); err != nil {
			return nil, err
		}
		committed = true
	}
	if _, err = gitExec(p.Root, 2*time.Minute, "push", remote, branch); err != nil {
		return nil, err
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
	pub := a.projectCommand(grp, "publish MESSAGE", "Snapshot, commit, and push directly to GitHub in one command", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		remote, _ := c.Flags().GetString("remote")
		branch, _ := c.Flags().GetString("branch")
		noAdd, _ := c.Flags().GetBool("no-add")
		dryRun, _ := c.Flags().GetBool("dry-run")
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
	pub.Flags().String("remote", "origin", "Git remote name (default: origin)")
	pub.Flags().String("branch", "", "Target Git branch (default: current branch)")
	pub.Flags().Bool("no-add", false, "Commit only already-staged Git changes")
	pub.Flags().Bool("dry-run", false, "Preview changes without committing or pushing")
}
