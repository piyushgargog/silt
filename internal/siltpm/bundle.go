package siltpm

import (
	"archive/zip"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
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

const (
	bundleEncMagic      = "SILTBUND\x01"
	bundlePBKDFIter     = 210000
	bundleSaltLen       = 16
	bundleNonceLen      = 12
	bundleMaxTotalBytes = int64(1 << 30) // 1 GiB cumulative uncompressed cap
)

func readBundlePassphrase(envName, filePath string) ([]byte, error) {
	if envName != "" && filePath != "" {
		return nil, fail(2, "use either --passphrase-env or --passphrase-file, not both")
	}
	if envName != "" {
		v := os.Getenv(envName)
		if v == "" {
			return nil, fail(2, "environment variable %s is empty or unset", envName)
		}
		return []byte(v), nil
	}
	if filePath != "" {
		raw, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fail(2, "cannot read passphrase file: %v", err)
		}
		pw := bytes.TrimRight(raw, "\r\n")
		if len(pw) == 0 {
			return nil, fail(2, "passphrase file is empty")
		}
		return pw, nil
	}
	return nil, nil
}

func encryptBundleBytes(plain, pass []byte) ([]byte, error) {
	salt := make([]byte, bundleSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	key, err := pbkdf2.Key(sha256.New, string(pass), salt, bundlePBKDFIter, 32)
	if err != nil {
		return nil, err
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, bundleNonceLen)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	ct := gcm.Seal(nil, nonce, plain, []byte(bundleEncMagic))
	var out bytes.Buffer
	out.WriteString(bundleEncMagic)
	out.Write(salt)
	out.Write(nonce)
	out.Write(ct)
	return out.Bytes(), nil
}

func decryptBundleBytes(raw, pass []byte) ([]byte, error) {
	headerLen := len(bundleEncMagic) + bundleSaltLen + bundleNonceLen
	if len(raw) < headerLen+16 {
		return nil, fail(7, "truncated encrypted bundle")
	}
	if len(pass) == 0 {
		return nil, fail(5, "bundle is encrypted; supply --passphrase-env or --passphrase-file")
	}
	salt := raw[len(bundleEncMagic) : len(bundleEncMagic)+bundleSaltLen]
	nonce := raw[len(bundleEncMagic)+bundleSaltLen : headerLen]
	ct := raw[headerLen:]
	key, err := pbkdf2.Key(sha256.New, string(pass), salt, bundlePBKDFIter, 32)
	if err != nil {
		return nil, err
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, ct, []byte(bundleEncMagic))
	if err != nil {
		return nil, fail(7, "cannot decrypt bundle (wrong passphrase or tampered archive)")
	}
	return plain, nil
}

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

func exportBundle(p *Project, path string, pass []byte) error {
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
		// Stream unencrypted ZIP directly to disk (avoids buffering large archives in RAM).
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
		var out io.Writer = f
		var buf bytes.Buffer
		if len(pass) > 0 {
			out = &buf
		}
		w := zip.NewWriter(out)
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
		if len(pass) > 0 {
			payload, err := encryptBundleBytes(buf.Bytes(), pass)
			if err != nil {
				return err
			}
			if _, e = f.Write(payload); e != nil {
				return e
			}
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

func (a *App) unpackBundle(file, dir string, pass []byte) error {
	raw, e := os.ReadFile(file)
	if e != nil {
		return e
	}
	var z *zip.Reader
	if bytes.HasPrefix(raw, []byte(bundleEncMagic)) {
		plain, err := decryptBundleBytes(raw, pass)
		if err != nil {
			return err
		}
		z, e = zip.NewReader(bytes.NewReader(plain), int64(len(plain)))
	} else {
		z, e = zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	}
	if e != nil {
		return e
	}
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
	var totalRestored int64
	for h := range hashes {
		blob, e := read("objects/"+h, vcsMaxFileSize)
		if e != nil {
			return e
		}
		totalRestored += int64(len(blob))
		if totalRestored > bundleMaxTotalBytes {
			return fail(7, "bundle exceeds %d MiB total uncompressed limit", bundleMaxTotalBytes/(1<<20))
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
	createCmd := a.projectCommand(g, "create FILE", "Write a private ZIP (optionally AES-256-GCM encrypted) for one project outside its checkout", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root != "" {
			if rel, e := filepath.Rel(canonicalPath(p.Root), canonicalPath(args[0])); e == nil && filepath.IsLocal(rel) {
				return fail(4, "choose a backup path outside the project")
			}
		}
		envName, _ := c.Flags().GetString("passphrase-env")
		pwFile, _ := c.Flags().GetString("passphrase-file")
		pass, err := readBundlePassphrase(envName, pwFile)
		if err != nil {
			return err
		}
		if err := exportBundle(p, args[0], pass); err != nil {
			return err
		}
		return a.out(map[string]any{"file": args[0], "encrypted": len(pass) > 0}, "Saved private project bundle %s (encrypted=%v)", args[0], len(pass) > 0)
	})
	createCmd.Flags().String("passphrase-env", "", "Environment variable holding encryption passphrase (AES-256-GCM)")
	createCmd.Flags().String("passphrase-file", "", "File holding encryption passphrase (AES-256-GCM)")

	imp := &cobra.Command{Use: "restore FILE DIRECTORY", Short: "Verify a trusted bundle and register it in a new directory", Args: cobra.ExactArgs(2), RunE: func(c *cobra.Command, args []string) error {
		yes, _ := c.Flags().GetBool("yes")
		if !yes {
			return fail(5, "pass --yes for a trusted bundle")
		}
		envName, _ := c.Flags().GetString("passphrase-env")
		pwFile, _ := c.Flags().GetString("passphrase-file")
		pass, err := readBundlePassphrase(envName, pwFile)
		if err != nil {
			return err
		}
		return a.unpackBundle(args[0], args[1], pass)
	}}
	imp.Flags().Bool("yes", false, "Trust the bundle and restore")
	imp.Flags().String("passphrase-env", "", "Environment variable holding decryption passphrase")
	imp.Flags().String("passphrase-file", "", "File holding decryption passphrase")
	g.AddCommand(imp)
}
