package siltpm

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type patchHunk struct {
	oldStart int
	oldCount int
	newStart int
	newCount int
	lines    []patchLine
}

type patchLine struct {
	kind      byte // ' ', '+', '-'
	text      string
	noNewline bool
}

type filePatch struct {
	oldPath  string
	newPath  string
	isNew    bool
	isDelete bool
	oldMode  uint32
	newMode  uint32
	hunks    []patchHunk
}

type stagedPatchOp struct {
	rel     string
	delete  bool
	content []byte
	mode    uint32
}

func stripPatchPrefix(p string) string {
	p = strings.TrimSpace(p)
	if p == "/dev/null" {
		return ""
	}
	if strings.HasPrefix(p, "a/") || strings.HasPrefix(p, "b/") {
		return p[2:]
	}
	return p
}

func parsePatchMode(line string) uint32 {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return 0
	}
	m := fields[len(fields)-1]
	if strings.HasSuffix(m, "755") {
		return 0755
	}
	if strings.HasSuffix(m, "644") {
		return 0644
	}
	return 0
}

func parseHunkHeader(line string) (oldStart, oldCount, newStart, newCount int, err error) {
	if !strings.HasPrefix(line, "@@ ") {
		return 0, 0, 0, 0, fmt.Errorf("invalid hunk header %q", line)
	}
	end := strings.Index(line[3:], " @@")
	if end < 0 {
		return 0, 0, 0, 0, fmt.Errorf("unterminated hunk header %q", line)
	}
	parts := strings.Fields(line[3 : 3+end])
	if len(parts) < 2 || !strings.HasPrefix(parts[0], "-") || !strings.HasPrefix(parts[1], "+") {
		return 0, 0, 0, 0, fmt.Errorf("invalid hunk range %q", line)
	}
	parseRange := func(s string) (int, int, error) {
		startStr, countStr, hasCount := strings.Cut(s, ",")
		start, err := strconv.Atoi(startStr)
		if err != nil || start < 0 {
			return 0, 0, fmt.Errorf("invalid line number %q", s)
		}
		if !hasCount {
			return start, 1, nil
		}
		count, err := strconv.Atoi(countStr)
		if err != nil || count < 0 {
			return 0, 0, fmt.Errorf("invalid line count %q", s)
		}
		return start, count, nil
	}
	oldStart, oldCount, err = parseRange(parts[0][1:])
	if err != nil {
		return
	}
	newStart, newCount, err = parseRange(parts[1][1:])
	return
}

