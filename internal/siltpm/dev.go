package siltpm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type RepoInfo struct {
	Alias, Path, Branch, Head string
	Changes                   int
}
type Shortcut struct {
	Name, Directory, Executable string
	Args                        []string
}

var validAlias = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_-]{0,47}$")

func gitRead(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks", "-c", "core.fsmonitor=false", "-C", dir}, args...)...)
	var buf limitedLog
	cmd.Stdout = &buf
	if e := cmd.Run(); e != nil {
		return "", fail(6, "cannot read Git metadata at %q: %v", dir, e)
	}
	if buf.overflow {
		return "", fmt.Errorf("Git output too large")
	}
	return strings.TrimSuffix(strings.TrimSuffix(buf.String(), "\n"), "\r"), nil
}
func repoInfo(name, path string) (RepoInfo, error) {
	root, e := gitRead(path, "rev-parse", "--show-toplevel")
	if e != nil {
		return RepoInfo{}, e
	}
	root = filepath.FromSlash(root)
	if !samePath(root, path) {
		return RepoInfo{}, fmt.Errorf("link the repository root %q explicitly", root)
	}
	r := RepoInfo{Alias: name, Path: root}
	r.Branch, _ = gitRead(root, "symbolic-ref", "--quiet", "--short", "HEAD")
	if r.Branch == "" {
		r.Branch = "detached"
	}
	r.Head, _ = gitRead(root, "rev-parse", "--verify", "HEAD")
	st, e := gitRead(root, "status", "--porcelain", "--untracked-files=normal")
	if e != nil {
		return r, e
	}
	if st != "" {
		r.Changes = 1 + strings.Count(st, "\n")
	}
	return r, nil
}
func (a *App) repo(p *Project, c *cobra.Command, args []string) error {
	if p.Repos == nil {
		p.Repos = map[string]string{}
	}
	repos := map[string]string{}
	if p.Root != "" {
		if _, e := os.Stat(filepath.Join(p.Root, ".git")); e == nil {
			repos["main"] = p.Root
		}
	}
	for name, dir := range p.Repos {
		repos[name] = dir
	}
	if len(args) == 0 {
		names := []string{}
		for name := range repos {
			names = append(names, name)
		}
		slices.Sort(names)
		info := []RepoInfo{}
		lines := []string{}
		for _, name := range names {
			r, e := repoInfo(name, repos[name])
			if e != nil {
				return e
			}
			info = append(info, r)
			lines = append(lines, fmt.Sprintf("%-12s %s  %.10s  %d changes  %s", r.Alias, r.Branch, r.Head, r.Changes, r.Path))
		}
		if len(lines) == 0 {
			lines = append(lines, "Link a repository with siltpm repo add NAME PATH")
		}
		return a.out(info, "%s", strings.Join(lines, "\n"))
	}
	if len(args) == 3 && args[0] == "add" {
		name := args[1]
		if !validAlias.MatchString(name) || name == "main" {
			return fmt.Errorf("use an alias other than main")
		}
		if _, ok := repos[name]; ok {
			return fail(4, "alias exists")
		}
		path, e := filepath.Abs(args[2])
		if e != nil {
			return e
		}
		r, e := repoInfo(name, path)
		if e != nil {
			return e
		}
		p.Repos[name] = r.Path
		return a.change(p, "Linked repository "+name, r)
	}
	if len(args) == 2 && args[0] == "remove" {
		if p.Repos[args[1]] == "" {
			return fail(3, "unknown extra repository")
		}
		delete(p.Repos, args[1])
		return a.change(p, "Unlinked "+args[1], args[1])
	}
	if len(args) == 3 && args[0] == "attach" {
		t := p.task(args[1])
		if t == nil {
			return fail(3, "unknown task")
		}
		name, _ := c.Flags().GetString("repo")
		dir := repos[name]
		if dir == "" {
			return fail(3, "unknown repository")
		}
		sha, e := gitRead(dir, "rev-parse", "--verify", "--end-of-options", args[2]+"^{commit}")
		if e != nil {
			return e
		}
		entry, e := p.record("resource", t.ID, "Git "+name+" · "+sha, "", false)
		if e != nil {
			return e
		}
		return a.change(p, "Linked "+t.ID+" to "+sha, entry)
	}
	return fmt.Errorf("use repo, repo add NAME PATH, repo remove NAME, or repo attach TASK REV")
}

