package siltpm

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// vcsComputeTreeHash computes a canonical, order-independent 64-hex SHA-256
// Merkle digest over every tracked path, blob hash, and POSIX mode bit.
func vcsComputeTreeHash(tree map[string]string, modes map[string]uint32) string {
	paths := make([]string, 0, len(tree))
	for rel := range tree {
		paths = append(paths, rel)
	}
	slices.Sort(paths)
	h := sha256.New()
	for _, rel := range paths {
		mode := uint32(0o644)
		if m := modes[rel]; m != 0 {
			mode = m
		}
		_, _ = fmt.Fprintf(h, "%o\t%s\t%s\n", mode, tree[rel], rel)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// vcsComputeCommitHash computes a canonical 64-hex SHA-256 commit digest over
// the snapshot's immutable metadata and Merkle tree hash (Git SHA-256 style).
func vcsComputeCommitHash(s vcsSnapshot) string {
	h := sha256.New()
	writeField := func(key, val string) {
		_, _ = fmt.Fprintf(h, "%s %d:%s\n", key, len(val), val)
	}
	writeField("v", "1")
	writeField("tree", s.TreeHash)
	for _, p := range s.allParents() {
		writeField("parent", p)
	}
	writeField("task", s.Task)
	writeField("agent", s.Agent)
	writeField("at", s.At)
	writeField("message", s.Message)
	return hex.EncodeToString(h.Sum(nil))
}

// shortSnapID formats a snapshot ID for concise human display (like git --oneline)
// while keeping full 64-hex SHA-256 digests in JSON, refs, and storage.
func shortSnapID(id string) string {
	if len(id) == 64 {
		return id[:12]
	}
	return id
}

func isHexPrefix(s string) bool {
	if len(s) < 7 || len(s) >= 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// vcsResolveHexPrefix resolves a unique >=7-char lowercase hex prefix to its
// full 64-hex snapshot ID, returning exit 4 if ambiguous.
func vcsResolveHexPrefix(root, prefix string) (string, error) {
	if !isHexPrefix(prefix) {
		return "", nil
	}
	dir := filepath.Join(vcsDir(root), "snapshots")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", nil
	}
	target := prefix
	var matches []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if strings.HasPrefix(id, target) {
			matches = append(matches, id)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		slices.Sort(matches)
		return "", fail(4, "ambiguous snapshot prefix %q matches %d snapshots (%s...)", prefix, len(matches), shortSnapID(matches[0]))
	}
	_ = strconv.Itoa
	return "", nil
}
