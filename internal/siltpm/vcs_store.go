package siltpm

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	pathpkg "path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/piyushgargog/silt/internal/tagref"
)

const vcsMaxFileSize = 50 << 20 // 50 MiB per tracked file blob

// vcsSnapshot is an immutable content-addressed snapshot of the project tree,
// linked directly to a Silt task and agent actor without needing Git commits.
type vcsSnapshot struct {
	ID       string            `json:"id"`
	Parent   string            `json:"parent,omitempty"`
	Parents  []string          `json:"parents,omitempty"`
	Branch   string            `json:"branch"`
	Task     string            `json:"task,omitempty"`
	Agent    string            `json:"agent,omitempty"`
	Message  string            `json:"message"`
	At       string            `json:"at"`
	TreeHash string            `json:"tree_hash,omitempty"` // canonical 64-hex SHA-256 Merkle tree digest
	Tree     map[string]string `json:"tree"`                // slash-separated relpath -> sha256 hex
	Modes    map[string]uint32 `json:"modes,omitempty"`     // optional POSIX file modes (e.g., 0755)
}

func (s vcsSnapshot) allParents() []string {
	if len(s.Parents) > 0 {
		return s.Parents
	}
	if s.Parent != "" {
		return []string{s.Parent}
	}
	return nil
}

type vcsOp struct {
	At      string `json:"at"`
	Action  string `json:"action"`
	Branch  string `json:"branch,omitempty"`
	SnapID  string `json:"snap_id,omitempty"`
	Details string `json:"details,omitempty"`
}

type cachedWorktree struct {
	mainRoot string
	branch   string
}

var vcsWorktreeCache sync.Map

func vcsClearWorktreeCache(root string) {
	if root == "" {
		vcsWorktreeCache.Clear()
		return
	}
	vcsWorktreeCache.Delete(filepath.Clean(root))
}

func vcsWorktreeInfo(root string) (mainRoot, branch string) {
	key := filepath.Clean(root)
	if v, ok := vcsWorktreeCache.Load(key); ok {
		cw := v.(cachedWorktree)
		return cw.mainRoot, cw.branch
	}
	b, err := os.ReadFile(filepath.Join(root, ".siltpm", "worktree.json"))
	if err != nil {
		vcsWorktreeCache.Store(key, cachedWorktree{})
		return "", ""
	}
	var info struct {
		MainRoot string `json:"main_root"`
		Branch   string `json:"branch"`
	}
	if json.Unmarshal(b, &info) != nil || info.MainRoot == "" {
		vcsWorktreeCache.Store(key, cachedWorktree{})
		return "", ""
	}
	vcsWorktreeCache.Store(key, cachedWorktree{mainRoot: info.MainRoot, branch: info.Branch})
	return info.MainRoot, info.Branch
}

func vcsDir(root string) string {
	if mainRoot, _ := vcsWorktreeInfo(root); mainRoot != "" {
		return filepath.Join(mainRoot, ".siltpm", "vcs")
	}
	return filepath.Join(root, ".siltpm", "vcs")
}

func vcsIsShallow(root, snapID string) bool {
	b, err := os.ReadFile(filepath.Join(vcsDir(root), "shallow.json"))
	if err != nil {
		return false
	}
	var ids []string
	if json.Unmarshal(b, &ids) != nil {
		return false
	}
	return slices.Contains(ids, snapID)
}

func vcsAddShallow(root string, newIDs []string) error {
	if len(newIDs) == 0 {
		return nil
	}
	path := filepath.Join(vcsDir(root), "shallow.json")
	var ids []string
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &ids)
	}
	for _, id := range newIDs {
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	data, err := json.MarshalIndent(ids, "", "  ")
	if err != nil {
		return err
	}
	return vcsWriteAtomic(path, data, 0600)
}

func vcsInit(root string) error {
	base := vcsDir(root)
	for _, sub := range []string{"objects", "snapshots", "refs"} {
		if err := os.MkdirAll(filepath.Join(base, sub), 0700); err != nil {
			return err
		}
	}
	headPath := filepath.Join(base, "HEAD")
	if _, err := os.Stat(headPath); os.IsNotExist(err) {
		return os.WriteFile(headPath, []byte("main\n"), 0600)
	}
	return nil
}

