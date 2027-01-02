package siltpm

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// ── 1. Binary delta-compressed packfile (SLPK v2 rolling-window delta) ──────

const slpkMagic = "SLPK2\x00\x00\x00"
const deltaChunk = 16

type packIndexEntry struct {
	Hash   string `json:"hash"`
	Base   string `json:"base,omitempty"` // empty for full base blob; else delta against Base
	Offset int64  `json:"offset"`
	Length int64  `json:"length"`
	RawLen int64  `json:"raw_len"`
}

type packIndex struct {
	Version  int                       `json:"version,omitempty"` // 0/1 = SLPK1 prefix/suffix, 2 = SLPK2 rolling copy/lit
	PackFile string                    `json:"pack_file"`
	Created  string                    `json:"created"`
	Entries  map[string]packIndexEntry `json:"entries"`
}

func vcsPacksDir(root string) string { return filepath.Join(vcsDir(root), "packs") }

func hashChunk16(b []byte) uint64 {
	// FNV-1a 64-bit over deltaChunk bytes for fast sliding-window matching.
	var h uint64 = 14695981039346656037
	for _, c := range b {
		h ^= uint64(c)
		h *= 1099511628211
	}
	return h
}

const slixMagic = "SLIX2\x00"

func buildChunkIndex(base []byte) map[uint64]int {
	index := make(map[uint64]int, len(base)/deltaChunk+1)
	for off := 0; off+deltaChunk <= len(base); off += deltaChunk {
		h := hashChunk16(base[off : off+deltaChunk])
		if _, exists := index[h]; !exists {
			index[h] = off
		}
	}
	return index
}

func encodeDeltaV2(base, target []byte) []byte {
	return encodeDeltaV2WithIndex(base, target, buildChunkIndex(base))
}

// encodeDeltaV2WithIndex encodes target against base using a precomputed chunk hash table.
// Opcode stream: [0][4B off][4B len] | [1][4B len][raw bytes]
func encodeDeltaV2WithIndex(base, target []byte, index map[uint64]int) []byte {
	var out bytes.Buffer
	var litStart = -1
	flushLit := func(end int) {
		if litStart < 0 || end <= litStart {
			return
		}
		chunk := target[litStart:end]
		out.WriteByte(1)
		var hdr [4]byte
		binary.LittleEndian.PutUint32(hdr[:], uint32(len(chunk)))
		out.Write(hdr[:])
		out.Write(chunk)
		litStart = -1
	}
	for i := 0; i < len(target); {
		if i+deltaChunk <= len(target) {
			if baseOff, ok := index[hashChunk16(target[i:i+deltaChunk])]; ok && bytes.Equal(base[baseOff:baseOff+deltaChunk], target[i:i+deltaChunk]) {
				flushLit(i)
				matchLen := deltaChunk
				for baseOff+matchLen < len(base) && i+matchLen < len(target) && base[baseOff+matchLen] == target[i+matchLen] {
					matchLen++
				}
				out.WriteByte(0)
				var hdr [8]byte
				binary.LittleEndian.PutUint32(hdr[0:4], uint32(baseOff))
				binary.LittleEndian.PutUint32(hdr[4:8], uint32(matchLen))
				out.Write(hdr[:])
				i += matchLen
				continue
			}
		}
		if litStart < 0 {
			litStart = i
		}
		i++
	}
	flushLit(len(target))
	return out.Bytes()
}

func decodeDeltaV2(base, delta []byte) ([]byte, error) {
	var out bytes.Buffer
	for i := 0; i < len(delta); {
		op := delta[i]
		i++
		switch op {
		case 0:
			if i+8 > len(delta) {
				return nil, fail(7, "truncated copy opcode in pack delta")
			}
			off := int(binary.LittleEndian.Uint32(delta[i : i+4]))
			ln := int(binary.LittleEndian.Uint32(delta[i+4 : i+8]))
			i += 8
			if off < 0 || ln < 0 || off+ln > len(base) {
				return nil, fail(7, "out-of-bounds copy opcode in pack delta")
			}
			out.Write(base[off : off+ln])
		case 1:
			if i+4 > len(delta) {
				return nil, fail(7, "truncated literal opcode in pack delta")
			}
			ln := int(binary.LittleEndian.Uint32(delta[i : i+4]))
			i += 4
			if ln < 0 || i+ln > len(delta) {
				return nil, fail(7, "out-of-bounds literal opcode in pack delta")
			}
			out.Write(delta[i : i+ln])
			i += ln
		default:
			return nil, fail(7, "unknown opcode %d in pack delta", op)
		}
	}
	return out.Bytes(), nil
}

// decodeDelta decodes legacy SLPK1 prefix/suffix/mid deltas.
func decodeDelta(base, delta []byte) ([]byte, error) {
	if len(delta) < 12 {
		return nil, fail(7, "corrupt pack delta header")
	}
	pref := int(binary.LittleEndian.Uint32(delta[0:4]))
	suf := int(binary.LittleEndian.Uint32(delta[4:8]))
	midLen := int(binary.LittleEndian.Uint32(delta[8:12]))
	if pref < 0 || suf < 0 || midLen < 0 || 12+midLen != len(delta) || pref+suf > len(base) {
		return nil, fail(7, "corrupt pack delta bounds")
	}
	out := make([]byte, 0, pref+midLen+suf)
	out = append(out, base[:pref]...)
	out = append(out, delta[12:]...)
	out = append(out, base[len(base)-suf:]...)
	return out, nil
}

func gzipBytes(raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := gw.Write(raw); err != nil {
		gw.Close()
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func gunzipBytes(enc []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(enc))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	return io.ReadAll(io.LimitReader(zr, vcsMaxFileSize+1))
}

func encodePackIndexV2(idx packIndex) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(slixMagic)
	var hdr [6]byte
	binary.LittleEndian.PutUint32(hdr[0:4], uint32(len(idx.Entries)))
	binary.LittleEndian.PutUint16(hdr[4:6], uint16(len(idx.PackFile)))
	buf.Write(hdr[:])
	buf.WriteString(idx.PackFile)
	keys := make([]string, 0, len(idx.Entries))
	for k := range idx.Entries {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		e := idx.Entries[k]
		hb, err := hex.DecodeString(e.Hash)
		if err != nil || len(hb) != 32 {
			return nil, fail(7, "invalid hash in pack index: %s", e.Hash)
		}
		buf.Write(hb)
		if e.Base != "" {
			bb, err := hex.DecodeString(e.Base)
			if err != nil || len(bb) != 32 {
				return nil, fail(7, "invalid base hash in pack index: %s", e.Base)
			}
			buf.WriteByte(1)
			buf.Write(bb)
		} else {
			buf.WriteByte(0)
		}
		var meta [12]byte
		binary.LittleEndian.PutUint32(meta[0:4], uint32(e.Offset))
		binary.LittleEndian.PutUint32(meta[4:8], uint32(e.Length))
		binary.LittleEndian.PutUint32(meta[8:12], uint32(e.RawLen))
		buf.Write(meta[:])
	}
	return buf.Bytes(), nil
}

