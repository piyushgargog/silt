package siltpm

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// SLPK3 / SLIX3 — Delta + solid-block zlib pack format.
// Near-duplicate files within an extension bucket are first delta-encoded across an
// unlimited file window (catching matches far wider than zlib's 32 KiB window), then
// grouped by extension and compressed into shared BestCompression zlib solid blocks.
const (
	slpk3Magic         = "SLPK3\x00\x00\x00"
	slix3Magic         = "SLIX3\x00"
	solidBlockMaxBytes = 2 << 20 // 2 MiB uncompressed per solid block
	solidNoBase        = uint32(0xffffffff)
)

type solidBlockMeta struct {
	Offset  uint32
	CompLen uint32
	RawLen  uint32
}

type solidEntryMeta struct {
	Hash     [32]byte
	BlockIdx uint16
	InnerOff uint32
	DataLen  uint32
	BaseIdx  uint32 // index into entries[], or solidNoBase for raw content
}

func encodeSolidIndexV3(packFile string, blocks []solidBlockMeta, entries []solidEntryMeta) []byte {
	var buf bytes.Buffer
	buf.Grow(16 + len(packFile) + len(blocks)*12 + len(entries)*46)
	buf.WriteString(slix3Magic)
	var hdr [10]byte
	binary.LittleEndian.PutUint32(hdr[0:4], uint32(len(blocks)))
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(len(entries)))
	binary.LittleEndian.PutUint16(hdr[8:10], uint16(len(packFile)))
	buf.Write(hdr[:])
	buf.WriteString(packFile)
	for _, b := range blocks {
		var bm [12]byte
		binary.LittleEndian.PutUint32(bm[0:4], b.Offset)
		binary.LittleEndian.PutUint32(bm[4:8], b.CompLen)
		binary.LittleEndian.PutUint32(bm[8:12], b.RawLen)
		buf.Write(bm[:])
	}
	for _, e := range entries {
		buf.Write(e.Hash[:])
		var em [14]byte
		binary.LittleEndian.PutUint16(em[0:2], e.BlockIdx)
		binary.LittleEndian.PutUint32(em[2:6], e.InnerOff)
		binary.LittleEndian.PutUint32(em[6:10], e.DataLen)
		binary.LittleEndian.PutUint32(em[10:14], e.BaseIdx)
		buf.Write(em[:])
	}
	return buf.Bytes()
}

func decodeSolidIndexV3(raw []byte) (packFile string, blocks []solidBlockMeta, entries []solidEntryMeta, ok bool) {
	if !bytes.HasPrefix(raw, []byte(slix3Magic)) || len(raw) < 16 {
		return "", nil, nil, false
	}
	nb := int(binary.LittleEndian.Uint32(raw[6:10]))
	ne := int(binary.LittleEndian.Uint32(raw[10:14]))
	nl := int(binary.LittleEndian.Uint16(raw[14:16]))
	pos := 16
	if pos+nl > len(raw) {
		return "", nil, nil, false
	}
	packFile = string(raw[pos : pos+nl])
	pos += nl
	if pos+nb*12+ne*46 > len(raw) {
		return "", nil, nil, false
	}
	blocks = make([]solidBlockMeta, nb)
	for i := range nb {
		blocks[i] = solidBlockMeta{
			Offset:  binary.LittleEndian.Uint32(raw[pos : pos+4]),
			CompLen: binary.LittleEndian.Uint32(raw[pos+4 : pos+8]),
			RawLen:  binary.LittleEndian.Uint32(raw[pos+8 : pos+12]),
		}
		pos += 12
	}
	entries = make([]solidEntryMeta, ne)
	for i := range ne {
		copy(entries[i].Hash[:], raw[pos:pos+32])
		pos += 32
		entries[i].BlockIdx = binary.LittleEndian.Uint16(raw[pos : pos+2])
		entries[i].InnerOff = binary.LittleEndian.Uint32(raw[pos+2 : pos+6])
		entries[i].DataLen = binary.LittleEndian.Uint32(raw[pos+6 : pos+10])
		entries[i].BaseIdx = binary.LittleEndian.Uint32(raw[pos+10 : pos+14])
		pos += 14
	}
	return packFile, blocks, entries, true
}

