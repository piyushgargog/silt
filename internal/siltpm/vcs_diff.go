package siltpm

import (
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

func vcsEqualExec(a, b map[string]uint32) bool {
	for path, m := range a {
		if modeKind(m) != modeKind(b[path]) {
			return false
		}
	}
	for path, m := range b {
		if modeKind(m) != modeKind(a[path]) {
			return false
		}
	}
	return true
}

func vcsCompareModes(fromTree, toTree map[string]string, fromModes, toModes map[string]uint32) vcsDiffResult {
	d := vcsCompareTrees(fromTree, toTree)
	for rel, h := range fromTree {
		if h == toTree[rel] && modeKind(fromModes[rel]) != modeKind(toModes[rel]) {
			d.Modified = append(d.Modified, rel)
		}
	}
	slices.Sort(d.Modified)
	return d
}

func vcsBuildPatch(root string, fromTree, toTree map[string]string, fromModes, toModes map[string]uint32) (vcsDiffResult, error) {
	d := vcsCompareModes(fromTree, toTree, fromModes, toModes)
	paths := append(slices.Clone(d.Added), d.Modified...)
	paths = append(paths, d.Deleted...)
	slices.Sort(paths)
	var patch strings.Builder
	loadRules := func(tree map[string]string) fileRules {
		h := tree[".siltpmattributes"]
		if h == "" {
			return nil
		}
		raw, e := vcsReadBlob(root, h)
		if e != nil {
			return nil
		}
		r, e := parseAttributes(raw)
		if e != nil {
			return nil
		}
		return r
	}
	fromRules := loadRules(fromTree)
	toRules := loadRules(toTree)
	for _, rel := range paths {
		if fromRules.policy(rel).Kind == "binary" || toRules.policy(rel).Kind == "binary" {
			patch.WriteString("Binary file changed: " + rel + "\n")
			continue
		}
		var before, after []byte
		if h, ok := fromTree[rel]; ok {
			b, err := vcsReadBlob(root, h)
			if err != nil {
				return d, err
			}
			before = b
		}
		if h, ok := toTree[rel]; ok {
			b, err := vcsReadBlob(root, h)
			if err != nil {
				return d, err
			}
			after = b
		}
		if fromModes[rel] == gitLink {
			before = []byte("Subproject commit " + string(before) + "\n")
		}
		if toModes[rel] == gitLink {
			after = []byte("Subproject commit " + string(after) + "\n")
		}
		if fromTree[rel] != "" && toTree[rel] != "" && fromModes[rel]>>12 != toModes[rel]>>12 {
			patch.WriteString(vcsFileDiff(rel, before, nil, true, true, false, fromModes[rel], 0))
			patch.WriteString(vcsFileDiff(rel, nil, after, true, false, true, 0, toModes[rel]))
		} else {
			patch.WriteString(vcsFileDiff(rel, before, after, true, fromTree[rel] != "", toTree[rel] != "", fromModes[rel], toModes[rel]))
		}
	}
	d.Patch = patch.String()
	return d, nil
}

func vcsResolvePatch(root string, args []string) (vcsDiffResult, error) {
	var from, to vcsSnapshot
	var err error
	if len(args) == 0 {
		branch, e := vcsHead(root)
		if e != nil {
			return vcsDiffResult{}, e
		}
		if id := vcsBranchTip(root, branch); id != "" {
			from, err = vcsLoadSnapshot(root, id)
		}
	} else {
		from, err = vcsLoadSnapshot(root, args[0])
	}
	if err != nil {
		return vcsDiffResult{}, err
	}
	if len(args) == 2 {
		to, err = vcsLoadSnapshot(root, args[1])
	} else {
		to.ID = "working-tree"
		to.Tree, to.Modes, err = vcsScanTreeWithModes(root, true)
	}
	if err != nil {
		return vcsDiffResult{}, err
	}
	d, err := vcsBuildPatch(root, from.Tree, to.Tree, from.Modes, to.Modes)
	d.From, d.To = from.ID, to.ID
	return d, err
}