func decodePackIndex(raw []byte) (packIndex, error) {
	if bytes.HasPrefix(raw, []byte(slixMagic)) {
		if len(raw) < 12 {
			return packIndex{}, fail(7, "corrupt SLIX2 header")
		}
		count := int(binary.LittleEndian.Uint32(raw[6:10]))
		nameLen := int(binary.LittleEndian.Uint16(raw[10:12]))
		pos := 12
		if pos+nameLen > len(raw) {
			return packIndex{}, fail(7, "corrupt SLIX2 pack name")
		}
		packFile := string(raw[pos : pos+nameLen])
		pos += nameLen
		entries := make(map[string]packIndexEntry, count)
		for range count {
			if pos+33 > len(raw) {
				return packIndex{}, fail(7, "truncated SLIX2 entry")
			}
			h := hex.EncodeToString(raw[pos : pos+32])
			pos += 32
			flag := raw[pos]
			pos++
			base := ""
			if flag == 1 {
				if pos+32 > len(raw) {
					return packIndex{}, fail(7, "truncated SLIX2 base hash")
				}
				base = hex.EncodeToString(raw[pos : pos+32])
				pos += 32
			}
			if pos+12 > len(raw) {
				return packIndex{}, fail(7, "truncated SLIX2 bounds")
			}
			off := int64(binary.LittleEndian.Uint32(raw[pos : pos+4]))
			ln := int64(binary.LittleEndian.Uint32(raw[pos+4 : pos+8]))
			rl := int64(binary.LittleEndian.Uint32(raw[pos+8 : pos+12]))
			pos += 12
			entries[h] = packIndexEntry{Hash: h, Base: base, Offset: off, Length: ln, RawLen: rl}
		}
		return packIndex{Version: 2, PackFile: packFile, Entries: entries}, nil
	}
	var idx packIndex
	if err := json.Unmarshal(raw, &idx); err != nil {
		return packIndex{}, err
	}
	return idx, nil
}

// vcsReadPackBlob reads a blob transparently from any .idx/.slpk packfile.
func vcsReadPackBlob(root, h string) ([]byte, bool, error) {
	return vcsReadPackBlobDepth(root, h, 0)
}

func vcsReadPackBlobDepth(root, h string, depth int) ([]byte, bool, error) {
	if depth > 16 {
		return nil, false, fail(7, "pack delta chain too deep for %s", h)
	}
	dir := vcsPacksDir(root)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, false, nil
	}
	for _, de := range ents {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".idx") {
			continue
		}
		rawIdx, err := os.ReadFile(filepath.Join(dir, de.Name()))
		if err != nil {
			continue
		}
		if bytes.HasPrefix(rawIdx, []byte(slix3Magic)) {
			if sb, found, serr := vcsReadSolidPackBlob(dir, rawIdx, h); serr != nil {
				return nil, false, serr
			} else if found {
				return sb, true, nil
			}
			continue
		}
		idx, err := decodePackIndex(rawIdx)
		if err != nil {
			continue
		}
		entry, ok := idx.Entries[h]
		if !ok {
			continue
		}
		pf, err := os.Open(filepath.Join(dir, idx.PackFile))
		if err != nil {
			return nil, false, err
		}
		enc := make([]byte, entry.Length)
		_, rerr := pf.ReadAt(enc, entry.Offset)
		pf.Close()
		if rerr != nil {
			return nil, false, rerr
		}
		payload, err := gunzipBytes(enc)
		if err != nil {
			return nil, false, err
		}
		var raw []byte
		if entry.Base == "" {
			raw = payload
		} else {
			baseBytes, found, err := vcsReadPackBlobDepth(root, entry.Base, depth+1)
			if err != nil {
				return nil, false, err
			}
			if !found {
				return nil, false, fail(7, "missing delta base %s for %s", entry.Base, h)
			}
			if idx.Version >= 2 {
				raw, err = decodeDeltaV2(baseBytes, payload)
			} else {
				raw, err = decodeDelta(baseBytes, payload)
			}
			if err != nil {
				return nil, false, err
			}
		}
		sum := sha256.Sum256(raw)
		if hex.EncodeToString(sum[:]) != h {
			return nil, false, fail(7, "corrupt packed blob %s", h)
		}
		return raw, true, nil
	}
	return nil, false, nil
}

func vcsPackObjects(root string, verify, prune, force bool) (map[string]any, error) {
	snaps, err := vcsListSnapshots(root, "", "", 0)
	if err != nil {
		return nil, err
	}
	// Group hashes by file extension so similar files delta cleanly against each other.
	hashExt := map[string]string{}
	for _, s := range snaps {
		for rel, h := range s.Tree {
			if _, seen := hashExt[h]; !seen {
				hashExt[h] = strings.ToLower(filepath.Ext(rel))
			}
		}
	}
	// Also include any loose object blobs not referenced by ext map.
	objDir := filepath.Join(vcsDir(root), "objects")
	_ = filepath.WalkDir(objDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(objDir, p)
		if rerr != nil {
			return nil
		}
		h := strings.ReplaceAll(filepath.ToSlash(rel), "/", "")
		if len(h) == 64 {
			if _, seen := hashExt[h]; !seen {
				hashExt[h] = ""
			}
		}
		return nil
	})
	groups := map[string][]string{}
	for h, ext := range hashExt {
		groups[ext] = append(groups[ext], h)
	}
	for ext := range groups {
		slices.Sort(groups[ext])
	}
	if err := os.MkdirAll(vcsPacksDir(root), 0700); err != nil {
		return nil, err
	}
	var packBuf bytes.Buffer
	packBuf.WriteString(slpkMagic)
	idx := packIndex{Created: time.Now().UTC().Format(time.RFC3339), Entries: map[string]packIndexEntry{}}
	var rawTotal int64
	var deltaCount int
	var packedBlobs []string

	extKeys := make([]string, 0, len(groups))
	for ext := range groups {
		extKeys = append(extKeys, ext)
	}
	slices.Sort(extKeys)

	var looseBytes int64
	for _, ext := range extKeys {
		hashes := groups[ext]
		type loaded struct {
			h     string
			raw   []byte
			index map[uint64]int
		}
		items := make([]loaded, 0, len(hashes))
		for _, h := range hashes {
			if st, serr := os.Stat(filepath.Join(vcsDir(root), "objects", h[:2], h[2:])); serr == nil {
				looseBytes += st.Size()
			}
			raw, err := vcsReadBlob(root, h)
			if err != nil {
				continue
			}
			items = append(items, loaded{h: h, raw: raw})
		}
		// Sort largest-first inside extension bucket; try a sliding window of up to 8 base items.
		sort.Slice(items, func(i, j int) bool { return len(items[i].raw) > len(items[j].raw) })
		const deltaWindow = 8
		bases := make([]*loaded, 0, deltaWindow)
		for i := range items {
			it := &items[i]
			rawTotal += int64(len(it.raw))
			fullEnc, err := gzipBytes(it.raw)
			if err != nil {
				return nil, err
			}
			chosenEnc := fullEnc
			chosenBase := ""
			if len(it.raw) > 0 {
				for _, b := range bases {
					if len(b.raw) == 0 || len(b.raw) > len(it.raw)*8 {
						continue
					}
					if b.index == nil {
						b.index = buildChunkIndex(b.raw)
					}
					delta := encodeDeltaV2WithIndex(b.raw, it.raw, b.index)
					deltaEnc, err := gzipBytes(delta)
					if err == nil && len(deltaEnc)+45 < len(chosenEnc) {
						chosenEnc = deltaEnc
						chosenBase = b.h
					}
				}
				if chosenBase != "" {
					deltaCount++
				}
			}
			off := int64(packBuf.Len())
			packBuf.Write(chosenEnc)
			idx.Entries[it.h] = packIndexEntry{
				Hash:   it.h,
				Base:   chosenBase,
				Offset: off,
				Length: int64(len(chosenEnc)),
				RawLen: int64(len(it.raw)),
			}
			packedBlobs = append(packedBlobs, it.h)
			if chosenBase == "" {
				if len(bases) >= deltaWindow {
					bases = bases[1:]
				}
				bases = append(bases, it)
			}
		}
	}
	if len(packedBlobs) == 0 {
		return map[string]any{"blobs": 0, "deltas": 0, "raw_bytes": 0, "pack_bytes": 0}, nil
	}
	idSum := sha256.Sum256(packBuf.Bytes())
	packID := hex.EncodeToString(idSum[:16])
	idx.Version = 2
	idx.PackFile = "pack-" + packID + ".slpk"
	idxBytes, err := encodePackIndexV2(idx)
	if err != nil {
		return nil, err
	}
	if !force && looseBytes > 0 && int64(packBuf.Len()+len(idxBytes)) >= looseBytes {
		return map[string]any{
			"blobs":       len(packedBlobs),
			"deltas":      deltaCount,
			"pruned":      0,
			"skipped":     true,
			"reason":      "loose objects are already smaller than pack+index",
			"loose_bytes": looseBytes,
			"raw_bytes":   rawTotal,
			"pack_bytes":  packBuf.Len() + len(idxBytes),
			"ratio":       fmt.Sprintf("%.2fx", float64(max(int64(1), rawTotal))/float64(max(1, packBuf.Len()+len(idxBytes)))),
		}, nil
	}
	packPath := filepath.Join(vcsPacksDir(root), idx.PackFile)
	idxPath := filepath.Join(vcsPacksDir(root), "pack-"+packID+".idx")
	if err := vcsWriteAtomic(packPath, packBuf.Bytes(), 0600); err != nil {
		return nil, err
	}
	if err := vcsWriteAtomic(idxPath, idxBytes, 0600); err != nil {
		return nil, err
	}
	if verify || prune {
		for _, h := range packedBlobs {
			if _, found, err := vcsReadPackBlob(root, h); err != nil || !found {
				return nil, fail(7, "pack verify failed for blob %s: %v", h, err)
			}
		}
	}
	pruned := 0
	if prune {
		for _, h := range packedBlobs {
			loose := filepath.Join(vcsDir(root), "objects", h[:2], h[2:])
			if os.Remove(loose) == nil {
				pruned++
			}
		}
	}
	return map[string]any{
		"pack_id":     packID,
		"pack_file":   idx.PackFile,
		"version":     2,
		"index_fmt":   "SLIX2",
		"blobs":       len(packedBlobs),
		"deltas":      deltaCount,
		"pruned":      pruned,
		"skipped":     false,
		"loose_bytes": looseBytes,
		"raw_bytes":   rawTotal,
		"pack_bytes":  packBuf.Len() + len(idxBytes),
		"ratio":       fmt.Sprintf("%.2fx", float64(max(int64(1), rawTotal))/float64(max(1, packBuf.Len()+len(idxBytes)))),
		"verified":    verify || prune,
	}, nil
}