// parseUnifiedPatch parses Silt `snap patch`, `snap format-patch`, and standard
// unified Git text diffs. Rejects binary patches loudly with exit code 2.
func parseUnifiedPatch(raw string) ([]filePatch, error) {
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	var patches []filePatch
	var cur *filePatch
	flush := func() {
		if cur != nil && (cur.oldPath != "" || cur.newPath != "") {
			patches = append(patches, *cur)
		}
		cur = nil
	}

	i := 0
	for i < len(lines) {
		line := lines[i]
		if strings.HasPrefix(line, "GIT binary patch") || strings.HasPrefix(line, "Binary file changed:") || strings.HasPrefix(line, "Binary files ") {
			return nil, fail(2, "binary patch is not supported by pure-Go apply (pass --git-apply)")
		}
		if strings.HasPrefix(line, "diff --git ") {
			flush()
			fields := strings.Fields(line)
			if len(fields) >= 4 {
				cur = &filePatch{
					oldPath: stripPatchPrefix(fields[2]),
					newPath: stripPatchPrefix(fields[3]),
				}
			} else {
				cur = &filePatch{}
			}
			i++
			continue
		}
		if cur != nil && strings.HasPrefix(line, "new file mode ") {
			cur.isNew = true
			cur.newMode = parsePatchMode(line)
			i++
			continue
		}
		if cur != nil && strings.HasPrefix(line, "deleted file mode ") {
			cur.isDelete = true
			cur.oldMode = parsePatchMode(line)
			i++
			continue
		}
		if cur != nil && strings.HasPrefix(line, "old mode ") {
			cur.oldMode = parsePatchMode(line)
			i++
			continue
		}
		if cur != nil && strings.HasPrefix(line, "new mode ") {
			cur.newMode = parsePatchMode(line)
			i++
			continue
		}
		if strings.HasPrefix(line, "--- ") {
			// Support bare unified diffs without a `diff --git` line.
			if cur == nil || len(cur.hunks) > 0 {
				flush()
				cur = &filePatch{}
			}
			p := stripPatchPrefix(strings.TrimPrefix(line, "--- "))
			if p == "" {
				cur.isNew = true
			} else {
				cur.oldPath = p
			}
			i++
			if i < len(lines) && strings.HasPrefix(lines[i], "+++ ") {
				p2 := stripPatchPrefix(strings.TrimPrefix(lines[i], "+++ "))
				if p2 == "" {
					cur.isDelete = true
				} else {
					cur.newPath = p2
				}
				i++
			}
			continue
		}
		if cur != nil && strings.HasPrefix(line, "@@ ") {
			os_, oc, ns, nc, err := parseHunkHeader(line)
			if err != nil {
				return nil, fail(2, "%v", err)
			}
			h := patchHunk{oldStart: os_, oldCount: oc, newStart: ns, newCount: nc}
			i++
			oldSeen, newSeen := 0, 0
			for i < len(lines) && (oldSeen < oc || newSeen < nc) {
				hl := lines[i]
				if hl == `\ No newline at end of file` {
					if len(h.lines) > 0 {
						h.lines[len(h.lines)-1].noNewline = true
					}
					i++
					continue
				}
				if len(hl) == 0 {
					// Blank context line missing leading space at end of some editors/patches.
					hl = " "
				}
				kind := hl[0]
				if kind != ' ' && kind != '+' && kind != '-' {
					return nil, fail(2, "unexpected hunk line %q", hl)
				}
				h.lines = append(h.lines, patchLine{kind: kind, text: hl[1:]})
				if kind != '+' {
					oldSeen++
				}
				if kind != '-' {
					newSeen++
				}
				i++
			}
			// Consume trailing `\ No newline at end of file` marker immediately after hunk.
			if i < len(lines) && lines[i] == `\ No newline at end of file` {
				if len(h.lines) > 0 {
					h.lines[len(h.lines)-1].noNewline = true
				}
				i++
			}
			cur.hunks = append(cur.hunks, h)
			continue
		}
		i++
	}
	flush()
	if len(patches) == 0 {
		return nil, fail(2, "no applicable hunks found in patch")
	}
	return patches, nil
}

func splitFileLines(data []byte) ([]string, bool) {
	if len(data) == 0 {
		return nil, false
	}
	s := strings.ReplaceAll(string(data), "\r\n", "\n")
	trailingNL := strings.HasSuffix(s, "\n")
	if trailingNL {
		s = s[:len(s)-1]
	}
	return strings.Split(s, "\n"), trailingNL
}

func matchHunkAt(src []string, pos int, h patchHunk) bool {
	if pos < 0 || pos > len(src) {
		return false
	}
	idx := pos
	for _, pl := range h.lines {
		if pl.kind == '+' {
			continue
		}
		if idx >= len(src) || src[idx] != pl.text {
			return false
		}
		idx++
	}
	return true
}