func vcsHead(root string) (string, error) {
	if _, br := vcsWorktreeInfo(root); br != "" {
		return br, nil
	}
	b, err := os.ReadFile(filepath.Join(vcsDir(root), "HEAD"))
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(string(b))
	if name == "" {
		name = "main"
	}
	return name, nil
}

func vcsRefPath(root, branch string) (string, error) {
	branch = strings.TrimSpace(branch)
	if tagref.IsSnapshot(branch) {
		return "", fmt.Errorf("snapshot IDs are reserved")
	}
	if branch == "" || strings.Contains(branch, "..") || strings.ContainsAny(branch, "\\:*?\"<>| \t\r\n") || strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") {
		return "", fmt.Errorf("invalid branch name %q", branch)
	}
	return filepath.Join(vcsDir(root), "refs", filepath.FromSlash(branch)), nil
}

func vcsBranchTip(root, branch string) string {
	p, err := vcsRefPath(root, branch)
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func vcsSetBranchTip(root, branch, snapID string) error {
	p, err := vcsRefPath(root, branch)
	if err != nil {
		return err
	}
	return vcsWriteAtomic(p, []byte(snapID+"\n"), 0600)
}

func vcsAppendOp(root string, op vcsOp) {
	op.At = time.Now().UTC().Format(time.RFC3339Nano)
	data, err := json.Marshal(op)
	if err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(vcsDir(root), "oplog.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(data, '\n'))
}

var (
	vcsGzipPool = sync.Pool{
		New: func() any {
			zw, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
			return zw
		},
	}
	vcsBufPool = sync.Pool{
		New: func() any { return new(bytes.Buffer) },
	}
)

// vcsWriteBlob stores blobs gzip-compressed addressed by the uncompressed SHA-256
// using pooled writers and buffers to cut heap allocations on large commits.
func vcsWriteBlob(root string, data []byte) (string, error) {
	sum := sha256.Sum256(data)
	h := hex.EncodeToString(sum[:])
	return h, vcsWriteBlobHashed(root, h, data)
}

func vcsWriteBlobHashed(root, h string, data []byte) error {
	dir := filepath.Join(vcsDir(root), "objects", h[:2])
	dst := filepath.Join(dir, h[2:])
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	buf := vcsBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	zw := vcsGzipPool.Get().(*gzip.Writer)
	zw.Reset(buf)
	_, werr := zw.Write(data)
	cerr := zw.Close()
	zw.Reset(io.Discard)
	vcsGzipPool.Put(zw)
	if werr != nil {
		buf.Reset()
		vcsBufPool.Put(buf)
		return werr
	}
	if cerr != nil {
		buf.Reset()
		vcsBufPool.Put(buf)
		return cerr
	}
	err := vcsWriteAtomic(dst, buf.Bytes(), 0600)
	if err != nil {
		// Content-addressed blobs are immutable: on Windows, concurrent workers
		// writing duplicate files (same SHA-256) can race on os.Rename.
		if _, serr := os.Stat(dst); serr == nil {
			err = nil
		}
	}
	buf.Reset()
	vcsBufPool.Put(buf)
	return err
}

// vcsVerifyBlobDigest verifies that the uncompressed bytes of raw match the
// expected 64-char SHA-256 digest using streaming I/O (bounded memory).
func vcsVerifyBlobDigest(raw []byte, expectedHash string) error {
	if len(expectedHash) != 64 {
		return fmt.Errorf("invalid blob hash %q", expectedHash)
	}
	hasher := sha256.New()
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return fail(7, "invalid gzip blob %s: %v", expectedHash[:12], err)
		}
		n, err := io.Copy(hasher, io.LimitReader(zr, vcsMaxFileSize+1))
		_ = zr.Close()
		if err != nil {
			return fail(7, "corrupt gzip blob %s: %v", expectedHash[:12], err)
		}
		if n > vcsMaxFileSize {
			return fail(7, "blob %s exceeds %d byte limit", expectedHash[:12], vcsMaxFileSize)
		}
	} else {
		_, _ = hasher.Write(raw)
	}
	actual := hex.EncodeToString(hasher.Sum(nil))
	if actual != expectedHash {
		return fail(7, "blob digest mismatch for %s (got %s)", expectedHash[:12], actual[:12])
	}
	return nil
}