// Shortcuts are local-only. Never load executable definitions from .siltpm.
func (a *App) shortcut(p *Project, c *cobra.Command, args []string) error {
	if p.Commands == nil {
		p.Commands = map[string]Shortcut{}
	}
	if len(args) == 0 {
		lines := []string{}
		for name, v := range p.Commands {
			lines = append(lines, name+"  "+v.Executable+" "+strings.Join(v.Args, " "))
		}
		slices.Sort(lines)
		return a.out(p.Commands, "%s", strings.Join(lines, "\n"))
	}
	if len(args) < 2 || !validAlias.MatchString(args[1]) {
		return fmt.Errorf("use command add NAME -- PROGRAM [ARGS], run NAME, or remove NAME")
	}
	name := args[1]
	v, ok := p.Commands[name]
	if args[0] == "add" && len(args) >= 3 {
		if ok {
			return fail(4, "remove the previous command first")
		}
		if p.Root == "" {
			return fmt.Errorf("link a directory first")
		}
		path, e := exec.LookPath(args[2])
		if e != nil {
			return e
		}
		path, e = filepath.Abs(path)
		if e != nil {
			return e
		}
		v = Shortcut{Name: name, Directory: p.Root, Executable: path, Args: args[3:]}
		p.Commands[name] = v
		return a.change(p, "Registered "+name, v)
	}
	if !ok {
		return fail(3, "unknown command")
	}
	if args[0] == "remove" {
		delete(p.Commands, name)
		return a.change(p, "Removed "+name, name)
	}
	if args[0] != "run" || len(args) != 2 {
		return fmt.Errorf("use command run NAME")
	}
	if !samePath(v.Directory, p.Root) {
		return fail(4, "folder changed, register command again")
	}
	preview, _ := json.Marshal(append([]string{v.Executable}, v.Args...))
	yes, _ := c.Flags().GetBool("yes")
	if !yes {
		return a.out(v, "Preview in %s\n%s\nAdd --yes to run this trusted command on the host", p.Root, preview)
	}
	limit, _ := c.Flags().GetDuration("timeout")
	if limit <= 0 || limit > time.Hour {
		return fmt.Errorf("invalid timeout")
	}
	ctx, cancel := context.WithTimeout(c.Context(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, v.Executable, v.Args...)
	cmd.Dir = p.Root
	cmd.WaitDelay = 2 * time.Second
	var log limitedLog
	cmd.Stdout = &log
	cmd.Stderr = &log
	err := cmd.Run()
	status := "passed"
	if err != nil {
		status = "failed"
	}
	if log.overflow {
		log.WriteString("\n[truncated]")
	}
	if e := a.save(p, "Command "+name+" "+status, nil); e != nil {
		return e
	}
	if err != nil {
		return fail(7, "%s: %v\n%s", name, err, log.String())
	}
	return a.out(map[string]any{"status": status, "output": log.String()}, "%s", strings.TrimSpace(log.String()))
}
func (a *App) devCommands(root *cobra.Command) {
	a.projectCommand(root, "repo [add|remove|attach] [ARGS...]", "Read Git state and link commits to tasks", cobra.MaximumNArgs(3), a.repo).Flags().String("repo", "main", "Repository alias for attach")
	c := a.projectCommand(root, "command [add|run|remove] [ARGS...]", "Manage local commands, preview before running", cobra.ArbitraryArgs, a.shortcut)
	c.Flags().Bool("yes", false, "Execute this command on the host")
	c.Flags().Duration("timeout", 5*time.Minute, "Maximum run duration")
}
