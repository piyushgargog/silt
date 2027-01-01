package siltpm

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/piyushgargog/silt/internal/tagref"
	"github.com/spf13/cobra"
)

type tagSet map[string]tagref.Tag

func loadTags(root string) (tagSet, error) {
	tags := tagSet{}
	data, err := os.ReadFile(filepath.Join(vcsDir(root), "tags.json"))
	if os.IsNotExist(err) {
		return tags, nil
	}
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(data, &tags) != nil || tags == nil {
		return nil, fail(7, "invalid tag registry")
	}
	for name, t := range tags {
		if t.Name != name || t.Validate() != nil {
			return nil, fail(7, "invalid tag %q", name)
		}
	}
	return tags, nil
}
func (tags tagSet) save(root string) error {
	data, err := json.MarshalIndent(tags, "", "  ")
	if err != nil {
		return err
	}
	return vcsWriteAtomic(filepath.Join(vcsDir(root), "tags.json"), data, 0600)
}
func (tags tagSet) ordered() []tagref.Tag {
	out := make([]tagref.Tag, 0, len(tags))
	for _, name := range slices.Sorted(maps.Keys(tags)) {
		out = append(out, tags[name])
	}
	return out
}
func (a *App) tagCommand(grp *cobra.Command) {
	cmd := a.projectCommand(grp, "tag [NAME] [SNAPSHOT_OR_LANE]", "Name a saved snapshot, list tags or delete a local tag", cobra.MaximumNArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		flags := c.Flags()
		list, _ := flags.GetBool("list")
		del, _ := flags.GetBool("delete")
		force, _ := flags.GetBool("force")
		msg, _ := flags.GetString("message")
		msg = strings.TrimSpace(msg)
		if (list && len(args) > 0) || (del && len(args) != 1) || (len(args) == 0 && (force || flags.Changed("message"))) || flags.Changed("message") && msg == "" {
			return fail(2, "use tag --list, tag NAME [REF] [-m MESSAGE] or tag -d NAME")
		}
		return vcsWithLock(p.Root, func() error {
			tags, err := loadTags(p.Root)
			if err != nil {
				return err
			}
			if len(args) == 0 {
				var lines []string
				ordered := tags.ordered()
				for _, t := range ordered {
					lines = append(lines, strings.TrimSpace(t.Name+"  "+t.Snapshot+"  "+t.Message))
				}
				if len(lines) == 0 {
					lines = append(lines, "No tags")
				}
				return a.out(ordered, "%s", strings.Join(lines, "\n"))
			}
			name := args[0]
			if err := tagref.ValidateName(name); err != nil {
				return fail(2, "%v", err)
			}
			old, exists := tags[name]
			if del {
				if !exists {
					return fail(3, "unknown tag %s", name)
				}
				delete(tags, name)
				if err := tags.save(p.Root); err != nil {
					return err
				}
				vcsAppendOp(p.Root, vcsOp{Action: "tag-delete", SnapID: old.Snapshot, Details: name})
				return a.out(old, "Deleted local tag %s (%s)", name, old.Snapshot)
			}
			if exists && !force {
				return fail(4, "tag %s already exists at %s, use --force to replace locally", name, old.Snapshot)
			}
			if vcsBranchTip(p.Root, name) != "" {
				return fail(4, "lane %s already exists", name)
			}
			lane, err := vcsHead(p.Root)
			if err != nil {
				return err
			}
			if name == lane {
				return fail(4, "tag conflicts with current lane")
			}
			ref := vcsBranchTip(p.Root, lane)
			if len(args) == 2 {
				ref = args[1]
			}
			if ref == "" {
				return fail(3, "save a snapshot before tagging")
			}
			snap, err := vcsLoadSnapshot(p.Root, ref)
			if err != nil {
				return err
			}
			t := tagref.Tag{Name: name, Snapshot: snap.ID, Message: msg}
			if err := t.Validate(); err != nil {
				return fail(2, "%v", err)
			}
			tags[name] = t
			if err := tags.save(p.Root); err != nil {
				return err
			}
			vcsAppendOp(p.Root, vcsOp{Action: "tag", Branch: lane, SnapID: snap.ID, Details: fmt.Sprintf("%s previous=%s", name, old.Snapshot)})
			return a.out(t, "Tagged %s as %s", snap.ID, name)
		})
	})
	cmd.Flags().BoolP("list", "l", false, "List local tags and their snapshot IDs")
	cmd.Flags().StringP("message", "m", "", "Attach an annotation")
	cmd.Flags().BoolP("delete", "d", false, "Remove a local tag without deleting history")
	cmd.Flags().BoolP("force", "f", false, "Replace an existing local tag")
	cmd.MarkFlagsMutuallyExclusive("list", "delete", "force")
	cmd.MarkFlagsMutuallyExclusive("list", "delete", "message")
}
