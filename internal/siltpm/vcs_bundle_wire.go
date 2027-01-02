package siltpm

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
)

const (
	// VCSBlobBundleMagic frames batched object transfers between siltpm and siltpmd.
	VCSBlobBundleMagic   = "SLBLDL01"
	VCSBlobBundleMIME    = "application/vnd.silt.blob-bundle"
	VCSMaxBatchHashes    = 500
	VCSMaxBundleBytes    = 64 << 20 // 64 MiB per bundle request/response
	VCSMaxSingleBlobWire = 16 << 20 // 16 MiB per individual compressed blob on wire
)

// VCSBundleEntry is a single content-addressed blob in an SLBLDL01 stream.
type VCSBundleEntry struct {
	Hash string
	Body []byte
}

// EncodeVCSBlobBundle packs entries into the SLBLDL01 length-prefixed wire format.
func EncodeVCSBlobBundle(entries []VCSBundleEntry) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(VCSBlobBundleMagic)
	var hdr [68]byte
	for _, e := range entries {
		if len(e.Hash) != 64 {
			return nil, fmt.Errorf("invalid blob hash length %d", len(e.Hash))
		}
		if _, err := hex.DecodeString(e.Hash); err != nil {
			return nil, fmt.Errorf("invalid blob hash %q", e.Hash)
		}
		if len(e.Body) > VCSMaxSingleBlobWire {
			return nil, fmt.Errorf("blob %s exceeds %d MiB wire limit", e.Hash[:12], VCSMaxSingleBlobWire>>20)
		}
		if buf.Len()+68+len(e.Body) > VCSMaxBundleBytes {
			return nil, fmt.Errorf("blob bundle exceeds %d MiB limit", VCSMaxBundleBytes>>20)
		}
		copy(hdr[:64], e.Hash)
		binary.BigEndian.PutUint32(hdr[64:68], uint32(len(e.Body)))
		buf.Write(hdr[:])
		buf.Write(e.Body)
	}
	return buf.Bytes(), nil
}

// DecodeVCSBlobBundle parses and bounds-checks an SLBLDL01 wire stream.
func DecodeVCSBlobBundle(r io.Reader, maxTotal int64) ([]VCSBundleEntry, error) {
	if maxTotal <= 0 || maxTotal > VCSMaxBundleBytes {
		maxTotal = VCSMaxBundleBytes
	}
	var magic [8]byte
	if _, err := io.ReadFull(r, magic[:]); err != nil {
		return nil, fmt.Errorf("short blob bundle header: %w", err)
	}
	if string(magic[:]) != VCSBlobBundleMagic {
		return nil, fmt.Errorf("invalid blob bundle magic")
	}
	var out []VCSBundleEntry
	var total int64 = 8
	var hdr [68]byte
	for {
		n, err := io.ReadFull(r, hdr[:])
		if err == io.EOF && n == 0 {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("truncated blob bundle entry header: %w", err)
		}
		hash := string(hdr[:64])
		if _, err := hex.DecodeString(hash); err != nil {
			return nil, fmt.Errorf("invalid blob bundle hash")
		}
		size := int64(binary.BigEndian.Uint32(hdr[64:68]))
		if size < 0 || size > VCSMaxSingleBlobWire {
			return nil, fmt.Errorf("invalid blob bundle entry size %d", size)
		}
		total += 68 + size
		if total > maxTotal {
			return nil, fmt.Errorf("blob bundle exceeds %d MiB limit", maxTotal>>20)
		}
		body := make([]byte, size)
		if _, err := io.ReadFull(r, body); err != nil {
			return nil, fmt.Errorf("truncated blob bundle payload for %s: %w", hash[:12], err)
		}
		out = append(out, VCSBundleEntry{Hash: hash, Body: body})
	}
}
