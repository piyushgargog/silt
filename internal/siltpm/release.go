package siltpm

import (
	"encoding/json"
	"fmt"
	"github.com/piyushgargog/silt/internal/tagref"
	"github.com/spf13/cobra"
	"golang.org/x/mod/semver"
	"maps"
	"math/big"
	"slices"
	"strings"
	"time"
)

type releaseRecord struct {
	Version, Snapshot, Since, State, Notes string
	Tasks, Agents, Open                    []string
	At                                     time.Time
}

func releases(p *Project) map[string]releaseRecord {
	out := map[string]releaseRecord{}
	for _, e := range p.Entries {
		if e.Kind != "release" || !strings.HasPrefix(e.Body, "SiltRelease/1 ") {
			continue
		}
		var r releaseRecord
		if json.Unmarshal([]byte(strings.TrimPrefix(e.Body, "SiltRelease/1 ")), &r) == nil && semver.IsValid(r.Version) {
			out[r.Version] = r
		}
	}
	return out
}
func latestVersion(tags tagSet, root, tip string) string {
	latest := ""
	for name, t := range tags {
		if semver.IsValid(name) && semver.Compare(name, latest) > 0 && vcsIsAncestor(root, t.Snapshot, tip) {
			latest = name
		}
	}
	return latest
}
func bumpVersion(current, kind string) (string, error) {
	idx := slices.Index([]string{"major", "minor", "patch"}, kind)
	if idx < 0 {
		return "", fail(2, "choose major, minor or patch")
	}
	base := strings.TrimPrefix(semver.Canonical(current), "v")
	base, _, _ = strings.Cut(base, "-")
	if base == "" {
		base = "0.0.0"
	}
	parts := strings.Split(base, ".")
	if !(idx == 2 && semver.Prerelease(current) != "") {
		n, ok := new(big.Int).SetString(parts[idx], 10)
		if !ok {
			return "", fail(2, "invalid version")
		}
		parts[idx] = n.Add(n, big.NewInt(1)).String()
		for i := idx + 1; i < 3; i++ {
			parts[i] = "0"
		}
	}
	return "v" + strings.Join(parts, "."), nil
}
func releaseNotes(p *Project, tip, since, name string) (releaseRecord, error) {
	r := releaseRecord{Version: name, Snapshot: tip, Since: since, State: "draft", At: time.Now().UTC()}
	if tip == "" {
		return r, fail(3, "save a snapshot first")
	}
	exclude := map[string]bool{}
	walk := func(id string, seen map[string]bool, collect bool) ([]string, error) {
		todo := []string{id}
		var lines []string
		for len(todo) > 0 {
			key := todo[0]
			todo = todo[1:]
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			s, e := vcsLoadSnapshot(p.Root, key)
			if e != nil {
				return nil, e
			}
			todo = append(todo, s.allParents()...)
			if !collect {
				continue
			}
			lines = append(lines, fmt.Sprintf("- %s (%s %s %s)", s.Message, s.ID, s.Agent, s.Task))
			if s.Agent != "" && !slices.Contains(r.Agents, s.Agent) {
				r.Agents = append(r.Agents, s.Agent)
			}
			if s.Task != "" && !slices.Contains(r.Tasks, s.Task) {
				r.Tasks = append(r.Tasks, s.Task)
			}
		}
		return lines, nil
	}
	if since != "" {
		b, e := vcsLoadSnapshot(p.Root, since)
		if e != nil {
			return r, e
		}
		if !vcsIsAncestor(p.Root, b.ID, tip) {
			return r, fail(4, "baseline is not an ancestor")
		}
		if _, e = walk(b.ID, exclude, false); e != nil {
			return r, e
		}
	}
	lines, e := walk(tip, exclude, true)
	if e != nil {
		return r, e
	}
	for _, t := range p.Tasks {
		if t.Deleted == nil && t.State != "done" && len(p.children(t.ID)) == 0 {
			r.Open = append(r.Open, t.ID)
		}
	}
	r.Notes = "## " + name + "\n" + strings.Join(lines, "\n")
	if len(r.Tasks) > 0 {
		r.Notes += "\n\n### Linked tasks\n"
		for _, id := range r.Tasks {
			if t := p.task(id); t != nil {
				r.Notes += fmt.Sprintf("- %s %s [%s]\n", id, t.Title, p.status(t))
			}
		}
	}
	if len(r.Open) > 0 {
		r.Notes += "\nOpen tasks: " + strings.Join(r.Open, ", ")
	}
	return r, nil
}
func (a *App) recordRelease(p *Project, r releaseRecord) error {
	r.At = time.Now().UTC()
	b, e := json.Marshal(r)
	if e != nil {
		return e
	}
	if _, e = p.record("release", "", "SiltRelease/1 "+string(b), "", false); e != nil {
		return e
	}
	return a.change(p, "Release "+r.Version+" "+r.State, r)
}
func (a *App) releaseCommands(root, group *cobra.Command) {
	rollback := a.projectCommand(group, "rollback VERSION", "Restore a published tree as a new snapshot on the current lane", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		r, ok := releases(p)[args[0]]
		if !ok || r.State != "published" || p.Root == "" {
			return fail(4, "choose a published local release in a linked project")
		}
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to restore the release tree")
		}
		return vcsWithLock(p.Root, func() error {
			if e := noPendingMerge(p.Root); e != nil {
				return e
			}
			lane, tip, e := cleanTip(p.Root)
			if e != nil {
				return e
			}
			tags, e := loadTags(p.Root)
			if e != nil {
				return e
			}
			if tags[r.Version].Snapshot != r.Snapshot || !vcsIsAncestor(p.Root, r.Snapshot, tip.ID) {
				return fail(4, "release tag moved or is not in this lane's history")
			}
			target, e := vcsLoadSnapshot(p.Root, r.Snapshot)
			if e != nil {
				return e
			}
			if maps.Equal(tip.Tree, target.Tree) && vcsEqualExec(tip.Modes, target.Modes) {
				return fail(4, "already at release tree")
			}
			next, e := writeDetached(p.Root, lane, []string{tip.ID}, "", "human", "Rollback to "+r.Version, target.Tree, target.Modes)
			if e != nil {
				return e
			}
			if e = checkout(p.Root, vcsFilterTreeSparse(target.Tree, vcsLoadSparse(p.Root)), target.Modes, func() error { return vcsSetBranchTip(p.Root, lane, next.ID) }); e != nil {
				return e
			}
			vcsAppendOp(p.Root, vcsOp{Action: "rollback", Branch: lane, SnapID: next.ID, Details: "previous=" + tip.ID + " release=" + r.Version})
			return a.out(next, "Restored %s as %s (previous %s)", r.Version, next.ID, tip.ID)
		})
	})
	rollback.Flags().Bool("yes", false, "Restore the published files locally")
	head := func(p *Project) (string, tagSet, error) {
		if p.Root == "" {
			return "", nil, fail(3, "link a directory first")
		}
		lane, e := vcsHead(p.Root)
		if e != nil {
			return "", nil, e
		}
		tags, e := loadTags(p.Root)
		return vcsBranchTip(p.Root, lane), tags, e
	}
	v := a.projectCommand(root, "version", "Show the highest reachable semantic tag", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		tip, tags, e := head(p)
		if e != nil {
			return e
		}
		name := latestVersion(tags, p.Root, tip)
		if name == "" {
			name = "unreleased"
		}
		return a.out(name, "%s", name)
	})
	bump := a.projectCommand(v, "bump PART", "Preview a major, minor or patch bump. Use --apply to draft it", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		tip, tags, e := head(p)
		if e != nil {
			return e
		}
		since := latestVersion(tags, p.Root, tip)
		name, e := bumpVersion(since, args[0])
		if e != nil {
			return e
		}
		if _, ok := tags[name]; ok || releases(p)[name].Version != "" {
			return fail(4, "version %s already exists", name)
		}
		if ok, _ := c.Flags().GetBool("apply"); !ok {
			return a.out(name, "%s", name)
		}
		r, e := releaseNotes(p, tip, since, name)
		if e != nil {
			return e
		}
		return a.recordRelease(p, r)
	})
	bump.Flags().Bool("apply", false, "Record a draft only")
	for _, spec := range []struct {
		parent *cobra.Command
		use    string
		args   cobra.PositionalArgs
	}{
		{root, "changelog", cobra.NoArgs}, {group, "create VERSION", cobra.ExactArgs(1)}, {group, "preview VERSION", cobra.ExactArgs(1)},
	} {
		cmd := a.projectCommand(spec.parent, spec.use, "Build notes from reachable snapshots and linked tasks", spec.args, func(p *Project, c *cobra.Command, args []string) error {
			tip, tags, e := head(p)
			if e != nil {
				return e
			}
			if ref, _ := c.Flags().GetString("to"); ref != "" {
				s, e := vcsLoadSnapshot(p.Root, ref)
				if e != nil {
					return e
				}
				tip = s.ID
			}
			name := "Unreleased"
			if len(args) > 0 {
				name = args[0]
				if !semver.IsValid(name) || strings.Count(strings.Split(strings.Split(name, "-")[0], "+")[0], ".") != 2 || tagref.ValidateName(name) != nil {
					return fail(2, "use vMAJOR.MINOR.PATCH with optional prerelease or build metadata")
				}
				if releases(p)[name].Version != "" || tags[name].Name != "" {
					return fail(4, "version already exists")
				}
			}
			since, _ := c.Flags().GetString("since")
			if !c.Flags().Changed("since") {
				since = latestVersion(tags, p.Root, tip)
			}
			r, e := releaseNotes(p, tip, since, name)
			if e != nil {
				return e
			}
			if c.Name() == "create" {
				return a.recordRelease(p, r)
			}
			return a.out(r, "%s", r.Notes)
		})
		cmd.Flags().String("since", "", "Exclude history reachable from this ref")
		cmd.Flags().String("to", "", "Target snapshot, lane or tag")
	}
	a.projectCommand(group, "list", "List releases in semantic version order", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		rows := []releaseRecord{}
		for _, r := range releases(p) {
			rows = append(rows, r)
		}
		slices.SortFunc(rows, func(x, y releaseRecord) int { return semver.Compare(y.Version, x.Version) })
		var lines []string
		for _, r := range rows {
			lines = append(lines, r.Version+" "+r.State+" "+r.Snapshot)
		}
		return a.out(rows, "%s", strings.Join(lines, "\n"))
	})
	for _, op := range []string{"show", "approve", "publish", "withdraw", "git-tag"} {
		cmd := a.projectCommand(group, op+" VERSION", "Inspect, approve, tag locally or withdraw a release", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
			r, ok := releases(p)[args[0]]
			if !ok {
				return fail(3, "unknown release")
			}
			if op == "show" {
				return a.out(r, "%s · %s\n%s", r.State, r.Snapshot, r.Notes)
			}
			if p.Root == "" {
				return fail(3, "link a folder first")
			}
			return vcsWithLock(p.Root, func() error {
				if _, e := vcsLoadSnapshot(p.Root, r.Snapshot); e != nil {
					return e
				}
				switch op {
				case "approve":
					if r.State != "draft" {
						return fail(4, "expected draft")
					}
					r.State = "approved"
				case "withdraw":
					if r.State == "withdrawn" {
						return fail(4, "already withdrawn")
					}
					r.State = "withdrawn"
				case "publish":
					if r.State != "approved" {
						return fail(4, "approve the draft first")
					}
					tags, e := loadTags(p.Root)
					if e != nil {
						return e
					}
					if vcsBranchTip(p.Root, r.Version) != "" {
						return fail(4, "version conflicts with a lane")
					}
					t := tagref.Tag{Name: r.Version, Snapshot: r.Snapshot, Message: "Release " + r.Version}
					if old, exists := tags[r.Version]; exists && old != t {
						return fail(4, "version tag already exists")
					}
					tags[r.Version] = t
					if e = tags.save(p.Root); e != nil {
						return e
					}
					r.State = "published"
				case "git-tag":
					if r.State != "published" {
						return fail(4, "publish the local release first")
					}
					sign, _ := c.Flags().GetBool("sign")
					return a.exportGitTag(p, r.Version, r.Snapshot, r.Notes, sign)
				}
				return a.recordRelease(p, r)
			})
		})
		if op == "git-tag" {
			cmd.Flags().Bool("sign", false, "Sign using the configured Git signing key")
		}
	}
	a.registerReleaseBridgeCommands(group)
}
