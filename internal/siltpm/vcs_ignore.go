package siltpm

import (
	"bytes"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

type ignoreRule struct {
	baseDir  string // slash-separated dir where this ignore file lives ("" = root)
	pattern  string
	negated  bool
	dirOnly  bool
	anchored bool
}

type vcsIgnore struct {
	rules []ignoreRule
}

func (ig *vcsIgnore) loadFile(dirRel, file string) {
	if info, err := os.Lstat(file); err != nil || !info.Mode().IsRegular() {
		return
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return
	}
	for _, raw := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		r := ignoreRule{baseDir: dirRel}
		if strings.HasPrefix(line, "!") {
			r.negated = true
			line = strings.TrimPrefix(line, "!")
		}
		if strings.HasSuffix(line, "/") {
			r.dirOnly = true
			line = strings.TrimSuffix(line, "/")
		}
		if strings.HasPrefix(line, "/") {
			r.anchored = true
			line = strings.TrimPrefix(line, "/")
		} else if strings.Contains(line, "/") {
			r.anchored = true
		}
		line = strings.TrimPrefix(line, "**/")
		if line == "" {
			continue
		}
		r.pattern = line
		ig.rules = append(ig.rules, r)
	}
}

func (ig *vcsIgnore) loadDir(root, dirRel string) {
	dirAbs := root
	if dirRel != "" {
		dirAbs = filepath.Join(root, filepath.FromSlash(dirRel))
	}
	for _, name := range []string{".gitignore", ".siltpmignore"} {
		ig.loadFile(dirRel, filepath.Join(dirAbs, name))
	}
}

func loadVCSIgnore(root string) vcsIgnore {
	var ig vcsIgnore
	ig.loadDir(root, "")
	return ig
}

func (ig vcsIgnore) match(slashPath string, isDir bool) bool {
	ignored := false
	for _, r := range ig.rules {
		rel := slashPath
		if r.baseDir != "" {
			prefix := r.baseDir + "/"
			if !strings.HasPrefix(slashPath, prefix) {
				continue
			}
			rel = strings.TrimPrefix(slashPath, prefix)
		}
		base := path.Base(rel)
		if r.dirOnly && !isDir {
			if !strings.Contains(rel, "/") {
				continue
			}
			dirMatch := false
			parts := strings.Split(rel, "/")
			for i := 0; i < len(parts)-1; i++ {
				sub := strings.Join(parts[:i+1], "/")
				if matchPattern(r, sub, parts[i]) {
					dirMatch = true
					break
				}
			}
			if !dirMatch {
				continue
			}
			ignored = !r.negated
			continue
		}
		if matchPattern(r, rel, base) {
			ignored = !r.negated
		}
	}
	return ignored
}

func matchPattern(r ignoreRule, slashPath, base string) bool {
	if r.anchored {
		ok, _ := path.Match(r.pattern, slashPath)
		return ok
	}
	ok, _ := path.Match(r.pattern, base)
	return ok
}

func isBinary(data []byte) bool {
	return !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0
}

func splitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	s := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

type diffOp struct {
	kind byte // ' ', '-', '+'
	text string
}

// computeLCSDiff builds an exact edit script using Longest Common Subsequence.
// For huge inputs (n*m > 2,000,000) it falls back to a bounded prefix/suffix diff.
func computeLCSDiff(a, b []string) []diffOp {
	// Trim common prefix and suffix to keep DP matrix tiny on typical edits.
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	am := a[prefix : len(a)-suffix]
	bm := b[prefix : len(b)-suffix]

	var ops []diffOp
	for i := range prefix {
		ops = append(ops, diffOp{' ', a[i]})
	}
	n, m := len(am), len(bm)
	if n == 0 {
		for _, s := range bm {
			ops = append(ops, diffOp{'+', s})
		}
	} else if m == 0 {
		for _, s := range am {
			ops = append(ops, diffOp{'-', s})
		}
	} else if n*m > 2_000_000 {
		for _, s := range am {
			ops = append(ops, diffOp{'-', s})
		}
		for _, s := range bm {
			ops = append(ops, diffOp{'+', s})
		}
	} else {
		// Contiguous flat int32 DP table: 1 allocation and half the RAM of [][]int.
		stride := m + 1
		dp := make([]int32, (n+1)*stride)
		for i := n - 1; i >= 0; i-- {
			row := i * stride
			nextRow := row + stride
			ai := am[i]
			for j := m - 1; j >= 0; j-- {
				if ai == bm[j] {
					dp[row+j] = dp[nextRow+j+1] + 1
				} else if dp[nextRow+j] >= dp[row+j+1] {
					dp[row+j] = dp[nextRow+j]
				} else {
					dp[row+j] = dp[row+j+1]
				}
			}
		}
		i, j := 0, 0
		for i < n && j < m {
			if am[i] == bm[j] {
				ops = append(ops, diffOp{' ', am[i]})
				i++
				j++
			} else if dp[(i+1)*stride+j] >= dp[i*stride+j+1] {
				ops = append(ops, diffOp{'-', am[i]})
				i++
			} else {
				ops = append(ops, diffOp{'+', bm[j]})
				j++
			}
		}
		for ; i < n; i++ {
			ops = append(ops, diffOp{'-', am[i]})
		}
		for ; j < m; j++ {
			ops = append(ops, diffOp{'+', bm[j]})
		}
	}
	for i := len(a) - suffix; i < len(a); i++ {
		ops = append(ops, diffOp{' ', a[i]})
	}
	return ops
}