func zlibBestBytes(raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw, err := zlib.NewWriterLevel(&buf, zlib.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := zw.Write(raw); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func zlibDecodeBytes(enc []byte, limit int64) ([]byte, error) {
	zr, err := zlib.NewReader(bytes.NewReader(enc))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	return io.ReadAll(io.LimitReader(zr, limit+1))
}

func readSolidEntryRecursive(pf *os.File, blocks []solidBlockMeta, entries []solidEntryMeta, blockCache map[uint16][]byte, idx int, depth int) ([]byte, error) {
	if depth > 16 || idx < 0 || idx >= len(entries) {
		return nil, fail(7, "invalid solid pack delta reference")
	}
	ent := entries[idx]
	if int(ent.BlockIdx) >= len(blocks) {
		return nil, fail(7, "corrupt solid block index")
	}
	blockRaw, cached := blockCache[ent.BlockIdx]
	if !cached {
		bm := blocks[ent.BlockIdx]
		enc := make([]byte, bm.CompLen)
		if _, err := pf.ReadAt(enc, int64(bm.Offset)); err != nil {
			return nil, err
		}
		var err error
		blockRaw, err = zlibDecodeBytes(enc, int64(bm.RawLen)+1024)
		if err != nil {
			return nil, err
		}
		blockCache[ent.BlockIdx] = blockRaw
	}
	end := int(ent.InnerOff) + int(ent.DataLen)
	if end > len(blockRaw) {
		return nil, fail(7, "corrupt solid blob slice")
	}
	sliceData := blockRaw[ent.InnerOff:end]
	if ent.BaseIdx == solidNoBase {
		out := make([]byte, len(sliceData))
		copy(out, sliceData)
		return out, nil
	}
	baseRaw, err := readSolidEntryRecursive(pf, blocks, entries, blockCache, int(ent.BaseIdx), depth+1)
	if err != nil {
		return nil, err
	}
	return decodeDeltaV2(baseRaw, sliceData)
}

func vcsReadSolidPackBlob(dir string, rawIdx []byte, targetHash string) ([]byte, bool, error) {
	packFile, blocks, entries, ok := decodeSolidIndexV3(rawIdx)
	if !ok {
		return nil, false, nil
	}
	wantBytes, err := hex.DecodeString(targetHash)
	if err != nil || len(wantBytes) != 32 {
		return nil, false, nil
	}
	var want [32]byte
	copy(want[:], wantBytes)
	idx := sort.Search(len(entries), func(i int) bool {
		return bytes.Compare(entries[i].Hash[:], want[:]) >= 0
	})
	if idx >= len(entries) || entries[idx].Hash != want {
		return nil, false, nil
	}
	pf, err := os.Open(filepath.Join(dir, packFile))
	if err != nil {
		return nil, false, err
	}
	defer pf.Close()
	out, err := readSolidEntryRecursive(pf, blocks, entries, map[uint16][]byte{}, idx, 0)
	if err != nil {
		return nil, false, err
	}
	sum := sha256.Sum256(out)
	if sum != want {
		return nil, false, fail(7, "corrupt solid packed blob %s", targetHash)
	}
	return out, true, nil
}

// vcsPackObjectsSolid builds a delta + solid-block SLPK3/SLIX3 packfile grouped by extension.
func vcsPackObjectsSolid(root string, verify, prune, force bool) (map[string]any, error) {
	snaps, err := vcsListSnapshots(root, "", "", 0)
	if err != nil {
		return nil, err
	}
	hashExt := map[string]string{}
	for _, s := range snaps {
		for rel, h := range s.Tree {
			if _, seen := hashExt[h]; !seen {
				hashExt[h] = strings.ToLower(filepath.Ext(rel))
			}
		}
	}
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
	if len(hashExt) == 0 {
		return map[string]any{"blobs": 0, "blocks": 0, "deltas": 0, "raw_bytes": 0, "pack_bytes": 0, "skipped": false}, nil
	}
	type blobItem struct {
		h     string
		hb    [32]byte
		ext   string
		raw   []byte
		index map[uint64]int
	}
	var items []blobItem
	var looseBytes, rawTotal int64
	for h, ext := range hashExt {
		hbBytes, err := hex.DecodeString(h)
		if err != nil || len(hbBytes) != 32 {
			continue
		}
		if st, serr := os.Stat(filepath.Join(vcsDir(root), "objects", h[:2], h[2:])); serr == nil {
			looseBytes += st.Size()
		}
		raw, err := vcsReadBlob(root, h)
		if err != nil {
			continue
		}
		var hb [32]byte
		copy(hb[:], hbBytes)
		items = append(items, blobItem{h: h, hb: hb, ext: ext, raw: raw})
		rawTotal += int64(len(raw))
	}
	// Group by extension, largest-first so delta bases are always chosen from larger files.
	sort.Slice(items, func(i, j int) bool {
		if items[i].ext != items[j].ext {
			return items[i].ext < items[j].ext
		}
		return len(items[i].raw) > len(items[j].raw)
	})

	if err := os.MkdirAll(vcsPacksDir(root), 0700); err != nil {
		return nil, err
	}
	var packBuf bytes.Buffer
	packBuf.WriteString(slpk3Magic)
	var blocks []solidBlockMeta
	type stagedEntry struct {
		meta     solidEntryMeta
		baseHash [32]byte
		hasBase  bool
	}
	staged := make([]stagedEntry, 0, len(items))
	var curBlock bytes.Buffer
	var curExt string
	flushBlock := func() error {
		if curBlock.Len() == 0 {
			return nil
		}
		enc, err := zlibBestBytes(curBlock.Bytes())
		if err != nil {
			return err
		}
		blocks = append(blocks, solidBlockMeta{
			Offset:  uint32(packBuf.Len()),
			CompLen: uint32(len(enc)),
			RawLen:  uint32(curBlock.Len()),
		})
		packBuf.Write(enc)
		curBlock.Reset()
		return nil
	}

	const deltaWindow = 10
	bases := make([]*blobItem, 0, deltaWindow)
	deltas := 0
	for i := range items {
		it := &items[i]
		if curExt != it.ext {
			bases = bases[:0]
		}
		payload := it.raw
		var baseHash [32]byte
		hasBase := false
		if len(it.raw) >= 64 {
			bestLen := (len(it.raw) * 3) / 4 // require >=25% raw reduction before using delta
			var bestDelta []byte
			var bestBase *blobItem
			for _, b := range bases {
				if len(b.raw) < 64 || len(b.raw) > len(it.raw)*10 {
					continue
				}
				if b.index == nil {
					b.index = buildChunkIndex(b.raw)
				}
				d := encodeDeltaV2WithIndex(b.raw, it.raw, b.index)
				if len(d) < bestLen {
					bestLen = len(d)
					bestDelta = d
					bestBase = b
				}
			}
			if bestBase != nil {
				payload = bestDelta
				baseHash = bestBase.hb
				hasBase = true
				deltas++
			}
		}
		if curBlock.Len() > 0 && (curBlock.Len()+len(payload) > solidBlockMaxBytes || (curExt != it.ext && curBlock.Len() >= 512<<10)) {
			if err := flushBlock(); err != nil {
				return nil, err
			}
		}
		curExt = it.ext
		staged = append(staged, stagedEntry{
			meta: solidEntryMeta{
				Hash:     it.hb,
				BlockIdx: uint16(len(blocks)),
				InnerOff: uint32(curBlock.Len()),
				DataLen:  uint32(len(payload)),
				BaseIdx:  solidNoBase,
			},
			baseHash: baseHash,
			hasBase:  hasBase,
		})
		curBlock.Write(payload)
		if !hasBase && len(it.raw) >= 64 {
			if len(bases) >= deltaWindow {
				bases = bases[1:]
			}
			bases = append(bases, it)
		}
		if curBlock.Len() > solidBlockMaxBytes {
			if err := flushBlock(); err != nil {
				return nil, err
			}
		}
	}
	if err := flushBlock(); err != nil {
		return nil, err
	}
	// Sort entries by hash and resolve BaseIdx positions after sorting.
	slices.SortFunc(staged, func(a, b stagedEntry) int {
		return bytes.Compare(a.meta.Hash[:], b.meta.Hash[:])
	})
	posByHash := make(map[[32]byte]uint32, len(staged))
	for i := range staged {
		posByHash[staged[i].meta.Hash] = uint32(i)
	}
	entries := make([]solidEntryMeta, len(staged))
	for i := range staged {
		m := staged[i].meta
		if staged[i].hasBase {
			if bIdx, ok := posByHash[staged[i].baseHash]; ok {
				m.BaseIdx = bIdx
			}
		}
		entries[i] = m
	}

	idSum := sha256.Sum256(packBuf.Bytes())
	packID := hex.EncodeToString(idSum[:16])
	packFile := "pack-" + packID + ".slpk"
	idxBytes := encodeSolidIndexV3(packFile, blocks, entries)
	totalPack := int64(packBuf.Len() + len(idxBytes))
	if !force && looseBytes > 0 && totalPack >= looseBytes {
		return map[string]any{
			"blobs":       len(entries),
			"blocks":      len(blocks),
			"deltas":      deltas,
			"pruned":      0,
			"skipped":     true,
			"reason":      "loose objects are already smaller than solid pack+index",
			"loose_bytes": looseBytes,
			"raw_bytes":   rawTotal,
			"pack_bytes":  totalPack,
			"ratio":       fmt.Sprintf("%.2fx", float64(max(int64(1), rawTotal))/float64(max(int64(1), totalPack))),
		}, nil
	}
	if err := vcsWriteAtomic(filepath.Join(vcsPacksDir(root), packFile), packBuf.Bytes(), 0600); err != nil {
		return nil, err
	}
	if err := vcsWriteAtomic(filepath.Join(vcsPacksDir(root), "pack-"+packID+".idx"), idxBytes, 0600); err != nil {
		return nil, err
	}
	if verify || prune {
		for i := range items {
			if _, found, err := vcsReadPackBlob(root, items[i].h); err != nil || !found {
				return nil, fail(7, "solid pack verify failed for blob %s: %v", items[i].h, err)
			}
		}
	}
	pruned := 0
	if prune {
		for i := range items {
			loose := filepath.Join(vcsDir(root), "objects", items[i].h[:2], items[i].h[2:])
			if os.Remove(loose) == nil {
				pruned++
			}
		}
	}
	return map[string]any{
		"pack_id":     packID,
		"pack_file":   packFile,
		"version":     3,
		"index_fmt":   "SLIX3",
		"blobs":       len(entries),
		"blocks":      len(blocks),
		"deltas":      deltas,
		"pruned":      pruned,
		"skipped":     false,
		"loose_bytes": looseBytes,
		"raw_bytes":   rawTotal,
		"pack_bytes":  totalPack,
		"ratio":       fmt.Sprintf("%.2fx", float64(max(int64(1), rawTotal))/float64(max(int64(1), totalPack))),
		"verified":    verify || prune,
	}, nil
}