// Sparse checkout filter helpers for selective path materialization.
func vcsSparseFile(root string) string {
	return filepath.Join(vcsDir(root), "sparse.json")
}

func vcsLoadSparse(root string) []string {
	data, err := os.ReadFile(vcsSparseFile(root))
	if err != nil {
		return nil
	}
	var prefixes []string
	if json.Unmarshal(data, &prefixes) != nil {
		return nil
	}
	return prefixes
}

func vcsCleanSparse(prefixes []string) []string {
	var clean []string
	for _, p := range prefixes {
		s := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(p)), "./")
		s = strings.TrimPrefix(s, "/")
		if s == "" || s == "." {
			continue
		}
		if !slices.Contains(clean, s) {
			clean = append(clean, s)
		}
	}
	slices.Sort(clean)
	return clean
}

func vcsSaveSparse(root string, prefixes []string) error {
	clean := vcsCleanSparse(prefixes)
	if len(clean) == 0 {
		err := os.Remove(vcsSparseFile(root))
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	data, err := json.MarshalIndent(clean, "", "  ")
	if err != nil {
		return err
	}
	return vcsWriteAtomic(vcsSparseFile(root), data, 0600)
}

func vcsMatchesSparse(rel string, prefixes []string) bool {
	if len(prefixes) == 0 {
		return true
	}
	slash := filepath.ToSlash(rel)
	for _, p := range prefixes {
		norm := strings.TrimSuffix(p, "/")
		if slash == norm || strings.HasPrefix(slash, norm+"/") {
			return true
		}
	}
	return false
}

func vcsFilterTreeSparse(tree map[string]string, prefixes []string) map[string]string {
	if len(prefixes) == 0 {
		return tree
	}
	out := make(map[string]string, len(tree))
	for rel, h := range tree {
		if vcsMatchesSparse(rel, prefixes) {
			out[rel] = h
		}
	}
	return out
}

// vcsReadBlob transparently reads both gzip-compressed and legacy raw blobs.
func vcsReadBlob(root, h string) ([]byte, error) {
	if _, err := hex.DecodeString(h); len(h) != 64 || err != nil {
		return nil, fmt.Errorf("invalid blob hash %q", h)
	}
	raw, err := os.ReadFile(filepath.Join(vcsDir(root), "objects", h[:2], h[2:]))
	if err != nil {
		if os.IsNotExist(err) {
			if pb, found, perr := vcsReadPackBlob(root, h); perr != nil {
				return nil, perr
			} else if found {
				return pb, nil
			}
		}
		return nil, err
	}
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		raw, err = io.ReadAll(io.LimitReader(zr, vcsMaxFileSize+1))
		if err != nil {
			return nil, err
		}
	}
	sum := sha256.Sum256(raw)
	if len(raw) > vcsMaxFileSize || hex.EncodeToString(sum[:]) != h {
		return nil, fail(7, "invalid content for blob %s", h)
	}
	return raw, nil
}

func vcsShouldSkip(rel string) bool {
	slash := filepath.ToSlash(rel)
	parts := strings.Split(slash, "/")
	if len(parts) == 0 {
		return false
	}
	switch parts[0] {
	case ".git", ".siltpm", ".silt":
		return true
	}
	base := parts[len(parts)-1]
	if strings.HasSuffix(base, ".db") || strings.HasSuffix(base, ".db-shm") || strings.HasSuffix(base, ".db-wal") {
		return true
	}
	return false
}

// vcsScanTreeWithModes hashes eligible regular files respecting built-in
// exclusions plus nested .gitignore and .siltpmignore rules, capturing mode bits.
func vcsScanTreeWithModes(root string, writeBlobs bool) (map[string]string, map[string]uint32, error) {
	return vcsScanTreeWithBase(root, writeBlobs, nil)
}

