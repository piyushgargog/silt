package siltpm

import (
	"bytes"
	"encoding/json"
	"github.com/piyushgargog/silt/internal/tagref"
	"github.com/spf13/cobra"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type pendingMerge struct {
	Lane, Ours, Theirs string
	Paths              []string
}

func pendingPath(root string) string { return filepath.Join(vcsDir(root), "merge.json") }
func writePending(root string, m pendingMerge) error {
	raw, _ := json.Marshal(m)
	return vcsWriteAtomic(pendingPath(root), raw, 0600)
}
func noPendingMerge(root string) error {
	if _, e := os.Lstat(pendingPath(root)); !os.IsNotExist(e) {
		return fail(4, "finish the pending merge with snap save or snap abort")
	}
	return nil
}
func readPending(root string) (pendingMerge, error) {
	var m pendingMerge
	b, e := os.ReadFile(pendingPath(root))
	if e != nil {
		return m, e
	}
	if json.Unmarshal(b, &m) != nil || !tagref.IsSnapshot(m.Ours) || !tagref.IsSnapshot(m.Theirs) {
		return m, fail(7, "invalid merge record")
	}
	lane, e := vcsHead(root)
	if e != nil || lane != m.Lane || vcsBranchTip(root, lane) != m.Ours {
		return m, fail(4, "merge baseline changed")
	}
	return m, nil
}
func saveWithMerge(root, task, agent, msg string, out *vcsSnapshot) error {
	m, e := readPending(root)
	if os.IsNotExist(e) {
		return vcsCreateSnapshotLocked(root, "", task, agent, msg, out)
	}
	if e != nil {
		return e
	}
	if _, e = vcsLoadSnapshot(root, m.Theirs); e != nil {
		return e
	}
	tree, modes, e := vcsScanTreeWithModes(root, true)
	if e != nil {
		return e
	}
	for _, rel := range m.Paths {
		if h := tree[rel]; h != "" {
			data, e := vcsReadBlob(root, h)
			if e != nil {
				return e
			}
			if bytes.Contains(data, []byte("<<<<<<< ")) && bytes.Contains(data, []byte(">>>>>>> ")) {
				return fail(4, "resolve markers in %s", rel)
			}
		}
	}
	*out, e = vcsSaveSnapshotObj(root, m.Lane, []string{m.Ours, m.Theirs}, task, agent, msg, tree, modes)
	if e != nil {
		return e
	}
	vcsAppendOp(root, vcsOp{Action: "merge-resolved", SnapID: out.ID, Branch: m.Lane})
	return os.Remove(pendingPath(root))
}

func firstParentRange(root, start, stop string) ([]vcsSnapshot, error) {
	list := []vcsSnapshot{}
	seen := map[string]bool{}
	for start != stop {
		if start == "" || seen[start] {
			return nil, fail(4, "range is not on first-parent history")
		}
		seen[start] = true
		s, e := vcsLoadSnapshot(root, start)
		if e != nil {
			return nil, e
		}
		list = append(list, s)
		start = s.Parent
	}
	return list, nil
}
func baseOf(root string, s vcsSnapshot) (vcsSnapshot, error) {
	if s.Parent == "" {
		return vcsSnapshot{}, nil
	}
	return vcsLoadSnapshot(root, s.Parent)
}
func copyState(s vcsSnapshot) vcsSnapshot {
	v := vcsSnapshot{Tree: map[string]string{}, Modes: map[string]uint32{}}
	maps.Copy(v.Tree, s.Tree)
	maps.Copy(v.Modes, s.Modes)
	return v
}

// Apply a three-way change without modifying the checkout on conflict.
func applyDelta(root string, onto, base, source vcsSnapshot) (vcsSnapshot, error) {
	next := copyState(onto)
	paths := map[string]bool{}
	for path := range base.Tree {
		paths[path] = true
	}
	for path := range source.Tree {
		paths[path] = true
	}
	for path := range paths {
		at := func(s vcsSnapshot) checkoutFile { return checkoutFile{s.Tree[path], s.Modes[path]} }
		b, x, y := at(base), at(onto), at(source)
		if b == y || x == y {
			continue
		}
		if b != x {
			if b.Hash == "" || x.Hash == "" || y.Hash == "" || b.Mode != x.Mode || x.Mode != y.Mode || x.Mode >= gitSymlink {
				return next, fail(4, "history conflict at %s", path)
			}
			old, e := vcsReadBlob(root, b.Hash)
			if e != nil {
				return next, e
			}
			left, e := vcsReadBlob(root, x.Hash)
			if e != nil {
				return next, e
			}
			right, e := vcsReadBlob(root, y.Hash)
			if e != nil {
				return next, e
			}
			merged, conflict := merge3Text(old, left, right, "current", "incoming")
			if conflict {
				return next, fail(4, "history conflict at %s, checkout unchanged", path)
			}
			y.Hash, e = vcsWriteBlob(root, merged)
			if e != nil {
				return next, e
			}
		}
		delete(next.Modes, path)
		if y.Hash == "" {
			delete(next.Tree, path)
		} else {
			next.Tree[path] = y.Hash
			if y.Mode != 0 {
				next.Modes[path] = y.Mode
			}
		}
	}
	return next, nil
}

func cleanTip(root string) (string, vcsSnapshot, error) {
	lane, e := vcsHead(root)
	if e != nil {
		return "", vcsSnapshot{}, e
	}
	tip, e := vcsLoadSnapshot(root, vcsBranchTip(root, lane))
	if e != nil {
		return lane, tip, e
	}
	tree, modes, e := vcsScanTreeWithModes(root, false)
	if e != nil {
		return lane, tip, e
	}
	if !maps.Equal(tree, tip.Tree) || !vcsEqualExec(modes, tip.Modes) {
		return lane, tip, fail(4, "save or stash local changes first")
	}
	return lane, tip, nil
}

func (a *App) historyCommands(g *cobra.Command) {
	for _, op := range []string{"revert", "cherry-pick", "rebase"} {
		cmd := a.projectCommand(g, op+" REF", "Replay snapshot changes on a clean lane", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
			root := p.Root
			if root == "" {
				return fail(3, "link a folder first")
			}
			return vcsWithLock(root, func() error {
				if e := noPendingMerge(root); e != nil {
					return e
				}
				lane, tip, e := cleanTip(root)
				if e != nil {
					return e
				}
				target, e := vcsLoadSnapshot(root, args[0])
				if e != nil {
					return e
				}
				parent := tip
				series := []vcsSnapshot{target}
				if op == "rebase" {
					lca, e := vcsFindLCA(root, tip.ID, target.ID)
					if e != nil {
						return e
					}
					if lca == "" {
						return fail(4, "unrelated histories")
					}
					series, e = firstParentRange(root, tip.ID, lca)
					if e != nil {
						return e
					}
					slices.Reverse(series)
					parent = target
					for _, s := range series {
						if len(s.allParents()) > 1 {
							return fail(4, "rebase requires linear history")
						}
					}
					if order, _ := c.Flags().GetStringSlice("order"); len(order) > 0 {
						byID := map[string]vcsSnapshot{}
						for _, s := range series {
							byID[s.ID] = s
						}
						series = nil
						for _, id := range order {
							s, ok := byID[id]
							if !ok {
								return fail(4, "unknown or duplicate replay ID %s", id)
							}
							series = append(series, s)
							delete(byID, id)
						}
						if len(byID) != 0 {
							return fail(4, "include all snapshots in --order")
						}
					}
				}
				states := []vcsSnapshot{}
				state := parent
				for _, s := range series {
					b, e := baseOf(root, s)
					if e != nil {
						return e
					}
					src := s
					if op == "revert" {
						b, src = s, b
					}
					state, e = applyDelta(root, state, b, src)
					if e != nil {
						return e
					}
					states = append(states, state)
				}
				dry, _ := c.Flags().GetBool("dry-run")
				ids := []string{}
				for _, v := range series {
					ids = append(ids, v.ID)
				}
				if dry {
					return a.out(ids, "Replay plan %s", strings.Join(ids, ", "))
				}
				if op == "rebase" {
					yes, _ := c.Flags().GetBool("yes")
					if !yes {
						return fail(5, "inspect --dry-run, pass --yes to rewrite this lane")
					}
				}
				e = checkout(root, vcsFilterTreeSparse(state.Tree, vcsLoadSparse(root)), state.Modes, func() error {
					for i, v := range states {
						s := series[i]
						msg := s.Message
						if op != "rebase" {
							msg = op + " " + s.ID + " " + s.Message
						}
						parent, e = writeDetached(root, lane, []string{parent.ID}, s.Task, s.Agent, msg, v.Tree, v.Modes)
						if e != nil {
							return e
						}
					}
					return vcsSetBranchTip(root, lane, parent.ID)
				})
				if e != nil {
					return e
				}
				vcsAppendOp(root, vcsOp{Action: op, Branch: lane, SnapID: parent.ID, Details: "previous=" + tip.ID + " source=" + target.ID})
				return a.out(map[string]string{"previous": tip.ID, "tip": parent.ID}, "%s %s (previous %s)", op, parent.ID, tip.ID)
			})
		})
		cmd.Flags().Bool("dry-run", false, "Check for conflicts and print the replay order")
		if op == "rebase" {
			cmd.Flags().Bool("yes", false, "Rewrite the current lane")
			cmd.Flags().StringSlice("order", nil, "Explicit replay order of all snapshot IDs")
		}
	}
	abort := a.projectCommand(g, "abort", "Restore the pre-merge snapshot", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a folder first")
		}
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to discard conflict edits")
		}
		return vcsWithLock(p.Root, func() error {
			m, e := readPending(p.Root)
			if e != nil {
				return e
			}
			s, e := vcsLoadSnapshot(p.Root, m.Ours)
			if e != nil {
				return e
			}
			if e = checkout(p.Root, vcsFilterTreeSparse(s.Tree, vcsLoadSparse(p.Root)), s.Modes, func() error { return os.Remove(pendingPath(p.Root)) }); e != nil {
				return e
			}
			return a.out(s.ID, "Restored %s", s.ID)
		})
	})
	abort.Flags().Bool("yes", false, "Discard merge edits")
	a.inspectHistory(g)
}
