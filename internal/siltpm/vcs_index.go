package siltpm

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// vcsIndexEntry caches stat metadata so unchanged files skip ReadFile + SHA-256
// during snap status, diff, and save (with racy-timestamp verification).
type vcsIndexEntry struct {
	Size    int64
	MtimeNS int64
	Mode    uint32
	Hash    string
}

func vcsIndexPath(root string) string {
	return filepath.Join(vcsDir(root), "index")
}

func vcsLoadIndex(root string) map[string]vcsIndexEntry {
	data, err := os.ReadFile(vcsIndexPath(root))
	if err != nil {
		return map[string]vcsIndexEntry{}
	}
	lines := strings.Split(string(data), "\n")
	m := make(map[string]vcsIndexEntry, len(lines))
	for _, line := range lines {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 5)
		if len(parts) != 5 || len(parts[0]) != 64 {
			continue
		}
		sz, e1 := strconv.ParseInt(parts[1], 10, 64)
		mt, e2 := strconv.ParseInt(parts[2], 10, 64)
		md, e3 := strconv.ParseUint(parts[3], 10, 32)
		if e1 != nil || e2 != nil || e3 != nil {
			continue
		}
		m[parts[4]] = vcsIndexEntry{Hash: parts[0], Size: sz, MtimeNS: mt, Mode: uint32(md)}
	}
	return m
}

func vcsSaveIndex(root string, m map[string]vcsIndexEntry) {
	if _, err := os.Stat(vcsDir(root)); err != nil {
		return
	}
	var b strings.Builder
	b.Grow(len(m) * 96)
	for rel, e := range m {
		b.WriteString(e.Hash)
		b.WriteByte('\t')
		b.WriteString(strconv.FormatInt(e.Size, 10))
		b.WriteByte('\t')
		b.WriteString(strconv.FormatInt(e.MtimeNS, 10))
		b.WriteByte('\t')
		b.WriteString(strconv.FormatUint(uint64(e.Mode), 10))
		b.WriteByte('\t')
		b.WriteString(rel)
		b.WriteByte('\n')
	}
	_ = vcsWriteAtomic(vcsIndexPath(root), []byte(b.String()), 0600)
}

func vcsIndexFresh(e vcsIndexEntry, info os.FileInfo, mode uint32, nowNS int64) bool {
	if len(e.Hash) != 64 {
		return false
	}
	if e.Size != info.Size() || e.MtimeNS != info.ModTime().UnixNano() || e.Mode != mode {
		return false
	}
	// Racy-timestamp guard: always re-hash files modified within the last 2 seconds.
	if nowNS-e.MtimeNS < int64(2*time.Second) {
		return false
	}
	return true
}

func vcsBlobExists(root, h string) bool {
	if len(h) != 64 {
		return false
	}
	if _, err := os.Stat(filepath.Join(vcsDir(root), "objects", h[:2], h[2:])); err == nil {
		return true
	}
	// After `snap pack --verify --prune`, blobs live in SLPK packs rather than loose files.
	if ents, err := os.ReadDir(vcsPacksDir(root)); err == nil && len(ents) > 0 {
		if _, found, perr := vcsReadPackBlob(root, h); perr == nil && found {
			return true
		}
	}
	return false
}
