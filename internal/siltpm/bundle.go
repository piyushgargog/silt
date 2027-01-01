package siltpm

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"github.com/piyushgargog/silt/internal/tagref"
	"github.com/spf13/cobra"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Separate the working tree from its lane tip so unsaved edits survive a move.
type projectBundle struct {
	Schema    int
	Project   *Project
	Work      vcsSnapshot
	Snapshots []vcsSnapshot
	Head      string
	Lanes     map[string]string
	Tags      tagSet
}

func (b *projectBundle) check() (map[string]bool, error) {
	if b.Schema != 1 || b.Project == nil {
		return nil, fail(7, "invalid bundle")
	}
	p := b.Project
	for _, t := range p.Tasks {
		if t == nil || t.Run != "" || t.Lease != nil {
			return nil, fail(7, "invalid bundled task")
		}
	}
	shared, e := snapshot(p)
	if e != nil {
		return nil, e
	}
	if _, e = shared.project(); e != nil {
		return nil, e
	}
	if _, e = vcsRefPath(".", b.Head); e != nil {
		return nil, e
	}
	ids, hashes := map[string]bool{}, map[string]bool{}
	for _, s := range b.Snapshots {
		if !tagref.IsSnapshot(s.ID) || ids[s.ID] {
			return nil, fail(7, "invalid snapshot %q", s.ID)
		}
		ids[s.ID] = true
	}
	for _, s := range append(b.Snapshots, b.Work) {
		for _, parent := range s.allParents() {
			if !ids[parent] {
				return nil, fail(7, "missing parent %s", parent)
			}
		}
		for path, h := range s.Tree {
			if !fs.ValidPath(path) || !filepath.IsLocal(path) || strings.Contains(path, "\\") || len(h) != 64 || strings.Trim(h, "0123456789abcdef") != "" {
				return nil, fail(7, "bad bundled object")
			}
			hashes[h] = true
		}
	}
	for lane, id := range b.Lanes {
		if _, err := vcsRefPath(".", lane); err != nil || !ids[id] {
			return nil, fail(7, "bad lane %s", lane)
		}
	}
	for name, t := range b.Tags {
		if name != t.Name || t.Validate() != nil || !ids[t.Snapshot] || b.Lanes[name] != "" {
			return nil, fail(7, "bad tag %s", name)
		}
	}
	return hashes, nil
}

func exportBundle(p *Project, path string) error {
	if p.Root == "" {
		return fail(3, "link a directory before bundling")
	}
	return vcsWithLock(p.Root, func() error {
		if e := noPendingMerge(p.Root); e != nil {
			return e
		}
		b := projectBundle{Schema: 1, Project: p, Lanes: map[string]string{}}
		root := p.Root
		for _, t := range p.Tasks {
			if t.held() || t.Run != "" && t.State != "done" {
				return fail(4, "resolve claim or run on %s first", t.ID)
			}
			t.Lease = nil
			t.Run = ""
		}
		var e error
		b.Head, e = vcsHead(root)
		if e != nil {
			return e
		}
		b.Tags, e = loadTags(root)
		if e != nil {
			return e
		}
		lanes, e := vcsListBranches(root)
		if e != nil {
			return e
		}
		for _, lane := range lanes {
			b.Lanes[lane] = vcsBranchTip(root, lane)
		}
		b.Snapshots, e = vcsListSnapshots(root, "", "", 0)
		if e != nil {
			return e
		}
		b.Work.Tree, b.Work.Modes, e = vcsScanTreeWithModes(root, true)
		if e != nil {
			return e
		}
		hashes, e := b.check()
		if e != nil {
			return e
		}
		p.Root = ""
		p.Remote = nil
		p.Commands = nil
		p.Policy = nil
		p.Repos = nil
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		ok := false
		defer func() {
			f.Close()
			if !ok {
				os.Remove(path)
			}
		}()
		w := zip.NewWriter(f)
		meta, e := w.Create("project.json")
		if e != nil {
			return e
		}
		if e = json.NewEncoder(meta).Encode(b); e != nil {
			return e
		}
		for h := range hashes {
			blob, e := vcsReadBlob(root, h)
			if e != nil {
				return fmt.Errorf("incomplete history, fetch full objects: %w", e)
			}
			dst, e := w.Create("objects/" + h)
			if e != nil {
				return e
			}
			if _, e = dst.Write(blob); e != nil {
				return e
			}
		}
		if e = w.Close(); e != nil {
			return e
		}
		if e = f.Sync(); e != nil {
			return e
		}
		if e = f.Close(); e != nil {
			return e
		}
		ok = true
		return nil
	})
}