// vcsUnifiedDiff renders a standard git-compatible unified diff for one file.
func vcsUnifiedDiff(relPath string, before, after []byte, gitHeader bool) string {
	return vcsFileDiff(relPath, before, after, gitHeader, before != nil, after != nil, 0, 0)
}

func vcsFileDiff(relPath string, before, after []byte, gitHeader, existed, exists bool, oldMode, newMode uint32) string {
	mode := func(m uint32) string {
		if m == gitLink || m == gitSymlink {
			return fmt.Sprintf("%06o", m)
		}
		if m&0111 != 0 {
			return "100755"
		}
		return "100644"
	}
	if existed == exists && mode(oldMode) == mode(newMode) && bytes.Equal(before, after) {
		return ""
	}
	var out strings.Builder
	if gitHeader {
		fmt.Fprintf(&out, "diff --git a/%s b/%s\n", relPath, relPath)
	}
	switch {
	case !existed:
		fmt.Fprintf(&out, "new file mode %s\n", mode(newMode))
	case !exists:
		fmt.Fprintf(&out, "deleted file mode %s\n", mode(oldMode))
	case mode(oldMode) != mode(newMode):
		fmt.Fprintf(&out, "old mode %s\nnew mode %s\n", mode(oldMode), mode(newMode))
	}
	if bytes.Equal(before, after) {
		return out.String()
	}
	if isBinary(before) || isBinary(after) {
		fmt.Fprintf(&out, "index %s..%s\nGIT binary patch\n", gitBlobID(before, existed), gitBlobID(after, exists))
		gitLiteral(&out, after)
		gitLiteral(&out, before)
		return out.String()
	}
	lines := func(data []byte) []string {
		parts := strings.SplitAfter(string(data), "\n")
		if parts[len(parts)-1] == "" {
			parts = parts[:len(parts)-1]
		}
		return parts
	}
	a, b := lines(before), lines(after)
	if !existed {
		fmt.Fprintf(&out, "--- /dev/null\n+++ b/%s\n", relPath)
	} else if !exists {
		fmt.Fprintf(&out, "--- a/%s\n+++ /dev/null\n", relPath)
	} else {
		fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", relPath, relPath)
	}

	ops := computeLCSDiff(a, b)
	const ctx = 3
	// Group change indices into overlapping context hunks.
	type hunkRange struct{ start, end int }
	var hunks []hunkRange
	for i, op := range ops {
		if op.kind == ' ' {
			continue
		}
		s := max(0, i-ctx)
		e := min(len(ops), i+ctx+1)
		if len(hunks) > 0 && s <= hunks[len(hunks)-1].end {
			hunks[len(hunks)-1].end = e
		} else {
			hunks = append(hunks, hunkRange{s, e})
		}
	}
	// Precompute 1-based line numbers before each op.
	oldLine := make([]int, len(ops)+1)
	newLine := make([]int, len(ops)+1)
	ol, nl := 1, 1
	for i, op := range ops {
		oldLine[i] = ol
		newLine[i] = nl
		if op.kind != '+' {
			ol++
		}
		if op.kind != '-' {
			nl++
		}
	}
	for _, h := range hunks {
		oc, nc := 0, 0
		for _, op := range ops[h.start:h.end] {
			if op.kind != '+' {
				oc++
			}
			if op.kind != '-' {
				nc++
			}
		}
		osStart := oldLine[h.start]
		nsStart := newLine[h.start]
		if oc == 0 {
			osStart = max(0, osStart-1)
		}
		if nc == 0 {
			nsStart = max(0, nsStart-1)
		}
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", osStart, oc, nsStart, nc)
		for _, op := range ops[h.start:h.end] {
			fmt.Fprintf(&out, "%c%s", op.kind, op.text)
			if !strings.HasSuffix(op.text, "\n") {
				out.WriteString("\n\\ No newline at end of file\n")
			}
		}
	}
	return out.String()
}

