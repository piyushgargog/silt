package siltpm

import (
	"github.com/piyushgargog/silt/internal/tagref"
	"github.com/spf13/cobra"
	"strings"
	"time"
)

func gitTrailer(root, ref string) (string, error) {
	raw, e := gitRead(root, "log", "-1", "--pretty=%(trailers:key=Silt-Snapshot,valueonly)", ref)
	if e != nil {
		return "", e
	}
	parts := strings.Fields(raw)
	if len(parts) == 0 || !tagref.IsSnapshot(parts[0]) || strings.Contains(strings.TrimSpace(raw), "\n") {
		return "", fail(4, "expected one Silt-Snapshot trailer")
	}
	return parts[0], nil
}

func (a *App) exportGitTag(p *Project, name, snap, msg string, sign bool) error {
	if tagref.ValidateName(name) != nil {
		return fail(2, "invalid tag")
	}
	tags, e := loadTags(p.Root)
	if e != nil {
		return e
	}
	if tags[name].Snapshot != snap {
		return fail(4, "Silt tag no longer matches release")
	}
	sha, e := gitRead(p.Root, "rev-parse", "--verify", "HEAD")
	if e != nil {
		return e
	}
	trailer, e := gitTrailer(p.Root, sha)
	if e != nil {
		return e
	}
	if trailer != snap {
		return fail(4, "Git HEAD must reference Silt snapshot %s", snap)
	}
	opts := []string{"tag"}
	if msg == "" {
		msg = name
	}
	if sign {
		opts = append(opts, "-s")
	} else {
		opts = append(opts, "-a")
	}
	opts = append(opts, "-m", msg, "--", name, sha)
	if _, e = gitExec(p.Root, time.Minute, opts...); e != nil {
		return e
	}
	return a.out(map[string]any{"tag": name, "commit": sha, "signed": sign}, "Created local Git tag %s at %s", name, sha)
}

func (a *App) gitBridgeCommands(g *cobra.Command) {
	for _, op := range []string{"tag-import", "tag-export", "tag-verify", "tag-push"} {
		cmd := a.projectCommand(g, op+" NAME", "Bridge a named Git tag with a verified Silt snapshot reference", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
			if p.Root == "" {
				return fail(3, "link a Git repository")
			}
			name := args[0]
			if e := tagref.ValidateName(name); e != nil {
				return e
			}
			ref := "refs/tags/" + name
			return vcsWithLock(p.Root, func() error {
				tags, e := loadTags(p.Root)
				if e != nil {
					return e
				}
				if op == "tag-export" {
					t, ok := tags[name]
					if !ok {
						return fail(3, "unknown Silt tag")
					}
					sign, _ := c.Flags().GetBool("sign")
					return a.exportGitTag(p, name, t.Snapshot, t.Message, sign)
				}
				if op == "tag-verify" {
					if _, e := gitExec(p.Root, time.Minute, "verify-tag", "--", name); e != nil {
						return e
					}
					return a.out(name, "Verified signature on %s", name)
				}
				id, e := gitTrailer(p.Root, ref)
				if e != nil {
					return e
				}
				if _, e = vcsLoadSnapshot(p.Root, id); e != nil {
					return e
				}
				if op == "tag-push" {
					if tags[name].Snapshot != id {
						return fail(4, "local tag mismatch")
					}
					yes, _ := c.Flags().GetBool("yes")
					if !yes {
						return fail(5, "pass --yes to push this Git tag and potentially trigger a release")
					}
					remote, _ := c.Flags().GetString("remote")
					if remote == "" || strings.HasPrefix(remote, "-") {
						return fail(2, "invalid remote")
					}
					if _, e = gitRead(p.Root, "remote", "get-url", remote); e != nil {
						return e
					}
					if _, e = gitExec(p.Root, gitNetworkTimeout, "push", "--no-follow-tags", "--", remote, ref+":"+ref); e != nil {
						return e
					}
					return a.out(name, "Pushed Git tag %s", name)
				}
				if vcsBranchTip(p.Root, name) != "" {
					return fail(4, "lane name collision")
				}
				if old, ok := tags[name]; ok && old.Snapshot != id {
					return fail(4, "local tag differs")
				}
				if _, ok := tags[name]; !ok {
					msg, e := gitRead(p.Root, "for-each-ref", "--format=%(contents:subject)", ref)
					if e != nil {
						return e
					}
					t := tagref.Tag{Name: name, Snapshot: id, Message: msg}
					if e = t.Validate(); e != nil {
						return e
					}
					tags[name] = t
					if e = tags.save(p.Root); e != nil {
						return e
					}
				}
				return a.out(tags[name], "Imported %s at %s", name, id)
			})
		})
		if op == "tag-export" {
			cmd.Flags().Bool("sign", false, "Use Git signing")
		}
		if op == "tag-push" {
			cmd.Flags().Bool("yes", false, "Confirm external tag push")
			cmd.Flags().String("remote", "origin", "Configured Git remote")
		}
	}
	for _, op := range []string{"status", "log", "diff", "branch", "remote", "tags"} {
		a.projectCommand(g, op, "Read Git "+op, cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
			if p.Root == "" {
				return fail(3, "link a repository")
			}
			opts := map[string][]string{"status": {"status", "--short", "--branch"}, "log": {"log", "--oneline", "-30"}, "branch": {"branch", "--list"}, "remote": {"remote"}, "tags": {"tag", "--list"}, "diff": {"diff", "--no-ext-diff", "--no-textconv"}}[op]
			text, e := gitRead(p.Root, opts...)
			if e != nil {
				return e
			}
			return a.out(text, "%s", text)
		})
	}
}