func (a *App) unpackBundle(file, dir string) error {
	z, e := zip.OpenReader(file)
	if e != nil {
		return e
	}
	defer z.Close()
	read := func(name string, max int64) ([]byte, error) {
		f, e := z.Open(name)
		if e != nil {
			return nil, e
		}
		defer f.Close()
		data, e := io.ReadAll(io.LimitReader(f, max+1))
		if e != nil {
			return nil, e
		}
		if int64(len(data)) > max {
			return nil, fail(7, "oversized %s", name)
		}
		return data, nil
	}
	data, e := read("project.json", 64<<20)
	if e != nil {
		return e
	}
	var b projectBundle
	if json.Unmarshal(data, &b) != nil {
		return fail(7, "invalid bundle manifest")
	}
	hashes, e := b.check()
	if e != nil {
		return e
	}
	dst, e := filepath.Abs(dir)
	if e != nil {
		return e
	}
	if _, e = os.Lstat(dst); !os.IsNotExist(e) {
		return fail(4, "destination must be new")
	}
	p := b.Project
	p.Root = ""
	p.Revision = 0
	p.Commands = nil
	p.Policy = nil
	p.Repos = nil
	p.Remote = nil
	var n int
	if e = a.db.QueryRow("SELECT COUNT(*) FROM projects WHERE id=? OR name=?", p.ID, p.Name).Scan(&n); e != nil {
		return e
	}
	if n != 0 {
		return fail(4, "project already registered")
	}
	tmp, e := os.MkdirTemp(filepath.Dir(dst), ".silt-restore-*")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	if e = vcsInit(tmp); e != nil {
		return e
	}
	for h := range hashes {
		blob, e := read("objects/"+h, vcsMaxFileSize)
		if e != nil {
			return e
		}
		got, e := vcsWriteBlob(tmp, blob)
		if e != nil {
			return e
		}
		if got != h {
			return fail(7, "bundle digest mismatch")
		}
	}
	for _, s := range b.Snapshots {
		raw, _ := json.Marshal(s)
		if e = vcsWriteAtomic(filepath.Join(vcsDir(tmp), "snapshots", s.ID+".json"), raw, 0600); e != nil {
			return e
		}
	}
	for lane, id := range b.Lanes {
		if e = vcsSetBranchTip(tmp, lane, id); e != nil {
			return e
		}
	}
	if e = vcsWriteAtomic(filepath.Join(vcsDir(tmp), "HEAD"), []byte(b.Head+"\n"), 0600); e != nil {
		return e
	}
	if e = b.Tags.save(tmp); e != nil {
		return e
	}
	if e = vcsApplyTreeWithModes(tmp, b.Work.Tree, b.Work.Modes); e != nil {
		return e
	}
	if e = os.Rename(tmp, dst); e != nil {
		return e
	}
	scope := *a
	scope.cwd = dst
	if e = scope.link(p); e != nil {
		return fmt.Errorf("files recovered at %s but registration failed: %w", dst, e)
	}
	return a.out(map[string]any{"directory": dst, "project": p.ID, "objects": len(hashes)}, "Recovered %s at %s", p.Name, dst)
}
func (a *App) bundleCommands(root *cobra.Command) {
	g := &cobra.Command{Use: "bundle", Short: "Move a project with private memory, working files and snapshot history"}
	root.AddCommand(g)
	a.projectCommand(g, "create FILE", "Write a private ZIP for one project outside its checkout", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root != "" {
			if rel, e := filepath.Rel(canonicalPath(p.Root), canonicalPath(args[0])); e == nil && filepath.IsLocal(rel) {
				return fail(4, "choose a backup path outside the project")
			}
		}
		if err := exportBundle(p, args[0]); err != nil {
			return err
		}
		return a.out(args[0], "Saved private project bundle %s", args[0])
	})
	imp := &cobra.Command{Use: "restore FILE DIRECTORY", Short: "Verify a trusted bundle and register it in a new directory", Args: cobra.ExactArgs(2), RunE: func(c *cobra.Command, args []string) error {
		yes, _ := c.Flags().GetBool("yes")
		if !yes {
			return fail(5, "pass --yes for a trusted bundle")
		}
		return a.unpackBundle(args[0], args[1])
	}}
	imp.Flags().Bool("yes", false, "Trust the bundle and restore")
	g.AddCommand(imp)
}