func vcsScanTreeWithBase(root string, writeBlobs bool, preloaded *vcsSnapshot) (map[string]string, map[string]uint32, error) {
	rules, err := readAttributes(root)
	if err != nil {
		return nil, nil, err
	}
	tree, modes, err := scanDisk(root, writeBlobs, rules)
	if err != nil {
		return nil, nil, err
	}
	// Sparse omissions are inherited, never recorded as deletions.
	if prefixes := vcsLoadSparse(root); len(prefixes) > 0 || runtime.GOOS == "windows" {
		var base vcsSnapshot
		haveBase := false
		if preloaded != nil {
			base = *preloaded
			haveBase = true
		} else {
			branch, err := vcsHead(root)
			if err != nil {
				return nil, nil, err
			}
			if tip := vcsBranchTip(root, branch); tip != "" {
				s, err := vcsLoadSnapshot(root, tip)
				if err != nil {
					return nil, nil, err
				}
				base = s
				haveBase = true
			}
		}
		if haveBase {
			for rel, h := range base.Tree {
				// Windows does not expose the executable bit in FileMode.
				if runtime.GOOS == "windows" && tree[rel] != "" && base.Modes[rel]&0111 != 0 && modes[rel] == 0 && rules.policy(rel).Exec != "off" {
					modes[rel] = base.Modes[rel]
				}
				if _, exists := tree[rel]; !exists && !vcsMatchesSparse(rel, prefixes) {
					tree[rel] = h
					if mode := base.Modes[rel]; mode != 0 {
						modes[rel] = mode
					}
				}
			}
		}
	}
	return tree, modes, nil
}

