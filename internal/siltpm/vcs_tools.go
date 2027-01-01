package siltpm

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func (a *App) vcsToolsCommands(grp *cobra.Command) {
	// 1. snap show [REF] — git-show equivalent with Merkle ID, tree_hash, metadata & diff/stat.
	showCmd := a.projectCommand(grp, "show [REF]", "Show full snapshot metadata, Merkle tree hash, and diff vs parent", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		ref := ""
		if len(args) == 1 {
			ref = args[0]
		} else {
			br, err := vcsHead(p.Root)
			if err != nil {
				return err
			}
			ref = vcsBranchTip(p.Root, br)
			if ref == "" {
				return fail(3, "lane %q has no snapshots yet", br)
			}
		}
		snap, err := vcsLoadSnapshot(p.Root, ref)
		if err != nil {
			return err
		}
		var parentTree map[string]string
		var parentModes map[string]uint32
		parents := snap.allParents()
		if len(parents) > 0 {
			if ps, perr := vcsLoadSnapshot(p.Root, parents[0]); perr == nil {
				parentTree = ps.Tree
				parentModes = ps.Modes
			}
		}
		withPatch, _ := c.Flags().GetBool("patch")
		var d vcsDiffResult
		if withPatch {
			d, err = vcsBuildPatch(p.Root, parentTree, snap.Tree, parentModes, snap.Modes)
			if err != nil {
				return err
			}
		} else {
			d = vcsCompareModes(parentTree, snap.Tree, parentModes, snap.Modes)
		}
		res := map[string]any{
			"id":        snap.ID,
			"tree_hash": snap.TreeHash,
			"branch":    snap.Branch,
			"parents":   parents,
			"task":      snap.Task,
			"agent":     snap.Agent,
			"at":        snap.At,
			"message":   snap.Message,
			"files":     len(snap.Tree),
			"added":     d.Added,
			"modified":  d.Modified,
			"deleted":   d.Deleted,
		}
		if withPatch {
			res["patch"] = d.Patch
		}
		var lines []string
		lines = append(lines, fmt.Sprintf("snapshot %s", snap.ID))
		if snap.TreeHash != "" {
			lines = append(lines, fmt.Sprintf("tree     %s", snap.TreeHash))
		}
		if len(parents) > 0 {
			lines = append(lines, fmt.Sprintf("parents  %s", strings.Join(parents, " ")))
		}
		meta := fmt.Sprintf("branch   %s", snap.Branch)
		if snap.Agent != "" {
			meta += "  ·  agent " + snap.Agent
		}
		if snap.Task != "" {
			meta += "  ·  task " + snap.Task
		}
		lines = append(lines, meta)
		lines = append(lines, fmt.Sprintf("date     %s", snap.At))
		lines = append(lines, "")
		lines = append(lines, "    "+snap.Message)
		lines = append(lines, "")
		for _, f := range d.Added {
			lines = append(lines, "  A  "+f)
		}
		for _, f := range d.Modified {
			lines = append(lines, "  M  "+f)
		}
		for _, f := range d.Deleted {
			lines = append(lines, "  D  "+f)
		}
		if withPatch && d.Patch != "" {
			lines = append(lines, "", strings.TrimRight(d.Patch, "\n"))
		}
		return a.out(res, "%s", strings.Join(lines, "\n"))
	})
	showCmd.Flags().Bool("patch", false, "Include full unified diff patch against parent")

	// 2. snap undo [--hard] — instant safe undo of the latest snapshot on the current lane.
	undoCmd := a.projectCommand(grp, "undo", "Undo the latest snapshot on the current lane (soft keeps working edits; --hard restores tree)", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		hard, _ := c.Flags().GetBool("hard")
		var prevID, undoneID, lane string
		err := vcsWithLock(p.Root, func() error {
			if err := noPendingMerge(p.Root); err != nil {
				return err
			}
			var err error
			lane, err = vcsHead(p.Root)
			if err != nil {
				return err
			}
			tipID := vcsBranchTip(p.Root, lane)
			if tipID == "" {
				return fail(3, "lane %q has no snapshots to undo", lane)
			}
			tip, err := vcsLoadSnapshot(p.Root, tipID)
			if err != nil {
				return err
			}
			parents := tip.allParents()
			if len(parents) == 0 {
				return fail(4, "cannot undo root snapshot %s", shortSnapID(tipID))
			}
			prevID = parents[0]
			undoneID = tipID
			if hard {
				prevSnap, err := vcsLoadSnapshot(p.Root, prevID)
				if err != nil {
					return err
				}
				if err := checkout(p.Root, vcsFilterTreeSparse(prevSnap.Tree, vcsLoadSparse(p.Root)), prevSnap.Modes, func() error {
					return vcsSetBranchTip(p.Root, lane, prevID)
				}); err != nil {
					return err
				}
			} else {
				if err := vcsSetBranchTip(p.Root, lane, prevID); err != nil {
					return err
				}
			}
			vcsAppendOp(p.Root, vcsOp{Action: "undo", Branch: lane, SnapID: prevID, Details: fmt.Sprintf("undone=%s hard=%t", undoneID, hard)})
			return nil
		})
		if err != nil {
			return err
		}
		mode := "soft"
		if hard {
			mode = "hard"
		}
		res := map[string]any{"branch": lane, "undone": undoneID, "tip": prevID, "mode": mode}
		return a.out(res, "Undid %s (%s) -> %s [%s]", shortSnapID(undoneID), mode, shortSnapID(prevID), lane)
	})
	undoCmd.Flags().Bool("hard", false, "Also restore working tree files to the parent snapshot")

	// 3. snap archive [REF] --out FILE — reproducible .zip or .tar.gz export (like git archive).
	archCmd := a.projectCommand(grp, "archive [REF]", "Export a snapshot, tag, or lane to a clean .zip or .tar.gz archive", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		outFile, _ := c.Flags().GetString("out")
		if outFile == "" {
			return fail(2, "supply --out FILE (.zip or .tar.gz)")
		}
		ref := ""
		if len(args) == 1 {
			ref = args[0]
		} else {
			br, err := vcsHead(p.Root)
			if err != nil {
				return err
			}
			ref = vcsBranchTip(p.Root, br)
			if ref == "" {
				return fail(3, "lane %q has no snapshots yet", br)
			}
		}
		snap, err := vcsLoadSnapshot(p.Root, ref)
		if err != nil {
			return err
		}
		lower := strings.ToLower(outFile)
		var mode string
		switch {
		case strings.HasSuffix(lower, ".zip"):
			mode = "zip"
		case strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz"):
			mode = "tar.gz"
		default:
			return fail(2, "archive --out must end in .zip, .tar.gz, or .tgz")
		}
		if err := writeSnapshotArchive(p.Root, snap, outFile, mode); err != nil {
			return err
		}
		res := map[string]any{"snapshot": snap.ID, "out": outFile, "format": mode, "files": len(snap.Tree)}
		return a.out(res, "Archived %s -> %s (%d files)", shortSnapID(snap.ID), outFile, len(snap.Tree))
	})
	archCmd.Flags().String("out", "", "Output archive path (.zip, .tar.gz, or .tgz)")

	// 4. snap grep PATTERN [REF] — search any historical snapshot without checking it out.
	grepCmd := a.projectCommand(grp, "grep PATTERN [REF]", "Search text across a snapshot, tag, or lane without modifying working files", cobra.RangeArgs(1, 2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		pattern := args[0]
		ignoreCase, _ := c.Flags().GetBool("ignore-case")
		if ignoreCase {
			pattern = "(?i)" + pattern
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return fail(2, "invalid regex: %v", err)
		}
		ref := ""
		if len(args) == 2 {
			ref = args[1]
		} else {
			br, err := vcsHead(p.Root)
			if err != nil {
				return err
			}
			ref = vcsBranchTip(p.Root, br)
			if ref == "" {
				return fail(3, "lane %q has no snapshots yet", br)
			}
		}
		snap, err := vcsLoadSnapshot(p.Root, ref)
		if err != nil {
			return err
		}
		type grepHit struct {
			Snapshot string `json:"snapshot"`
			Path     string `json:"path"`
			Line     int    `json:"line"`
			Text     string `json:"text"`
		}
		paths := make([]string, 0, len(snap.Tree))
		for rel := range snap.Tree {
			paths = append(paths, rel)
		}
		slices.Sort(paths)
		hits := []grepHit{}
		for _, rel := range paths {
			if m := snap.Modes[rel]; m == gitLink || m == gitSymlink {
				continue
			}
			data, err := vcsReadBlob(p.Root, snap.Tree[rel])
			if err != nil || isBinary(data) {
				continue
			}
			for i, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
				if re.MatchString(line) {
					hits = append(hits, grepHit{Snapshot: snap.ID, Path: rel, Line: i + 1, Text: line})
				}
			}
		}
		var lines []string
		for _, h := range hits {
			lines = append(lines, fmt.Sprintf("%s:%d: %s", h.Path, h.Line, h.Text))
		}
		return a.out(hits, "%s", strings.Join(lines, "\n"))
	})
	grepCmd.Flags().BoolP("ignore-case", "i", false, "Case-insensitive regex search")
}

