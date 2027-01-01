package siltpm

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type vcsDiffResult struct {
	From     string   `json:"from"`
	To       string   `json:"to"`
	Added    []string `json:"added"`
	Modified []string `json:"modified"`
	Deleted  []string `json:"deleted"`
	Patch    string   `json:"patch,omitempty"`
}

func vcsCompareTrees(fromTree, toTree map[string]string) vcsDiffResult {
	d := vcsDiffResult{Added: []string{}, Modified: []string{}, Deleted: []string{}}
	for path, h := range toTree {
		old, ok := fromTree[path]
		if !ok {
			d.Added = append(d.Added, path)
		} else if old != h {
			d.Modified = append(d.Modified, path)
		}
	}
	for path := range fromTree {
		if _, ok := toTree[path]; !ok {
			d.Deleted = append(d.Deleted, path)
		}
	}
	slices.Sort(d.Added)
	slices.Sort(d.Modified)
	slices.Sort(d.Deleted)
	return d
}

func vcsBuildPatch(root string, fromTree, toTree map[string]string, toLabel string) (vcsDiffResult, error) {
	d := vcsCompareTrees(fromTree, toTree)
	paths := append(slices.Clone(d.Added), d.Modified...)
	paths = append(paths, d.Deleted...)
	slices.Sort(paths)
	var patch strings.Builder
	for _, rel := range paths {
		var before, after []byte
		if h, ok := fromTree[rel]; ok {
			b, err := vcsReadBlob(root, h)
			if err != nil {
				return d, err
			}
			before = b
		}
		if h, ok := toTree[rel]; ok {
			if toLabel == "working-tree" {
				b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
				if err != nil {
					return d, err
				}
				after = b
			} else {
				b, err := vcsReadBlob(root, h)
				if err != nil {
					return d, err
				}
				after = b
			}
		}
		patch.WriteString(vcsUnifiedDiff(rel, before, after, true))
	}
	d.Patch = patch.String()
	return d, nil
}

func vcsResolveDiffTrees(root string, args []string) (map[string]string, map[string]string, string, string, error) {
	branch, _ := vcsHead(root)
	var fromTree, toTree map[string]string
	fromLabel, toLabel := "", "working-tree"
	if len(args) == 0 {
		tip := vcsBranchTip(root, branch)
		fromLabel = tip
		if tip != "" {
			s, err := vcsLoadSnapshot(root, tip)
			if err != nil {
				return nil, nil, "", "", err
			}
			fromTree = s.Tree
		}
		var err error
		toTree, err = vcsScanTree(root, false)
		return fromTree, toTree, fromLabel, toLabel, err
	}
	s1, err := vcsLoadSnapshot(root, args[0])
	if err != nil {
		return nil, nil, "", "", err
	}
	fromLabel = s1.ID
	fromTree = s1.Tree
	if len(args) == 2 {
		s2, err := vcsLoadSnapshot(root, args[1])
		if err != nil {
			return nil, nil, "", "", err
		}
		toLabel = s2.ID
		toTree = s2.Tree
	} else {
		toTree, err = vcsScanTree(root, false)
		if err != nil {
			return nil, nil, "", "", err
		}
	}
	return fromTree, toTree, fromLabel, toLabel, nil
}