func vcsDiskTree(root string, writeBlobs bool) (map[string]string, map[string]uint32, error) {
	rules, e := readAttributes(root)
	if e != nil {
		return nil, nil, e
	}
	return scanDisk(root, writeBlobs, rules)
}
func scanDisk(root string, writeBlobs bool, rules fileRules) (map[string]string, map[string]uint32, error) {
	ig := loadVCSIgnore(root)
	tree := map[string]string{}
	modes := map[string]uint32{}
	pins, err := checkoutPins(root)
	if err != nil {
		return nil, nil, err
	}
	oldIdx := vcsLoadIndex(root)
	newIdx := make(map[string]vcsIndexEntry, len(oldIdx))
	idxDirty := false
	nowNS := time.Now().UnixNano()

	type pendingFile struct {
		slash string
		full  string
		size  int64
		mtime int64
		mode  uint32
	}
	var pending []pendingFile

	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == "." {
			return err
		}
		slash := filepath.ToSlash(rel)
		if vcsShouldSkip(slash) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if ig.match(slash, true) {
				return filepath.SkipDir
			}
			if _, e := os.Lstat(filepath.Join(path, ".git")); e == nil {
				oid, e := gitRead(path, "rev-parse", "--verify", "HEAD")
				if e != nil {
					return fmt.Errorf("read nested repository %s: %w", slash, e)
				}
				pins[slash] = oid
			}
			if oid, ok := pins[slash]; ok {
				if !validPin(oid) {
					return fail(7, "invalid submodule pin at %s", slash)
				}
				modes[slash] = gitLink
				hash, e := diskBlob(root, []byte(oid), writeBlobs)
				if e != nil {
					return e
				}
				tree[slash] = hash
				return filepath.SkipDir
			}
			return nil
		}
		if name := d.Name(); slash != name && (name == ".gitignore" || name == ".siltpmignore") {
			ig.loadFile(pathpkg.Dir(slash), path)
		}
		if ig.match(slash, false) {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			dest, e := os.Readlink(path)
			if e != nil {
				return e
			}
			hash, e := diskBlob(root, []byte(filepath.ToSlash(dest)), writeBlobs)
			if e != nil {
				return e
			}
			tree[slash], modes[slash] = hash, gitSymlink
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if info.Size() > vcsMaxFileSize {
			return fail(2, "file %q (%d MiB) exceeds the %d MiB snapshot limit — exclude it in .siltpmignore or track it with `siltpm snap lfs track`", slash, info.Size()/(1<<20), vcsMaxFileSize/(1<<20))
		}
		var mode uint32
		if perm := info.Mode().Perm(); perm&0111 != 0 {
			mode = uint32(perm)
			modes[slash] = mode
		}
		policy := rules.policy(slash)
		switch policy.Exec {
		case "on":
			mode = 0755
			modes[slash] = mode
		case "off":
			mode = 0
			delete(modes, slash)
		}
		mode = policy.indexMode(mode)
		if cached, ok := oldIdx[slash]; ok && vcsIndexFresh(cached, info, mode, nowNS) && (!writeBlobs || vcsBlobExists(root, cached.Hash)) {
			tree[slash] = cached.Hash
			newIdx[slash] = cached
			return nil
		}
		pending = append(pending, pendingFile{
			slash: slash,
			full:  path,
			size:  info.Size(),
			mtime: info.ModTime().UnixNano(),
			mode:  mode,
		})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	if len(pending) > 0 {
		type hashResult struct {
			idx  int
			hash string
			err  error
		}
		results := make([]hashResult, len(pending))
		workers := 1
		if len(pending) >= 8 {
			workers = min(runtime.GOMAXPROCS(0), 4)
		}
		if workers == 1 {
			for i, pf := range pending {
				data, e := os.ReadFile(pf.full)
				data = rules.policy(pf.slash).normalize(data)
				if len(data) > vcsMaxFileSize {
					e = fail(2, "normalized file too large: %s", pf.slash)
				}
				if e != nil {
					return nil, nil, e
				}
				sum := sha256.Sum256(data)
				h := hex.EncodeToString(sum[:])
				if writeBlobs {
					if e = vcsWriteBlobHashed(root, h, data); e != nil {
						return nil, nil, e
					}
				}
				results[i] = hashResult{idx: i, hash: h}
			}
		} else {
			jobs := make(chan int, len(pending))
			for i := range pending {
				jobs <- i
			}
			close(jobs)
			var wg sync.WaitGroup
			for range workers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for i := range jobs {
						pf := pending[i]
						data, e := os.ReadFile(pf.full)
						data = rules.policy(pf.slash).normalize(data)
						if len(data) > vcsMaxFileSize {
							e = fail(2, "normalized file too large: %s", pf.slash)
						}
						if e != nil {
							results[i] = hashResult{idx: i, err: e}
							continue
						}
						sum := sha256.Sum256(data)
						h := hex.EncodeToString(sum[:])
						if writeBlobs {
							if e = vcsWriteBlobHashed(root, h, data); e != nil {
								results[i] = hashResult{idx: i, err: e}
								continue
							}
						}
						results[i] = hashResult{idx: i, hash: h}
					}
				}()
			}
			wg.Wait()
		}
		for i, r := range results {
			if r.err != nil {
				return nil, nil, r.err
			}
			pf := pending[i]
			tree[pf.slash] = r.hash
			entry := vcsIndexEntry{Size: pf.size, MtimeNS: pf.mtime, Mode: pf.mode, Hash: r.hash}
			if oldIdx[pf.slash] != entry {
				idxDirty = true
			}
			newIdx[pf.slash] = entry
		}
	}
	if len(newIdx) != len(oldIdx) {
		idxDirty = true
	}
	if idxDirty {
		vcsSaveIndex(root, newIdx)
	}
	return tree, modes, nil
}

func vcsScanTree(root string, writeBlobs bool) (map[string]string, error) {
	tree, _, err := vcsScanTreeWithModes(root, writeBlobs)
	return tree, err
}