func applyHunksToBytes(rel string, orig []byte, hunks []patchHunk) ([]byte, error) {
	src, trailingNL := splitFileLines(orig)
	out := make([]string, 0, len(src))
	cursor := 0
	lastNewNoNL := false
	hasAddOrCtx := false
	for _, h := range hunks {
		want := max(0, h.oldStart-1)
		if h.oldStart == 0 {
			want = 0
		}
		pos := -1
		if want >= cursor && matchHunkAt(src, want, h) {
			pos = want
		} else {
			for cand := cursor; cand <= len(src); cand++ {
				if matchHunkAt(src, cand, h) {
					pos = cand
					break
				}
			}
		}
		if pos < 0 {
			return nil, fail(4, "patch hunk failed at %s (line %d context mismatch)", rel, h.oldStart)
		}
		out = append(out, src[cursor:pos]...)
		for _, pl := range h.lines {
			switch pl.kind {
			case ' ':
				out = append(out, pl.text)
				pos++
				lastNewNoNL = pl.noNewline
				hasAddOrCtx = true
			case '-':
				pos++
			case '+':
				out = append(out, pl.text)
				lastNewNoNL = pl.noNewline
				hasAddOrCtx = true
			}
		}
		cursor = pos
	}
	out = append(out, src[cursor:]...)
	if len(out) == 0 {
		return nil, nil
	}
	joined := strings.Join(out, "\n")
	// Preserve trailing newline unless the final hunk line explicitly removed it.
	if cursor < len(src) {
		if trailingNL {
			joined += "\n"
		}
	} else if hasAddOrCtx {
		if !lastNewNoNL {
			joined += "\n"
		}
	} else if trailingNL {
		joined += "\n"
	}
	return []byte(joined), nil
}

// applyUnifiedPatchPure applies a unified diff transactionally: all paths,
// modes, and hunk contexts are verified in memory before touching disk.
func applyUnifiedPatchPure(root string, raw []byte) ([]string, error) {
	patches, err := parseUnifiedPatch(string(raw))
	if err != nil {
		return nil, err
	}
	ops := make([]stagedPatchOp, 0, len(patches))
	changed := make([]string, 0, len(patches))
	for _, fp := range patches {
		rel := fp.newPath
		if rel == "" {
			rel = fp.oldPath
		}
		rel = filepath.ToSlash(filepath.Clean(rel))
		if err := vcsCheckPath(root, rel); err != nil {
			return nil, err
		}
		full := filepath.Join(root, filepath.FromSlash(rel))
		info, lerr := os.Lstat(full)
		exists := lerr == nil
		if lerr != nil && !os.IsNotExist(lerr) {
			return nil, lerr
		}
		if exists && info.Mode()&os.ModeSymlink != 0 {
			return nil, fail(4, "refusing to patch symlink %s", rel)
		}

		if fp.isNew {
			if exists {
				return nil, fail(4, "cannot create %s: file already exists", rel)
			}
			var content []byte
			if len(fp.hunks) > 0 {
				content, err = applyHunksToBytes(rel, nil, fp.hunks)
				if err != nil {
					return nil, err
				}
			}
			mode := fp.newMode
			if mode == 0 {
				mode = 0644
			}
			ops = append(ops, stagedPatchOp{rel: rel, content: content, mode: mode})
			changed = append(changed, rel)
			continue
		}

		if !exists {
			return nil, fail(4, "cannot patch %s: file does not exist", rel)
		}
		orig, rerr := os.ReadFile(full)
		if rerr != nil {
			return nil, rerr
		}
		if fp.isDelete {
			if len(fp.hunks) > 0 {
				if _, err := applyHunksToBytes(rel, orig, fp.hunks); err != nil {
					return nil, err
				}
			}
			ops = append(ops, stagedPatchOp{rel: rel, delete: true})
			changed = append(changed, rel)
			continue
		}

		next := orig
		if len(fp.hunks) > 0 {
			next, err = applyHunksToBytes(rel, orig, fp.hunks)
			if err != nil {
				return nil, err
			}
		}
		mode := fp.newMode
		if mode == 0 {
			mode = uint32(info.Mode().Perm())
			if mode == 0 {
				mode = 0644
			}
		}
		ops = append(ops, stagedPatchOp{rel: rel, content: next, mode: mode})
		changed = append(changed, rel)
	}

	// Commit staged operations atomically.
	for _, op := range ops {
		full := filepath.Join(root, filepath.FromSlash(op.rel))
		if op.delete {
			if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
				return nil, err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			return nil, err
		}
		perm := os.FileMode(op.mode)
		if perm == 0 {
			perm = 0644
		}
		if err := vcsWriteAtomic(full, op.content, perm); err != nil {
			return nil, err
		}
	}
	return changed, nil
}