func writeSnapshotArchive(root string, snap vcsSnapshot, outFile, format string) error {
	if err := os.MkdirAll(filepath.Dir(outFile), 0755); err != nil {
		return err
	}
	paths := make([]string, 0, len(snap.Tree))
	for rel := range snap.Tree {
		paths = append(paths, rel)
	}
	slices.Sort(paths)
	modTime := time.Unix(0, 0).UTC()
	if t, err := time.Parse(time.RFC3339Nano, snap.At); err == nil {
		modTime = t.UTC()
	}

	tmp, err := os.CreateTemp(filepath.Dir(outFile), ".silt-arch-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		_ = tmp.Close()
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()

	if format == "zip" {
		zw := zip.NewWriter(tmp)
		for _, rel := range paths {
			if snap.Modes[rel] == gitLink {
				continue
			}
			data, err := vcsReadBlob(root, snap.Tree[rel])
			if err != nil {
				return err
			}
			hdr := &zip.FileHeader{Name: rel, Method: zip.Deflate, Modified: modTime}
			perm := os.FileMode(0644)
			if m := snap.Modes[rel]; m != 0 {
				perm = os.FileMode(m & 0o777)
			}
			if snap.Modes[rel] == gitSymlink {
				hdr.SetMode(os.ModeSymlink | 0o777)
			} else {
				hdr.SetMode(perm)
			}
			w, err := zw.CreateHeader(hdr)
			if err != nil {
				return err
			}
			if _, err := w.Write(data); err != nil {
				return err
			}
		}
		if err := zw.Close(); err != nil {
			return err
		}
	} else {
		gw := gzip.NewWriter(tmp)
		tw := tar.NewWriter(gw)
		for _, rel := range paths {
			if snap.Modes[rel] == gitLink {
				continue
			}
			data, err := vcsReadBlob(root, snap.Tree[rel])
			if err != nil {
				return err
			}
			if snap.Modes[rel] == gitSymlink {
				hdr := &tar.Header{
					Name:     rel,
					Typeflag: tar.TypeSymlink,
					Linkname: string(bytes.TrimSpace(data)),
					Mode:     0o777,
					ModTime:  modTime,
				}
				if err := tw.WriteHeader(hdr); err != nil {
					return err
				}
				continue
			}
			mode := int64(0o644)
			if m := snap.Modes[rel]; m != 0 {
				mode = int64(m & 0o777)
			}
			hdr := &tar.Header{
				Name:    rel,
				Mode:    mode,
				Size:    int64(len(data)),
				ModTime: modTime,
			}
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			if _, err := tw.Write(data); err != nil {
				return err
			}
		}
		if err := tw.Close(); err != nil {
			return err
		}
		if err := gw.Close(); err != nil {
			return err
		}
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, outFile); err != nil {
		return err
	}
	ok = true
	return nil
}