func vcsSaveSnapshotObj(root string, branch string, parents []string, taskID, agent, message string, tree map[string]string, modes map[string]uint32) (vcsSnapshot, error) {
	if err := vcsInit(root); err != nil {
		return vcsSnapshot{}, err
	}
	if branch == "" {
		var err error
		branch, err = vcsHead(root)
		if err != nil {
			return vcsSnapshot{}, err
		}
	}
	snap, err := writeDetached(root, branch, parents, taskID, agent, message, tree, modes)
	if err != nil {
		return vcsSnapshot{}, err
	}
	return snap, vcsSetBranchTip(root, branch, snap.ID)
}
func writeDetached(root, branch string, parents []string, taskID, agent, message string, tree map[string]string, modes map[string]uint32) (vcsSnapshot, error) {
	parent := ""
	if len(parents) > 0 {
		parent = parents[0]
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	snap := vcsSnapshot{
		Parent: parent, Parents: parents, Branch: branch,
		Task: taskID, Agent: agent, Message: strings.TrimSpace(message), At: now,
		TreeHash: vcsComputeTreeHash(tree, modes), Tree: tree, Modes: modes,
	}
	snap.ID = vcsComputeCommitHash(snap)
	data, err := json.Marshal(snap)
	if err != nil {
		return vcsSnapshot{}, err
	}
	if err = vcsWriteAtomic(filepath.Join(vcsDir(root), "snapshots", snap.ID+".json"), data, 0600); err != nil {
		return vcsSnapshot{}, err
	}
	return snap, nil
}

func vcsCreateSnapshot(root, branch, taskID, agent, message string) (vcsSnapshot, error) {
	var snap vcsSnapshot
	err := vcsWithLock(root, func() error {
		return vcsCreateSnapshotLocked(root, branch, taskID, agent, message, &snap)
	})
	return snap, err
}

func vcsCreateSnapshotLocked(root, branch, taskID, agent, message string, out *vcsSnapshot) error {
	if len(message) > 1000 {
		return fail(2, "snapshot message exceeds 1000 bytes (got %d)", len(message))
	}
	if err := noPendingMerge(root); err != nil {
		return err
	}
	if err := vcsInit(root); err != nil {
		return err
	}
	if branch == "" {
		var err error
		branch, err = vcsHead(root)
		if err != nil {
			return err
		}
	}
	if err := vcsRunHook(root, "pre-save"); err != nil {
		return err
	}
	tree, modes, err := vcsScanTreeWithModes(root, true)
	if err != nil {
		return err
	}
	var parents []string
	if tip := vcsBranchTip(root, branch); tip != "" {
		parents = []string{tip}
	}
	snap, err := vcsSaveSnapshotObj(root, branch, parents, taskID, agent, message, tree, modes)
	if err != nil {
		return err
	}
	vcsAppendOp(root, vcsOp{Action: "save", Branch: branch, SnapID: snap.ID, Details: snap.Message})
	_ = vcsRunHook(root, "post-save")
	*out = snap
	return nil
}

// vcsAutoSnapshot quietly captures a recovery point around agent delegation/approval.
func vcsAutoSnapshot(root, taskID, agent, message string) {
	if root == "" {
		return
	}
	_, _ = vcsCreateSnapshot(root, "", taskID, agent, message)
}

func vcsLoadSnapshot(root, id string) (vcsSnapshot, error) {
	var snap vcsSnapshot
	id = strings.TrimSpace(id)
	if id == "" || strings.Contains(id, "..") || strings.ContainsRune(id, '\\') {
		return snap, fail(3, "invalid snapshot ID %q", id)
	}
	if !tagref.IsSnapshot(id) {
		if tip := vcsBranchTip(root, id); tip != "" {
			id = tip
		} else {
			tags, err := loadTags(root)
			if err != nil {
				return snap, err
			}
			if t, ok := tags[id]; ok {
				id = t.Snapshot
			} else if full, perr := vcsResolveHexPrefix(root, id); perr != nil {
				return snap, perr
			} else if full != "" {
				id = full
			}
		}
	}
	if !filepath.IsLocal(id) || filepath.Base(id) != id || id == "." {
		return snap, fail(3, "unknown snapshot, tag or lane %q", id)
	}
	path := filepath.Join(vcsDir(root), "snapshots", id+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		return snap, fail(3, "snapshot %q not found", id)
	}
	if err = json.Unmarshal(data, &snap); err != nil {
		return snap, err
	}
	if snap.ID != id {
		return snap, fail(7, "snapshot identity mismatch for %s", id)
	}
	return snap, nil
}

// vcsFindLCA finds the most recent common ancestor snapshot between two tips.
func vcsFindLCA(root, aID, bID string) (string, error) {
	ancA := map[string]bool{}
	queue := []string{aID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == "" || ancA[cur] {
			continue
		}
		ancA[cur] = true
		s, err := vcsLoadSnapshot(root, cur)
		if err != nil {
			continue
		}
		queue = append(queue, s.allParents()...)
	}
	visited := map[string]bool{}
	queue = []string{bID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == "" || visited[cur] {
			continue
		}
		if ancA[cur] {
			return cur, nil
		}
		visited[cur] = true
		s, err := vcsLoadSnapshot(root, cur)
		if err != nil {
			continue
		}
		queue = append(queue, s.allParents()...)
	}
	return "", nil
}

func vcsListSnapshots(root, branch, taskID string, limit int) ([]vcsSnapshot, error) {
	dir := filepath.Join(vcsDir(root), "snapshots")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return []vcsSnapshot{}, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		return []vcsSnapshot{}, nil
	}
	type loaded struct {
		s    vcsSnapshot
		keep bool
		err  error
	}
	res := make([]loaded, len(names))
	workers := 1
	if len(names) >= 16 {
		workers = min(runtime.GOMAXPROCS(0), 4)
	}
	loadOne := func(i int) {
		name := names[i]
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			res[i].err = err
			return
		}
		var s vcsSnapshot
		if json.Unmarshal(data, &s) != nil || s.ID+".json" != name {
			res[i].err = fail(7, "invalid snapshot file %s", name)
			return
		}
		if branch != "" && s.Branch != branch {
			return
		}
		if taskID != "" && !strings.EqualFold(s.Task, taskID) {
			return
		}
		res[i] = loaded{s: s, keep: true}
	}
	if workers == 1 {
		for i := range names {
			loadOne(i)
		}
	} else {
		jobs := make(chan int, len(names))
		for i := range names {
			jobs <- i
		}
		close(jobs)
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range jobs {
					loadOne(i)
				}
			}()
		}
		wg.Wait()
	}
	var all []vcsSnapshot
	for _, r := range res {
		if r.err != nil {
			return nil, r.err
		}
		if r.keep {
			all = append(all, r.s)
		}
	}
	slices.SortFunc(all, func(a, b vcsSnapshot) int { return strings.Compare(b.At, a.At) })
	if limit > 0 && len(all) > limit {
		all = all[:limit]
	}
	return all, nil
}

