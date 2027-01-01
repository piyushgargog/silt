package siltpm

import (
	"encoding/json"
	"fmt"
	"github.com/spf13/cobra"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type attribution struct{ Snapshot, Agent, Task, Text string }

func (a *App) inspectHistory(g *cobra.Command) {
	a.projectCommand(g, "blame FILE [REF]", "Show first-parent line origins", cobra.RangeArgs(1, 2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a folder first")
		}
		lane, e := vcsHead(p.Root)
		if e != nil {
			return e
		}
		if len(args) > 1 {
			lane = args[1]
		}
		tip, e := vcsLoadSnapshot(p.Root, lane)
		if e != nil {
			return e
		}
		path := filepath.ToSlash(filepath.Clean(args[0]))
		if tip.Tree[path] == "" {
			return fail(3, "unknown file")
		}
		series, e := firstParentRange(p.Root, tip.ID, "")
		if e != nil {
			return e
		}
		slices.Reverse(series)
		var lines []string
		var rows []attribution
		prev := ""
		for _, s := range series {
			h := s.Tree[path]
			if h == prev {
				continue
			}
			prev = h
			if h == "" {
				lines = nil
				rows = nil
				continue
			}
			b, e := vcsReadBlob(p.Root, h)
			if e != nil {
				return e
			}
			if isBinary(b) {
				return fail(4, "binary history is not line based")
			}
			next := splitLines(b)
			out := []attribution{}
			i := 0
			for _, op := range computeLCSDiff(lines, next) {
				switch op.kind {
				case ' ':
					out = append(out, rows[i])
					i++
				case '-':
					i++
				case '+':
					out = append(out, attribution{s.ID, s.Agent, s.Task, op.text})
				}
			}
			lines, rows = next, out
		}
		text := []string{}
		for i, v := range rows {
			text = append(text, fmt.Sprintf("%s %-10s %5d %s", v.Snapshot, v.Agent, i+1, v.Text))
		}
		return a.out(rows, "%s", strings.Join(text, "\n"))
	})
	a.projectCommand(g, "bisect GOOD BAD", "Find the next first-parent midpoint without touching files", cobra.ExactArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a folder first")
		}
		good, e := vcsLoadSnapshot(p.Root, args[0])
		if e != nil {
			return e
		}
		bad, e := vcsLoadSnapshot(p.Root, args[1])
		if e != nil {
			return e
		}
		series, e := firstParentRange(p.Root, bad.ID, good.ID)
		if e != nil {
			return e
		}
		if len(series) == 0 {
			return fail(4, "choose different endpoints")
		}
		mid := series[len(series)/2]
		return a.out(map[string]any{"snapshot": mid.ID, "remaining": len(series), "first_bad": len(series) == 1}, "%s · %d candidate(s)", mid.ID, len(series))
	})
	a.projectCommand(g, "stash [push|list|apply|pop|drop]", "Store changes on a local stack or restore the latest entry", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		root := p.Root
		if root == "" {
			return fail(3, "link a folder first")
		}
		op := "push"
		if len(args) > 0 {
			op = args[0]
		}
		return vcsWithLock(root, func() error {
			if err := noPendingMerge(root); err != nil {
				return err
			}
			path := filepath.Join(vcsDir(root), "stash.json")
			stack := []string{}
			data, e := os.ReadFile(path)
			if e == nil {
				if json.Unmarshal(data, &stack) != nil {
					return fail(7, "invalid stash stack")
				}
			} else if !os.IsNotExist(e) {
				return e
			}
			if op == "list" {
				return a.out(stack, "%s", strings.Join(stack, "\n"))
			}
			save := func() error { b, _ := json.Marshal(stack); return vcsWriteAtomic(path, b, 0600) }
			var id string
			if op == "push" {
				lane, e := vcsHead(root)
				if e != nil {
					return e
				}
				tip, e := vcsLoadSnapshot(root, lane)
				if e != nil {
					return e
				}
				tree, modes, e := vcsScanTreeWithModes(root, true)
				if e != nil {
					return e
				}
				d := vcsCompareModes(tip.Tree, tree, tip.Modes, modes)
				if len(d.Added)+len(d.Modified)+len(d.Deleted) == 0 {
					return fail(4, "no changes to stash")
				}
				s, e := writeDetached(root, lane, []string{tip.ID}, "", "human", "stash", tree, modes)
				if e != nil {
					return e
				}
				id = s.ID
				stack = append(stack, id)
				if e = save(); e != nil {
					return e
				}
				if e = vcsApplyTreeWithModes(root, vcsFilterTreeSparse(tip.Tree, vcsLoadSparse(root)), tip.Modes); e != nil {
					return e
				}
			} else {
				if !slices.Contains([]string{"apply", "pop", "drop"}, op) {
					return fail(2, "unknown stash action")
				}
				if len(stack) == 0 {
					return fail(3, "empty stash")
				}
				id = stack[len(stack)-1]
				if op != "drop" {
					_, tip, e := cleanTip(root)
					if e != nil {
						return e
					}
					st, e := vcsLoadSnapshot(root, id)
					if e != nil {
						return e
					}
					base, e := baseOf(root, st)
					if e != nil {
						return e
					}
					next, e := applyDelta(root, tip, base, st)
					if e != nil {
						return e
					}
					if e = vcsApplyTreeWithModes(root, vcsFilterTreeSparse(next.Tree, vcsLoadSparse(root)), next.Modes); e != nil {
						return e
					}
				}
				if op != "apply" {
					stack = stack[:len(stack)-1]
					if e = save(); e != nil {
						return e
					}
				}
			}
			vcsAppendOp(root, vcsOp{Action: "stash-" + op, SnapID: id})
			return a.out(id, "Stash %s %s", op, id)
		})
	})
}