// ── 2. Rename Detection (exact hash + line/trigram similarity) ──────────────

type renameMatch struct {
	From       string `json:"from"`
	To         string `json:"to"`
	Similarity int    `json:"similarity"`
}

func trigramSet(b []byte) map[string]struct{} {
	s := string(b)
	out := make(map[string]struct{})
	if len(s) < 3 {
		if len(s) > 0 {
			out[s] = struct{}{}
		}
		return out
	}
	for i := 0; i <= len(s)-3; i++ {
		out[s[i:i+3]] = struct{}{}
	}
	return out
}

func similarityPct(a, b []byte) int {
	if bytes.Equal(a, b) {
		return 100
	}
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	sa, sb := trigramSet(a), trigramSet(b)
	inter := 0
	for k := range sa {
		if _, ok := sb[k]; ok {
			inter++
		}
	}
	union := len(sa) + len(sb) - inter
	if union == 0 {
		return 0
	}
	return (inter * 100) / union
}

func vcsDetectRenames(root string, fromTree, toTree map[string]string, d vcsDiffResult, minSim int) ([]renameMatch, vcsDiffResult) {
	if minSim <= 0 {
		minSim = 50
	}
	var renames []renameMatch
	usedDel := map[string]bool{}
	usedAdd := map[string]bool{}
	// Pass 1: exact SHA-256 hash matches (100% rename, zero disk reads).
	byHash := map[string][]string{}
	for _, del := range d.Deleted {
		byHash[fromTree[del]] = append(byHash[fromTree[del]], del)
	}
	for _, add := range d.Added {
		if cands := byHash[toTree[add]]; len(cands) > 0 {
			del := cands[0]
			byHash[toTree[add]] = cands[1:]
			usedDel[del] = true
			usedAdd[add] = true
			renames = append(renames, renameMatch{From: del, To: add, Similarity: 100})
		}
	}
	// Pass 2: fuzzy content similarity for remaining pairs.
	for _, del := range d.Deleted {
		if usedDel[del] {
			continue
		}
		bDel, err := vcsReadBlob(root, fromTree[del])
		if err != nil || isBinary(bDel) {
			continue
		}
		bestAdd := ""
		bestScore := minSim - 1
		for _, add := range d.Added {
			if usedAdd[add] {
				continue
			}
			bAdd, err := vcsReadBlob(root, toTree[add])
			if err != nil || isBinary(bAdd) {
				continue
			}
			if sc := similarityPct(bDel, bAdd); sc > bestScore {
				bestScore = sc
				bestAdd = add
			}
		}
		if bestAdd != "" {
			usedDel[del] = true
			usedAdd[bestAdd] = true
			renames = append(renames, renameMatch{From: del, To: bestAdd, Similarity: bestScore})
		}
	}
	if len(renames) == 0 {
		return nil, d
	}
	remAdd := make([]string, 0, len(d.Added))
	for _, a := range d.Added {
		if !usedAdd[a] {
			remAdd = append(remAdd, a)
		}
	}
	remDel := make([]string, 0, len(d.Deleted))
	for _, dl := range d.Deleted {
		if !usedDel[dl] {
			remDel = append(remDel, dl)
		}
	}
	d.Added = remAdd
	d.Deleted = remDel
	return renames, d
}

// ── 3. Worktrees ────────────────────────────────────────────────────────────

type worktreeEntry struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Branch string `json:"branch"`
	At     string `json:"at"`
}

func vcsWorktreesFile(root string) string { return filepath.Join(vcsDir(root), "worktrees.json") }

func vcsLoadWorktrees(root string) []worktreeEntry {
	var out []worktreeEntry
	b, err := os.ReadFile(vcsWorktreesFile(root))
	if err == nil {
		_ = json.Unmarshal(b, &out)
	}
	return out
}

func vcsSaveWorktrees(root string, list []worktreeEntry) error {
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return vcsWriteAtomic(vcsWorktreesFile(root), b, 0600)
}

// ── 4. Register advanced snapshot VCS commands ──────────────────────────────