// vcsListAncestry walks the immutable parent DAG starting at a lane's tip,
// stopping early on linear lanes once limit snapshots are collected.
func vcsListAncestry(root, branch, taskID string, limit int) ([]vcsSnapshot, error) {
	tip := vcsBranchTip(root, branch)
	if tip == "" {
		return []vcsSnapshot{}, nil
	}
	seen := map[string]bool{}
	queue := []string{tip}
	var all []vcsSnapshot
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		s, err := vcsLoadSnapshot(root, id)
		if err != nil {
			continue
		}
		if taskID == "" || strings.EqualFold(s.Task, taskID) {
			all = append(all, s)
		}
		parents := s.allParents()
		// Fast early exit on strictly linear history when limit is satisfied.
		if limit > 0 && taskID == "" && len(all) >= limit && len(queue) == 0 && len(parents) <= 1 {
			break
		}
		queue = append(queue, parents...)
	}
	slices.SortFunc(all, func(a, b vcsSnapshot) int { return strings.Compare(b.At, a.At) })
	if limit > 0 && len(all) > limit {
		all = all[:limit]
	}
	return all, nil
}

func vcsCheckPath(root, rel string) error {
	if !fs.ValidPath(rel) || rel == "." || !filepath.IsLocal(rel) || strings.Contains(rel, "\\") || vcsShouldSkip(strings.ToLower(rel)) {
		return fail(7, "invalid checkout path %q", rel)
	}
	path := root
	for _, part := range strings.Split(rel, "/") {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			break
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 && path != filepath.Join(root, filepath.FromSlash(rel)) {
			return fail(4, "checkout would traverse a symlink at %s", path)
		}
	}
	return nil
}

func vcsApplyTreeWithModes(root string, target map[string]string, modes map[string]uint32) error {
	return checkout(root, target, modes, nil)
}

func vcsApplyTree(root string, target map[string]string) error {
	return vcsApplyTreeWithModes(root, target, nil)
}

func vcsListBranches(root string) ([]string, error) {
	refsDir := filepath.Join(vcsDir(root), "refs")
	var out []string
	err := filepath.WalkDir(refsDir, func(path string, d fs.DirEntry, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(refsDir, path)
		if err == nil {
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	slices.Sort(out)
	return out, err
}