type vcsEdit struct {
	start, end int
	lines      []string
}

// merge3Text performs a conservative line-level 3-way merge.
// Returns merged bytes and true if any conflict markers were inserted.
func merge3Text(base, ours, theirs []byte, oursLabel, theirsLabel string) ([]byte, bool) {
	if bytes.Equal(ours, theirs) || bytes.Equal(theirs, base) {
		return ours, false
	}
	if bytes.Equal(ours, base) {
		return theirs, false
	}
	if isBinary(base) || isBinary(ours) || isBinary(theirs) {
		return ours, true
	}
	bLines := splitLines(base)
	oOps := computeLCSDiff(bLines, splitLines(ours))
	tOps := computeLCSDiff(bLines, splitLines(theirs))

	// Collect replacements anchored by base line intervals [start, end).
	extract := func(ops []diffOp) []vcsEdit {
		var edits []vcsEdit
		bi := 0
		for i := 0; i < len(ops); {
			if ops[i].kind == ' ' {
				bi++
				i++
				continue
			}
			start := bi
			var repl []string
			for i < len(ops) && ops[i].kind != ' ' {
				if ops[i].kind == '-' {
					bi++
				} else {
					repl = append(repl, ops[i].text)
				}
				i++
			}
			edits = append(edits, vcsEdit{start, bi, repl})
		}
		return edits
	}
	oe := extract(oOps)
	te := extract(tOps)

	var out []string
	conflict := false
	bi, oi, ti := 0, 0, 0
	for oi < len(oe) || ti < len(te) {
		var nextO, nextT *vcsEdit
		if oi < len(oe) {
			nextO = &oe[oi]
		}
		if ti < len(te) {
			nextT = &te[ti]
		}
		if nextO != nil && (nextT == nil || nextO.end < nextT.start || (nextO.end == nextT.start && nextO.start < nextT.start)) {
			out = append(out, bLines[bi:nextO.start]...)
			out = append(out, nextO.lines...)
			bi = nextO.end
			oi++
			continue
		}
		if nextT != nil && (nextO == nil || nextT.end < nextO.start || (nextT.end == nextO.start && nextT.start < nextO.start)) {
			out = append(out, bLines[bi:nextT.start]...)
			out = append(out, nextT.lines...)
			bi = nextT.end
			ti++
			continue
		}
		// Overlapping edit region: check if identical.
		out = append(out, bLines[bi:min(nextO.start, nextT.start)]...)
		spanStart := min(nextO.start, nextT.start)
		spanEnd := max(nextO.end, nextT.end)
		oBlock := applySpan(bLines, spanStart, spanEnd, *nextO)
		tBlock := applySpan(bLines, spanStart, spanEnd, *nextT)
		if strings.Join(oBlock, "\n") == strings.Join(tBlock, "\n") {
			out = append(out, oBlock...)
		} else {
			conflict = true
			out = append(out, "<<<<<<< "+oursLabel)
			out = append(out, oBlock...)
			out = append(out, "=======")
			out = append(out, tBlock...)
			out = append(out, ">>>>>>> "+theirsLabel)
		}
		bi = spanEnd
		oi++
		ti++
	}
	out = append(out, bLines[bi:]...)
	if len(out) == 0 {
		return nil, conflict
	}
	return []byte(strings.Join(out, "\n") + "\n"), conflict
}

func applySpan(base []string, start, end int, e vcsEdit) []string {
	var res []string
	res = append(res, base[start:e.start]...)
	res = append(res, e.lines...)
	res = append(res, base[e.end:end]...)
	return res
}