func (a *App) vcsAdvancedCommands(grp *cobra.Command) {
	// snap pack [--verify]
	packCmd := a.projectCommand(grp, "pack", "Pack loose blobs into a delta-compressed SLPK v1 packfile (with SHA-256 index)", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		verify, _ := c.Flags().GetBool("verify")
		prune, _ := c.Flags().GetBool("prune")
		force, _ := c.Flags().GetBool("force")
		var res map[string]any
		err := vcsWithLock(p.Root, func() error {
			var e error
			res, e = vcsPackObjectsSolid(p.Root, verify, prune, force)
			return e
		})
		if err != nil {
			return err
		}
		if res["skipped"] == true {
			return a.out(res, "Skipped pack: loose objects (%v B) are already smaller than pack+index (%v B); pass --force to write anyway", res["loose_bytes"], res["pack_bytes"])
		}
		return a.out(res, "Packed %v blob(s) (%v deltas, %v pruned): %v B -> %v B (%v)", res["blobs"], res["deltas"], res["pruned"], res["raw_bytes"], res["pack_bytes"], res["ratio"])
	})
	packCmd.Flags().Bool("verify", true, "Verify every packed blob's SHA-256 round-trip")
	packCmd.Flags().Bool("prune", false, "Remove loose objects after verifying pack integrity")
	packCmd.Flags().Bool("force", false, "Write pack even when loose objects are smaller")

	// snap reflog [--limit N]
	reflogCmd := a.projectCommand(grp, "reflog", "Inspect snapshot HEAD history as HEAD@{n} entries", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		limit, _ := c.Flags().GetInt("limit")
		data, err := os.ReadFile(filepath.Join(vcsDir(p.Root), "oplog.jsonl"))
		if os.IsNotExist(err) {
			return a.out([]map[string]any{}, "Reflog is empty")
		}
		if err != nil {
			return err
		}
		var ops []vcsOp
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line == "" {
				continue
			}
			var op vcsOp
			if json.Unmarshal([]byte(line), &op) == nil {
				ops = append(ops, op)
			}
		}
		slices.Reverse(ops)
		if limit > 0 && len(ops) > limit {
			ops = ops[:limit]
		}
		rows := make([]map[string]any, 0, len(ops))
		lines := make([]string, 0, len(ops))
		for i, op := range ops {
			sid := op.SnapID
			if len(sid) > 12 {
				sid = sid[:12]
			}
			ref := fmt.Sprintf("HEAD@{%d}", i)
			rows = append(rows, map[string]any{"ref": ref, "snap_id": op.SnapID, "action": op.Action, "branch": op.Branch, "at": op.At, "details": op.Details})
			lines = append(lines, fmt.Sprintf("%-12s %-9s %-14s %-12s %s", sid, ref, op.Action, op.Branch, op.Details))
		}
		return a.out(rows, "%s", strings.Join(lines, "\n"))
	})
	reflogCmd.Flags().Int("limit", 30, "Maximum reflog entries")

	// snap renames [FROM] [TO] [--min-similarity 50]
	renCmd := a.projectCommand(grp, "renames [FROM] [TO]", "Detect exact and fuzzy file renames between snapshots (or lane tip and working tree)", cobra.MaximumNArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		minSim, _ := c.Flags().GetInt("min-similarity")
		var fromTree, toTree map[string]string
		if len(args) == 0 {
			br, err := vcsHead(p.Root)
			if err != nil {
				return err
			}
			if tip := vcsBranchTip(p.Root, br); tip != "" {
				s, err := vcsLoadSnapshot(p.Root, tip)
				if err != nil {
					return err
				}
				fromTree = s.Tree
			}
			toTree, _, err = vcsScanTreeWithModes(p.Root, false)
			if err != nil {
				return err
			}
		} else {
			s1, err := vcsLoadSnapshot(p.Root, args[0])
			if err != nil {
				return err
			}
			fromTree = s1.Tree
			if len(args) == 2 {
				s2, err := vcsLoadSnapshot(p.Root, args[1])
				if err != nil {
					return err
				}
				toTree = s2.Tree
			} else {
				toTree, _, err = vcsScanTreeWithModes(p.Root, false)
				if err != nil {
					return err
				}
			}
		}
		d := vcsCompareTrees(fromTree, toTree)
		rens, rem := vcsDetectRenames(p.Root, fromTree, toTree, d, minSim)
		lines := make([]string, 0, len(rens))
		for _, r := range rens {
			lines = append(lines, fmt.Sprintf("R%03d  %s -> %s", r.Similarity, r.From, r.To))
		}
		if len(lines) == 0 {
			lines = append(lines, "No renames detected")
		}
		return a.out(map[string]any{"renames": rens, "added": rem.Added, "deleted": rem.Deleted, "modified": rem.Modified}, "%s", strings.Join(lines, "\n"))
	})
	renCmd.Flags().Int("min-similarity", 50, "Minimum trigram similarity percentage (1-100)")

	// snap blame-follow FILE [REF] — blame following renames and merge parents.
	a.projectCommand(grp, "blame-follow FILE [REF]", "Line attribution following exact-content renames and merge parents", cobra.RangeArgs(1, 2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		ref := ""
		if len(args) > 1 {
			ref = args[1]
		} else {
			br, err := vcsHead(p.Root)
			if err != nil {
				return err
			}
			ref = br
		}
		tip, err := vcsLoadSnapshot(p.Root, ref)
		if err != nil {
			return err
		}
		curPath := filepath.ToSlash(filepath.Clean(args[0]))
		if tip.Tree[curPath] == "" {
			return fail(3, "unknown file %s", curPath)
		}
		// Walk DAG backwards tracking renames by exact blob hash when file disappears.
		type step struct {
			snap vcsSnapshot
			path string
		}
		var steps []step
		seen := map[string]bool{}
		cur := tip
		for !seen[cur.ID] {
			seen[cur.ID] = true
			steps = append(steps, step{snap: cur, path: curPath})
			parents := cur.allParents()
			if len(parents) == 0 {
				break
			}
			// Prefer parent containing current path (including merge parents!).
			chosen := vcsSnapshot{}
			found := false
			curHash := cur.Tree[curPath]
			for _, pid := range parents {
				ps, err := vcsLoadSnapshot(p.Root, pid)
				if err != nil {
					continue
				}
				if ps.Tree[curPath] != "" {
					chosen = ps
					found = true
					break
				}
			}
			if !found {
				// Follow rename via exact SHA-256 hash match in first parent.
				ps, err := vcsLoadSnapshot(p.Root, parents[0])
				if err != nil {
					break
				}
				for oldP, oldH := range ps.Tree {
					if oldH == curHash && curHash != "" {
						curPath = oldP
						chosen = ps
						found = true
						break
					}
				}
			}
			if !found {
				break
			}
			cur = chosen
		}
		slices.Reverse(steps)
		var lines []string
		var rows []map[string]any
		prev := ""
		for _, st := range steps {
			h := st.snap.Tree[st.path]
			if h == prev || h == "" {
				continue
			}
			prev = h
			b, err := vcsReadBlob(p.Root, h)
			if err != nil || isBinary(b) {
				return fail(4, "cannot blame binary or unreadable blob")
			}
			next := splitLines(b)
			out := make([]map[string]any, 0, len(next))
			i := 0
			for _, op := range computeLCSDiff(lines, next) {
				switch op.kind {
				case ' ':
					out = append(out, rows[i])
					i++
				case '-':
					i++
				case '+':
					out = append(out, map[string]any{"snapshot": st.snap.ID, "agent": st.snap.Agent, "path": st.path, "text": op.text})
				}
			}
			lines, rows = next, out
		}
		var outLines []string
		for i, r := range rows {
			sid := r["snapshot"].(string)
			if len(sid) > 12 {
				sid = sid[:12]
			}
			outLines = append(outLines, fmt.Sprintf("%s %-10v %-20v %5d %v", sid, r["agent"], r["path"], i+1, r["text"]))
		}
		return a.out(rows, "%s", strings.Join(outLines, "\n"))
	})

	// snap worktree add|list|remove
	wtGrp := &cobra.Command{Use: "worktree", Short: "Manage multiple simultaneous working checkouts sharing .siltpm/vcs"}
	grp.AddCommand(wtGrp)

	wtAdd := a.projectCommand(wtGrp, "add PATH [BRANCH]", "Create a linked worktree checked out at BRANCH (or new lane)", cobra.RangeArgs(1, 2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		target, err := filepath.Abs(args[0])
		if err != nil {
			return err
		}
		br := filepath.Base(target)
		if len(args) > 1 {
			br = args[1]
		}
		if info, err := os.Stat(target); err == nil && info.IsDir() {
			ents, _ := os.ReadDir(target)
			if len(ents) > 0 {
				return fail(4, "worktree path %s is not empty", target)
			}
		}
		return vcsWithLock(p.Root, func() error {
			tip := vcsBranchTip(p.Root, br)
			if tip == "" {
				cur, _ := vcsHead(p.Root)
				tip = vcsBranchTip(p.Root, cur)
				if tip == "" {
					return fail(3, "no snapshots yet to populate worktree")
				}
				if err := vcsSetBranchTip(p.Root, br, tip); err != nil {
					return err
				}
			}
			snap, err := vcsLoadSnapshot(p.Root, tip)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(target, 0755); err != nil {
				return err
			}
			for rel, h := range snap.Tree {
				b, err := vcsReadBlob(p.Root, h)
				if err != nil {
					return err
				}
				dst := filepath.Join(target, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
					return err
				}
				perm := os.FileMode(0644)
				if snap.Modes[rel]&0111 != 0 {
					perm = 0755
				}
				if err := os.WriteFile(dst, b, perm); err != nil {
					return err
				}
			}
			metaDir := filepath.Join(target, ".siltpm")
			_ = os.MkdirAll(metaDir, 0700)
			ptr, _ := json.MarshalIndent(map[string]string{"main_root": p.Root, "branch": br, "snapshot": tip}, "", "  ")
			if err := vcsWriteAtomic(filepath.Join(metaDir, "worktree.json"), ptr, 0600); err != nil {
				return err
			}
			vcsClearWorktreeCache(target)
			list := vcsLoadWorktrees(p.Root)
			list = append(list, worktreeEntry{Name: filepath.Base(target), Path: target, Branch: br, At: time.Now().UTC().Format(time.RFC3339)})
			if err := vcsSaveWorktrees(p.Root, list); err != nil {
				return err
			}
			return a.out(map[string]any{"path": target, "branch": br, "snapshot": tip}, "Added worktree %s on lane %s (%s)", target, br, tip[:min(12, len(tip))])
		})
	})
	_ = wtAdd

	a.projectCommand(wtGrp, "list", "List linked worktrees", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		list := vcsLoadWorktrees(p.Root)
		lines := []string{fmt.Sprintf("%-18s %-18s %s", "main", "(primary)", p.Root)}
		for _, w := range list {
			lines = append(lines, fmt.Sprintf("%-18s %-18s %s", w.Name, w.Branch, w.Path))
		}
		return a.out(list, "%s", strings.Join(lines, "\n"))
	})

	wtRm := a.projectCommand(wtGrp, "remove PATH", "Unregister and delete a linked worktree (requires --yes)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		yes, _ := c.Flags().GetBool("yes")
		if !yes {
			return fail(5, "pass --yes to remove worktree %s", args[0])
		}
		target, err := filepath.Abs(args[0])
		if err != nil {
			return err
		}
		if filepath.Clean(target) == filepath.Clean(p.Root) {
			return fail(4, "cannot remove primary project root")
		}
		list := vcsLoadWorktrees(p.Root)
		kept := make([]worktreeEntry, 0, len(list))
		found := false
		for _, w := range list {
			if filepath.Clean(w.Path) == filepath.Clean(target) {
				found = true
				continue
			}
			kept = append(kept, w)
		}
		if !found {
			return fail(3, "unknown worktree %s", target)
		}
		if err := os.RemoveAll(target); err != nil {
			return err
		}
		vcsClearWorktreeCache(target)
		if err := vcsSaveWorktrees(p.Root, kept); err != nil {
			return err
		}
		return a.out(map[string]any{"removed": target}, "Removed worktree %s", target)
	})
	wtRm.Flags().Bool("yes", false, "Confirm deleting the worktree directory")

	// snap rebase-i BASE --plan "pick id; reword id msg; squash id; drop id"
	riCmd := a.projectCommand(grp, "rebase-i BASE", "Non-interactive/agent-friendly interactive rebase (pick, reword, squash, drop)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		planText, _ := c.Flags().GetString("plan")
		planFile, _ := c.Flags().GetString("plan-file")
		if planFile != "" {
			b, err := os.ReadFile(planFile)
			if err != nil {
				return err
			}
			planText = string(b)
		}
		if strings.TrimSpace(planText) == "" {
			return fail(2, "provide --plan or --plan-file with lines: pick|reword|squash|drop <snap_id> [message]")
		}
		return vcsWithLock(p.Root, func() error {
			lane, err := vcsHead(p.Root)
			if err != nil {
				return err
			}
			base, err := vcsLoadSnapshot(p.Root, args[0])
			if err != nil {
				return err
			}
			rawLines := strings.Split(strings.NewReplacer(";", "\n").Replace(planText), "\n")
			parentID := base.ID
			var lastSnap vcsSnapshot
			var steps int
			for _, ln := range rawLines {
				ln = strings.TrimSpace(ln)
				if ln == "" || strings.HasPrefix(ln, "#") {
					continue
				}
				parts := strings.Fields(ln)
				if len(parts) < 2 {
					return fail(2, "invalid rebase plan line %q", ln)
				}
				op := strings.ToLower(parts[0])
				src, err := vcsLoadSnapshot(p.Root, parts[1])
				if err != nil {
					return err
				}
				switch op {
				case "drop":
					continue
				case "pick":
					s, err := writeDetached(p.Root, lane, []string{parentID}, src.Task, src.Agent, src.Message, src.Tree, src.Modes)
					if err != nil {
						return err
					}
					lastSnap = s
				case "reword":
					msg := strings.TrimSpace(strings.Join(parts[2:], " "))
					if msg == "" {
						return fail(2, "reword requires a message on %q", ln)
					}
					s, err := writeDetached(p.Root, lane, []string{parentID}, src.Task, src.Agent, msg, src.Tree, src.Modes)
					if err != nil {
						return err
					}
					lastSnap = s
				case "squash":
					if lastSnap.ID == "" {
						return fail(2, "cannot squash first commit without a preceding pick/reword")
					}
					msg := lastSnap.Message + "\n\n" + src.Message
					if extraMsg := strings.TrimSpace(strings.Join(parts[2:], " ")); extraMsg != "" {
						msg = lastSnap.Message + "\n\n" + extraMsg
					}
					prevParents := lastSnap.allParents()
					s, err := writeDetached(p.Root, lane, prevParents, lastSnap.Task, lastSnap.Agent, msg, src.Tree, src.Modes)
					if err != nil {
						return err
					}
					lastSnap = s
				default:
					return fail(2, "unknown rebase action %q (use pick, reword, squash, drop)", op)
				}
				parentID = lastSnap.ID
				steps++
			}
			if steps == 0 {
				return fail(2, "rebase plan produced no snapshots")
			}
			if err := vcsSetBranchTip(p.Root, lane, lastSnap.ID); err != nil {
				return err
			}
			vcsAppendOp(p.Root, vcsOp{Action: "rebase-i", Branch: lane, SnapID: lastSnap.ID, Details: fmt.Sprintf("%d step(s) onto %s", steps, base.ID[:min(12, len(base.ID))])})
			return a.out(lastSnap, "Interactive rebase complete on %s -> %s (%d step(s))", lane, lastSnap.ID[:min(12, len(lastSnap.ID))], steps)
		})
	})
	riCmd.Flags().String("plan", "", "Inline plan separated by ';' or newlines")
	riCmd.Flags().String("plan-file", "", "Path to rebase plan file")

	// snap keygen / sign / verify (built-in pure-Go Ed25519 default; optional GPG or ssh-keygen -Y)
	a.vcsEd25519KeygenCommand(grp)
	signCmd := a.projectCommand(grp, "sign [REF]", "Create a detached Ed25519 (built-in), GPG, or SSH signature for a snapshot", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		ref := ""
		if len(args) > 0 {
			ref = args[0]
		} else {
			br, err := vcsHead(p.Root)
			if err != nil {
				return err
			}
			ref = br
		}
		snap, err := vcsLoadSnapshot(p.Root, ref)
		if err != nil {
			return err
		}
		useSSH, _ := c.Flags().GetBool("ssh")
		useGPG, _ := c.Flags().GetBool("gpg")
		key, _ := c.Flags().GetString("key")
		if useSSH && useGPG {
			return fail(2, "pass only one of --ssh or --gpg")
		}
		if !useSSH && !useGPG {
			res, err := signSnapshotEd25519(p.Root, snap, key)
			if err != nil {
				return err
			}
			return a.out(res, "Signed %s (Ed25519 %s)", shortSnapID(snap.ID), res["fingerprint"])
		}
		payload := []byte(snap.ID + "\n" + snap.TreeHash + "\n")
		sigDir := filepath.Join(vcsDir(p.Root), "sigs")
		if err := os.MkdirAll(sigDir, 0700); err != nil {
			return err
		}
		if useSSH {
			if _, err := exec.LookPath("ssh-keygen"); err != nil {
				return fail(6, "ssh-keygen not found on PATH")
			}
			if key == "" {
				return fail(2, "--key PATH to SSH private key is required with --ssh")
			}
			tmp := filepath.Join(sigDir, snap.ID+".payload")
			if err := os.WriteFile(tmp, payload, 0600); err != nil {
				return err
			}
			defer os.Remove(tmp)
			cmd := exec.Command("ssh-keygen", "-Y", "sign", "-f", key, "-n", "siltpm", tmp)
			if out, err := cmd.CombinedOutput(); err != nil {
				return fail(6, "ssh-keygen sign failed: %s", strings.TrimSpace(string(out)))
			}
			dst := filepath.Join(sigDir, snap.ID+".ssh.sig")
			if err := os.Rename(tmp+".sig", dst); err != nil {
				return err
			}
			return a.out(map[string]any{"snapshot": snap.ID, "scheme": "ssh", "sig": dst}, "Signed %s (SSH)", snap.ID[:min(12, len(snap.ID))])
		}
		if _, err := exec.LookPath("gpg"); err != nil {
			return fail(6, "gpg not found on PATH (or omit --gpg for built-in Ed25519 signing)")
		}
		dst := filepath.Join(sigDir, snap.ID+".gpg.sig")
		gpgArgs := []string{"--batch", "--yes", "--detach-sign", "--armor", "-o", dst}
		if key != "" {
			gpgArgs = append(gpgArgs, "-u", key)
		}
		cmd := exec.Command("gpg", gpgArgs...)
		cmd.Stdin = bytes.NewReader(payload)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fail(6, "gpg sign failed: %s", strings.TrimSpace(string(out)))
		}
		return a.out(map[string]any{"snapshot": snap.ID, "scheme": "gpg", "sig": dst}, "Signed %s (GPG)", snap.ID[:min(12, len(snap.ID))])
	})
	signCmd.Flags().Bool("ssh", false, "Use ssh-keygen -Y instead of built-in Ed25519")
	signCmd.Flags().Bool("gpg", false, "Use GPG instead of built-in Ed25519")
	signCmd.Flags().String("key", "", "Ed25519 private key path, GPG key ID, or SSH private key path")

	verifyCmd := a.projectCommand(grp, "verify [REF]", "Verify detached Ed25519, GPG, or SSH signature for a snapshot", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		ref := ""
		if len(args) > 0 {
			ref = args[0]
		} else {
			br, err := vcsHead(p.Root)
			if err != nil {
				return err
			}
			ref = br
		}
		snap, err := vcsLoadSnapshot(p.Root, ref)
		if err != nil {
			return err
		}
		sigDir := filepath.Join(vcsDir(p.Root), "sigs")
		edSig := filepath.Join(sigDir, snap.ID+".ed25519.sig")
		if _, err := os.Stat(edSig); err == nil {
			pubArg, _ := c.Flags().GetString("pub")
			res, err := verifySnapshotEd25519(edSig, snap, pubArg)
			if err != nil {
				return err
			}
			return a.out(res, "Valid Ed25519 signature on %s (%s)", shortSnapID(snap.ID), res["fingerprint"])
		}
		payload := []byte(snap.ID + "\n" + snap.TreeHash + "\n")
		gpgSig := filepath.Join(sigDir, snap.ID+".gpg.sig")
		sshSig := filepath.Join(sigDir, snap.ID+".ssh.sig")
		if _, err := os.Stat(gpgSig); err == nil {
			if _, err := exec.LookPath("gpg"); err != nil {
				return fail(6, "gpg not found on PATH")
			}
			cmd := exec.Command("gpg", "--verify", gpgSig, "-")
			cmd.Stdin = bytes.NewReader(payload)
			out, err := cmd.CombinedOutput()
			if err != nil {
				return fail(7, "GPG signature verification failed for %s: %s", snap.ID[:min(12, len(snap.ID))], strings.TrimSpace(string(out)))
			}
			return a.out(map[string]any{"snapshot": snap.ID, "scheme": "gpg", "valid": true}, "Valid GPG signature on %s", snap.ID[:min(12, len(snap.ID))])
		}
		if _, err := os.Stat(sshSig); err == nil {
			allowed, _ := c.Flags().GetString("allowed-signers")
			if allowed == "" {
				return fail(2, "--allowed-signers FILE required to verify SSH signature")
			}
			if _, err := exec.LookPath("ssh-keygen"); err != nil {
				return fail(6, "ssh-keygen not found on PATH")
			}
			principal, _ := c.Flags().GetString("principal")
			cmd := exec.Command("ssh-keygen", "-Y", "verify", "-f", allowed, "-I", principal, "-n", "siltpm", "-s", sshSig)
			cmd.Stdin = bytes.NewReader(payload)
			out, err := cmd.CombinedOutput()
			if err != nil {
				return fail(7, "SSH signature verification failed: %s", strings.TrimSpace(string(out)))
			}
			return a.out(map[string]any{"snapshot": snap.ID, "scheme": "ssh", "valid": true}, "Valid SSH signature on %s", snap.ID[:min(12, len(snap.ID))])
		}
		return fail(3, "no signature stored for snapshot %s", snap.ID[:min(12, len(snap.ID))])
	})
	verifyCmd.Flags().String("pub", "", "Trusted Ed25519 public key (hex or file path)")
	verifyCmd.Flags().String("allowed-signers", "", "SSH allowed_signers file for SSH verification")
	verifyCmd.Flags().String("principal", "", "Expected signer identity/principal for SSH verification")

	// snap clean / mv / rm
	cleanCmd := a.projectCommand(grp, "clean", "List or delete untracked files not present in the current lane tip", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		yes, _ := c.Flags().GetBool("yes")
		br, err := vcsHead(p.Root)
		if err != nil {
			return err
		}
		tip := vcsBranchTip(p.Root, br)
		tracked := map[string]string{}
		if tip != "" {
			s, err := vcsLoadSnapshot(p.Root, tip)
			if err != nil {
				return err
			}
			tracked = s.Tree
		}
		cur, _, err := vcsScanTreeWithModes(p.Root, false)
		if err != nil {
			return err
		}
		var untracked []string
		for rel := range cur {
			if _, ok := tracked[rel]; !ok {
				untracked = append(untracked, rel)
			}
		}
		slices.Sort(untracked)
		if !yes {
			return a.out(map[string]any{"would_remove": untracked, "removed": 0}, "Would remove %d untracked file(s) (pass --yes to delete):\n%s", len(untracked), strings.Join(untracked, "\n"))
		}
		for _, rel := range untracked {
			_ = os.Remove(filepath.Join(p.Root, filepath.FromSlash(rel)))
		}
		return a.out(map[string]any{"removed_files": untracked, "removed": len(untracked)}, "Removed %d untracked file(s)", len(untracked))
	})
	cleanCmd.Flags().Bool("yes", false, "Actually delete untracked files")

	a.projectCommand(grp, "mv SRC DST", "Atomically move/rename a file inside the project workspace", cobra.ExactArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		srcRel := filepath.ToSlash(filepath.Clean(args[0]))
		dstRel := filepath.ToSlash(filepath.Clean(args[1]))
		if err := vcsCheckPath(p.Root, srcRel); err != nil {
			return err
		}
		if err := vcsCheckPath(p.Root, dstRel); err != nil {
			return err
		}
		dstFull := filepath.Join(p.Root, filepath.FromSlash(dstRel))
		if err := os.MkdirAll(filepath.Dir(dstFull), 0755); err != nil {
			return err
		}
		if err := os.Rename(filepath.Join(p.Root, filepath.FromSlash(srcRel)), dstFull); err != nil {
			return err
		}
		return a.out(map[string]any{"from": srcRel, "to": dstRel}, "Moved %s -> %s", srcRel, dstRel)
	})

	rmCmd := a.projectCommand(grp, "rm PATH", "Delete a file from the working tree (requires --yes)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		yes, _ := c.Flags().GetBool("yes")
		if !yes {
			return fail(5, "pass --yes to remove %s", args[0])
		}
		rel := filepath.ToSlash(filepath.Clean(args[0]))
		if err := vcsCheckPath(p.Root, rel); err != nil {
			return err
		}
		if err := os.Remove(filepath.Join(p.Root, filepath.FromSlash(rel))); err != nil {
			return err
		}
		return a.out(map[string]any{"removed": rel}, "Removed %s", rel)
	})
	rmCmd.Flags().Bool("yes", false, "Confirm deleting the file")

	// snap format-patch FROM..TO --out-dir DIR / snap am PATCH...
	fpCmd := a.projectCommand(grp, "format-patch RANGE", "Export a patch series (mbox format) for snapshots in FROM..TO", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		outDir, _ := c.Flags().GetString("out-dir")
		if outDir == "" {
			outDir = "."
		}
		parts := strings.SplitN(args[0], "..", 2)
		if len(parts) != 2 {
			return fail(2, "RANGE must be FROM..TO")
		}
		from, err := vcsLoadSnapshot(p.Root, parts[0])
		if err != nil {
			return err
		}
		to, err := vcsLoadSnapshot(p.Root, parts[1])
		if err != nil {
			return err
		}
		series, err := firstParentRange(p.Root, to.ID, from.ID)
		if err != nil {
			return err
		}
		slices.Reverse(series)
		if err := os.MkdirAll(outDir, 0755); err != nil {
			return err
		}
		slugRe := regexp.MustCompile(`[^a-zA-Z0-9]+`)
		var files []string
		for i, s := range series {
			var pTree map[string]string
			var pModes map[string]uint32
			if ps := s.allParents(); len(ps) > 0 {
				if parent, e := vcsLoadSnapshot(p.Root, ps[0]); e == nil {
					pTree = parent.Tree
					pModes = parent.Modes
				}
			}
			d, err := vcsBuildPatch(p.Root, pTree, s.Tree, pModes, s.Modes)
			if err != nil {
				return err
			}
			slug := strings.Trim(strings.ToLower(slugRe.ReplaceAllString(s.Message, "-")), "-")
			if len(slug) > 40 {
				slug = slug[:40]
			}
			if slug == "" {
				slug = "patch"
			}
			name := fmt.Sprintf("%04d-%s.patch", i+1, slug)
			full := filepath.Join(outDir, name)
			var body strings.Builder
			fmt.Fprintf(&body, "From %s Mon Sep 17 00:00:00 2001\n", s.ID)
			fmt.Fprintf(&body, "From: %s\n", s.Agent)
			fmt.Fprintf(&body, "Date: %s\n", s.At)
			fmt.Fprintf(&body, "Subject: [PATCH %d/%d] %s\n", i+1, len(series), s.Message)
			fmt.Fprintf(&body, "Silt-Snapshot: %s\n\n---\n\n%s", s.ID, d.Patch)
			if err := os.WriteFile(full, []byte(body.String()), 0644); err != nil {
				return err
			}
			files = append(files, full)
		}
		return a.out(map[string]any{"files": files, "count": len(files)}, "Wrote %d patch file(s) to %s", len(files), outDir)
	})
	fpCmd.Flags().String("out-dir", ".", "Directory to write numbered .patch files")

	amCmd := a.projectCommand(grp, "am PATCH_FILE...", "Apply one or more patch files (pure Go by default; optional --git-apply) and save snapshots", cobra.MinimumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		useGit, _ := c.Flags().GetBool("git-apply")
		var applied []string
		for _, pf := range args {
			abs, err := filepath.Abs(pf)
			if err != nil {
				return err
			}
			if useGit {
				if _, err := gitExec(p.Root, 30*time.Second, "apply", "--whitespace=nowarn", abs); err != nil {
					return err
				}
			} else {
				raw, err := os.ReadFile(abs)
				if err != nil {
					return err
				}
				if _, err := applyUnifiedPatchPure(p.Root, raw); err != nil {
					return err
				}
			}
			var snap vcsSnapshot
			if err := vcsWithLock(p.Root, func() error {
				return vcsCreateSnapshotLocked(p.Root, "", "", "am", "apply patch "+filepath.Base(pf), &snap)
			}); err != nil {
				return err
			}
			applied = append(applied, snap.ID)
		}
		return a.out(map[string]any{"applied": applied}, "Applied %d patch(es)", len(applied))
	})
	amCmd.Flags().Bool("git-apply", false, "Use host git apply instead of the built-in pure-Go patch applier")

	// snap submodule status|add|update
	subGrp := &cobra.Command{Use: "submodule", Short: "Inspect, pin, or update Git submodules"}
	grp.AddCommand(subGrp)
	a.projectCommand(subGrp, "status", "Show pinned submodule commit status", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		out, err := gitExec(p.Root, 20*time.Second, "submodule", "status")
		if err != nil {
			return err
		}
		return a.out(map[string]any{"status": out}, "%s", out)
	})
	subUpd := a.projectCommand(subGrp, "update", "Run git submodule update --init --recursive (requires --yes)", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to update submodules")
		}
		out, err := gitExec(p.Root, 120*time.Second, "submodule", "update", "--init", "--recursive")
		if err != nil {
			return err
		}
		return a.out(map[string]any{"output": out}, "Submodules updated")
	})
	subUpd.Flags().Bool("yes", false, "Confirm running submodule update")
	subAdd := a.projectCommand(subGrp, "add URL PATH", "Register a Git submodule (requires --yes)", cobra.ExactArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		if strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[1], "-") {
			return fail(2, "submodule URL and path must not start with '-'")
		}
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to add submodule %s at %s", args[0], args[1])
		}
		out, err := gitExec(p.Root, 120*time.Second, "submodule", "add", "--", args[0], args[1])
		if err != nil {
			return err
		}
		return a.out(map[string]any{"url": args[0], "path": args[1], "output": out}, "Added submodule %s at %s", args[0], args[1])
	})
	subAdd.Flags().Bool("yes", false, "Confirm adding submodule")

	// snap lfs track|list|status|store
	lfsGrp := &cobra.Command{Use: "lfs", Short: "Track large binary assets with SHA-256 pointer files"}
	grp.AddCommand(lfsGrp)
	lfsCfg := func(root string) string { return filepath.Join(root, ".siltpm", "lfs.json") }
	loadLFS := func(root string) ([]string, error) {
		var pats []string
		b, e := os.ReadFile(lfsCfg(root))
		if os.IsNotExist(e) {
			return pats, nil
		}
		if e != nil {
			return nil, e
		}
		if json.Unmarshal(b, &pats) != nil {
			return nil, fail(7, "invalid asset tracking configuration")
		}
		return pats, nil
	}
	a.projectCommand(lfsGrp, "track PATTERN", "Register a glob pattern (e.g. *.psd, *.bin) for LFS pointer tracking", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		pats, e := loadLFS(p.Root)
		if e != nil {
			return e
		}
		if _, e := filepath.Match(args[0], ""); e != nil || args[0] == "" {
			return fail(2, "invalid tracking pattern")
		}
		if !slices.Contains(pats, args[0]) {
			pats = append(pats, args[0])
		}
		b, _ := json.MarshalIndent(pats, "", "  ")
		if err := vcsWriteAtomic(lfsCfg(p.Root), b, 0600); err != nil {
			return err
		}
		return a.out(pats, "LFS tracking %s (%d pattern(s))", args[0], len(pats))
	})
	a.projectCommand(lfsGrp, "list", "List configured LFS patterns", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		pats, e := loadLFS(p.Root)
		if e != nil {
			return e
		}
		return a.out(pats, "%s", strings.Join(pats, "\n"))
	})
	for _, op := range []string{"status", "push", "pull"} {
		use, help, args := op, "List matching assets and SHA-256 hashes", cobra.NoArgs
		if op == "pull" {
			use = "pull HASH"
			help = "Verify a remote asset and save it locally"
			args = cobra.ExactArgs(1)
		}
		if op == "push" {
			help = "Send each tracked object once to a directory or HTTPS store"
		}
		cmd := a.projectCommand(lfsGrp, use, help, args, func(p *Project, c *cobra.Command, args []string) error {
			if p.Root == "" {
				return fail(3, "link a project directory first")
			}
			var dst *assetRemote
			if op != "status" {
				remote, e := resolveAssetRemote(c)
				if e != nil {
					return e
				}
				dst = &remote
				if op == "pull" {
					h := strings.ToLower(strings.TrimSpace(args[0]))
					out, _ := c.Flags().GetString("out")
					size, e := dst.pull(c.Context(), filepath.Join(vcsDir(p.Root), "lfs"), h, out)
					if e != nil {
						return e
					}
					return a.out(map[string]any{"sha256": h, "size": size}, "Fetched LFS object %s (%d bytes)", h[:12], size)
				}
			}
			pats, e := loadLFS(p.Root)
			if e != nil {
				return e
			}
			ignored, _ := c.Flags().GetBool("include-ignored")
			rows, n, e := scanAssets(c.Context(), p.Root, pats, dst, ignored)
			if e != nil {
				return e
			}
			if dst != nil {
				return a.out(map[string]any{"pushed": n, "remote": dst.path, "files": rows}, "Pushed %d LFS object(s) to %s", n, dst.path)
			}
			var lines []string
			for _, r := range rows {
				lines = append(lines, fmt.Sprintf("%s  %d  %s", r["sha256"], r["size"], r["path"]))
			}
			return a.out(rows, "%d LFS-tracked file(s)\n%s", len(rows), strings.Join(lines, "\n"))
		})
		if op != "status" {
			cmd.Flags().String("remote", "", "Directory or HTTPS base URL")
			cmd.Flags().String("token-env", "", "Environment variable holding the bearer token")
		}
		if op == "pull" {
			cmd.Flags().String("out", "", "New destination file")
		} else {
			cmd.Flags().Bool("include-ignored", false, "Include matching ignored files")
		}
	}

	// snap git-export [REF] — materialize native Git commit object directly from Silt snapshot.
	a.projectCommand(grp, "git-export [REF]", "Export a Silt snapshot into a native Git commit object (no working tree edits)", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		ref := ""
		if len(args) > 0 {
			ref = args[0]
		} else {
			br, err := vcsHead(p.Root)
			if err != nil {
				return err
			}
			ref = br
		}
		snap, err := vcsLoadSnapshot(p.Root, ref)
		if err != nil {
			return err
		}
		// Hash each blob into Git object DB and feed mktree.
		type treeNode struct {
			entries []string
		}
		dirs := map[string]*treeNode{"": {}}
		paths := make([]string, 0, len(snap.Tree))
		for rel := range snap.Tree {
			paths = append(paths, rel)
		}
		slices.Sort(paths)
		var indexBuf strings.Builder
		for _, rel := range paths {
			raw, err := vcsReadBlob(p.Root, snap.Tree[rel])
			if err != nil {
				return err
			}
			cmd := exec.Command("git", "-C", p.Root, "hash-object", "-w", "--stdin")
			cmd.Stdin = bytes.NewReader(raw)
			out, err := cmd.Output()
			if err != nil {
				return fail(6, "git hash-object failed for %s: %v", rel, err)
			}
			oid := strings.TrimSpace(string(out))
			mode := "100644"
			if snap.Modes[rel]&0111 != 0 {
				mode = "100755"
			}
			fmt.Fprintf(&indexBuf, "%s %s\t%s\n", mode, oid, rel)
		}
		_ = dirs
		tmpIdx := filepath.Join(vcsDir(p.Root), "git-export.index")
		defer os.Remove(tmpIdx)
		ui := exec.Command("git", "-C", p.Root, "update-index", "--index-info")
		ui.Env = append(os.Environ(), "GIT_INDEX_FILE="+tmpIdx)
		ui.Stdin = strings.NewReader(indexBuf.String())
		if out, err := ui.CombinedOutput(); err != nil {
			return fail(6, "git update-index failed: %s", strings.TrimSpace(string(out)))
		}
		wt := exec.Command("git", "-C", p.Root, "write-tree")
		wt.Env = append(os.Environ(), "GIT_INDEX_FILE="+tmpIdx)
		treeOIDBytes, err := wt.Output()
		if err != nil {
			return fail(6, "git write-tree failed: %v", err)
		}
		treeOID := strings.TrimSpace(string(treeOIDBytes))
		ct := exec.Command("git", "-C", p.Root, "commit-tree", treeOID, "-m", snap.Message+"\n\nSilt-Snapshot: "+snap.ID)
		commitOIDBytes, err := ct.Output()
		if err != nil {
			return fail(6, "git commit-tree failed: %v", err)
		}
		commitOID := strings.TrimSpace(string(commitOIDBytes))
		return a.out(map[string]any{"snapshot": snap.ID, "git_tree": treeOID, "git_commit": commitOID}, "Exported %s -> Git commit %s", snap.ID[:min(12, len(snap.ID))], commitOID[:min(12, len(commitOID))])
	})

	// snap fsmonitor enable|disable|status
	fsmGrp := &cobra.Command{Use: "fsmonitor", Short: "Directory-mtime cache acceleration for large monorepos"}
	grp.AddCommand(fsmGrp)
	fsmPath := func(root string) string { return filepath.Join(vcsDir(root), "fsmonitor.json") }
	a.projectCommand(fsmGrp, "enable", "Enable fsmonitor directory mtime cache", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		mtimes := map[string]int64{}
		_ = filepath.WalkDir(p.Root, func(full string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(p.Root, full)
			slash := filepath.ToSlash(rel)
			if slash != "." && vcsShouldSkip(slash) {
				return filepath.SkipDir
			}
			if st, e := d.Info(); e == nil {
				mtimes[slash] = st.ModTime().UnixNano()
			}
			return nil
		})
		b, _ := json.Marshal(map[string]any{"enabled": true, "updated": time.Now().UTC().Format(time.RFC3339), "dirs": mtimes})
		if err := vcsWriteAtomic(fsmPath(p.Root), b, 0600); err != nil {
			return err
		}
		return a.out(map[string]any{"enabled": true, "dirs_indexed": len(mtimes)}, "fsmonitor enabled (%d directories cached)", len(mtimes))
	})
	a.projectCommand(fsmGrp, "disable", "Disable and remove fsmonitor cache", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		_ = os.Remove(fsmPath(p.Root))
		return a.out(map[string]any{"enabled": false}, "fsmonitor disabled")
	})
	a.projectCommand(fsmGrp, "status", "Show fsmonitor cache state and changed directories since snapshot", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		b, err := os.ReadFile(fsmPath(p.Root))
		if err != nil {
			return a.out(map[string]any{"enabled": false}, "fsmonitor disabled")
		}
		var state struct {
			Enabled bool             `json:"enabled"`
			Updated string           `json:"updated"`
			Dirs    map[string]int64 `json:"dirs"`
		}
		_ = json.Unmarshal(b, &state)
		changed := 0
		for rel, oldMT := range state.Dirs {
			full := p.Root
			if rel != "." {
				full = filepath.Join(p.Root, filepath.FromSlash(rel))
			}
			if st, e := os.Stat(full); e != nil || st.ModTime().UnixNano() != oldMT {
				changed++
			}
		}
		return a.out(map[string]any{"enabled": state.Enabled, "updated": state.Updated, "dirs_indexed": len(state.Dirs), "dirs_changed": strconv.Itoa(changed)}, "fsmonitor enabled · %d dir(s) cached · %d changed", len(state.Dirs), changed)
	})

	a.vcsHooksAndToolsCommands(grp)
}
