package siltpm

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// findFastVCSRoot walks up from cwd for a linked .siltpm/vcs checkout without
// opening SQLite or initializing Cobra.
func findFastVCSRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, ".siltpm", "project.json")); err == nil {
			if st, err := os.Stat(filepath.Join(dir, ".siltpm", "vcs")); err == nil && st.IsDir() {
				return dir
			}
			return ""
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func (a *App) fastErr(err error) int {
	code := 2
	var p problem
	if errors.As(err, &p) {
		code = p.Code
	}
	if a.machine {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"schema": 1, "ok": false, "error": map[string]any{"code": code, "message": err.Error()}})
	} else {
		fmt.Fprintln(os.Stderr, "siltpm:", err)
	}
	return code
}

// vcsRunFsck verifies every snapshot, parent link, tag, and blob SHA-256 in parallel.
func vcsRunFsck(root string) (map[string]any, error) {
	snaps, err := vcsListSnapshots(root, "", "", 0)
	if err != nil {
		return nil, err
	}
	tags, err := loadTags(root)
	if err != nil {
		return nil, err
	}
	var problems []string
	seenSnaps := map[string]bool{}
	for _, s := range snaps {
		seenSnaps[s.ID] = true
	}
	type blobRef struct {
		hash string
		rel  string
	}
	sparse := vcsLoadSparse(root)
	seenBlobs := map[string]bool{}
	var blobs []blobRef
	for _, s := range snaps {
		// Cryptographically verify Merkle tree and full commit hash on v1 snapshots.
		if s.TreeHash != "" {
			if gotTree := vcsComputeTreeHash(s.Tree, s.Modes); gotTree != s.TreeHash {
				problems = append(problems, fmt.Sprintf("snapshot %s tampered tree_hash (want %s got %s)", shortSnapID(s.ID), s.TreeHash[:min(12, len(s.TreeHash))], gotTree[:12]))
			}
			if gotCommit := vcsComputeCommitHash(s); gotCommit != s.ID {
				problems = append(problems, fmt.Sprintf("snapshot %s tampered commit metadata (computed %s)", shortSnapID(s.ID), gotCommit[:12]))
			}
		}
		for _, parent := range s.allParents() {
			if vcsIsShallow(root, s.ID) {
				continue
			}
			if !seenSnaps[parent] {
				if _, err := vcsLoadSnapshot(root, parent); err != nil {
					problems = append(problems, fmt.Sprintf("snapshot %s missing parent %s", s.ID, parent))
				}
			}
		}
		for rel, h := range s.Tree {
			if len(sparse) > 0 && !vcsMatchesSparse(rel, sparse) {
				continue
			}
			if seenBlobs[h] {
				continue
			}
			seenBlobs[h] = true
			blobs = append(blobs, blobRef{hash: h, rel: rel})
		}
	}
	for name, tg := range tags {
		if !seenSnaps[tg.Snapshot] {
			problems = append(problems, fmt.Sprintf("tag %s points to missing snapshot %s", name, tg.Snapshot))
		}
	}
	if len(blobs) > 0 {
		workers := 1
		if len(blobs) >= 8 {
			workers = min(runtime.GOMAXPROCS(0), 4)
		}
		jobs := make(chan blobRef, len(blobs))
		for _, br := range blobs {
			jobs <- br
		}
		close(jobs)
		var mu sync.Mutex
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for br := range jobs {
					data, err := vcsReadBlob(root, br.hash)
					if err != nil {
						mu.Lock()
						problems = append(problems, fmt.Sprintf("missing/unreadable blob %s (%s)", br.hash[:min(12, len(br.hash))], br.rel))
						mu.Unlock()
						continue
					}
					sum := sha256.Sum256(data)
					actual := hex.EncodeToString(sum[:])
					if actual != br.hash {
						mu.Lock()
						problems = append(problems, fmt.Sprintf("corrupt blob %s (%s): got %s", br.hash[:12], br.rel, actual[:12]))
						mu.Unlock()
					}
				}
			}()
		}
		wg.Wait()
	}
	report := map[string]any{
		"ok":            len(problems) == 0,
		"snapshots":     len(snaps),
		"tags":          len(tags),
		"blobs_checked": len(blobs),
		"problems":      problems,
	}
	if len(problems) > 0 {
		return report, fail(7, "VCS integrity check failed (%d issue(s)):\n%s", len(problems), strings.Join(problems, "\n"))
	}
	return report, nil
}

// tryVCSFastPath executes hot local VCS commands (status, save, log, branch
// list, fsck) directly against .siltpm/vcs/ without opening SQLite or Cobra.
func (a *App) tryVCSFastPath(args []string) (int, bool) {
	// Bail out on global selector flags or help flags.
	var filtered []string
	for _, arg := range args {
		if arg == "-p" || arg == "--project" || strings.HasPrefix(arg, "--project=") ||
			arg == "-h" || arg == "--help" || arg == "--task" || strings.HasPrefix(arg, "--task=") {
			return 0, false
		}
		if arg == "--json" {
			continue
		}
		filtered = append(filtered, arg)
	}
	if len(filtered) < 2 || filtered[0] != "snap" {
		return 0, false
	}
	root := findFastVCSRoot()
	if root == "" {
		return 0, false
	}
	sub := filtered[1]
	rest := filtered[2:]

	switch sub {
	case "status":
		short := false
		if len(rest) == 1 && (rest[0] == "-s" || rest[0] == "--short") {
			short = true
		} else if len(rest) != 0 {
			return 0, false
		}
		branch, err := vcsHead(root)
		if err != nil {
			return a.fastErr(err), true
		}
		tip := vcsBranchTip(root, branch)
		baseTree := map[string]string{}
		var baseModes map[string]uint32
		var preloaded *vcsSnapshot
		if tip != "" {
			s, err := vcsLoadSnapshot(root, tip)
			if err != nil {
				return a.fastErr(err), true
			}
			baseTree = s.Tree
			baseModes = s.Modes
			preloaded = &s
		}
		curTree, curModes, err := vcsScanTreeWithBase(root, false, preloaded)
		if err != nil {
			return a.fastErr(err), true
		}
		d := vcsCompareModes(baseTree, curTree, baseModes, curModes)
		d.From = tip
		d.To = "working-tree"
		if short {
			var lines []string
			for _, f := range d.Added {
				lines = append(lines, "A "+f)
			}
			for _, f := range d.Modified {
				lines = append(lines, "M "+f)
			}
			for _, f := range d.Deleted {
				lines = append(lines, "D "+f)
			}
			_ = a.out(d, "%s", strings.Join(lines, "\n"))
			return 0, true
		}
		tipLabel := shortSnapID(tip)
		if tipLabel == "" {
			tipLabel = "(no snapshots yet)"
		}
		lines := []string{fmt.Sprintf("Branch: %s  ·  Tip: %s", branch, tipLabel)}
		for _, f := range d.Added {
			lines = append(lines, "  + "+f)
		}
		for _, f := range d.Modified {
			lines = append(lines, "  ~ "+f)
		}
		for _, f := range d.Deleted {
			lines = append(lines, "  - "+f)
		}
		if len(d.Added)+len(d.Modified)+len(d.Deleted) == 0 {
			lines = append(lines, "  clean (matches tip)")
		}
		_ = a.out(d, "%s", strings.Join(lines, "\n"))
		return 0, true

	case "save":
		msg := "snapshot"
		agent := "human"
		for i := 0; i < len(rest); i++ {
			switch {
			case rest[i] == "--agent" && i+1 < len(rest):
				agent = rest[i+1]
				i++
			case strings.HasPrefix(rest[i], "--agent="):
				agent = strings.TrimPrefix(rest[i], "--agent=")
			case strings.HasPrefix(rest[i], "-"):
				return 0, false
			case msg == "snapshot":
				msg = rest[i]
			default:
				return 0, false
			}
		}
		var snap vcsSnapshot
		err := vcsWithLock(root, func() error {
			return saveWithMerge(root, "", agent, msg, &snap)
		})
		if err != nil {
			return a.fastErr(err), true
		}
		_ = a.out(snap, "%s  [%s]  %d files  %s", shortSnapID(snap.ID), snap.Branch, len(snap.Tree), snap.Message)
		return 0, true

	case "log":
		limit := 25
		showAll := false
		for i := 0; i < len(rest); i++ {
			switch {
			case rest[i] == "--all":
				showAll = true
			case rest[i] == "--limit" && i+1 < len(rest):
				n, err := strconv.Atoi(rest[i+1])
				if err != nil {
					return 0, false
				}
				limit = n
				i++
			case strings.HasPrefix(rest[i], "--limit="):
				n, err := strconv.Atoi(strings.TrimPrefix(rest[i], "--limit="))
				if err != nil {
					return 0, false
				}
				limit = n
			default:
				return 0, false
			}
		}
		var (
			list []vcsSnapshot
			err  error
		)
		if showAll {
			list, err = vcsListSnapshots(root, "", "", limit)
		} else {
			br, berr := vcsHead(root)
			if berr != nil {
				return a.fastErr(berr), true
			}
			list, err = vcsListAncestry(root, br, "", limit)
		}
		if err != nil {
			return a.fastErr(err), true
		}
		if len(list) == 0 {
			_ = a.out([]vcsSnapshot{}, "No snapshots yet. Run: siltpm snap save \"message\"")
			return 0, true
		}
		var lines []string
		for _, s := range list {
			meta := s.Branch
			if len(s.allParents()) > 1 {
				meta += " · merge"
			}
			if s.Task != "" {
				meta += " · " + s.Task
			}
			if s.Agent != "" {
				meta += " · " + s.Agent
			}
			lines = append(lines, fmt.Sprintf("%s  [%s]  %d files  %s", shortSnapID(s.ID), meta, len(s.Tree), s.Message))
		}
		_ = a.out(list, "%s", strings.Join(lines, "\n"))
		return 0, true

	case "fsck":
		if len(rest) != 0 {
			return 0, false
		}
		rep, err := vcsRunFsck(root)
		if err != nil {
			return a.fastErr(err), true
		}
		_ = a.out(rep, "VCS fsck OK · %d snapshots · %d blobs verified", rep["snapshots"], rep["blobs_checked"])
		return 0, true

	case "branch":
		if len(rest) != 0 {
			return 0, false
		}
		cur, _ := vcsHead(root)
		branches, err := vcsListBranches(root)
		if err != nil {
			return a.fastErr(err), true
		}
		if len(branches) == 0 {
			branches = []string{cur}
		}
		var lines []string
		for _, br := range branches {
			mark := "  "
			if br == cur {
				mark = "* "
			}
			tip := shortSnapID(vcsBranchTip(root, br))
			if tip == "" {
				tip = "(empty)"
			}
			lines = append(lines, fmt.Sprintf("%s%-20s %s", mark, br, tip))
		}
		_ = a.out(map[string]any{"current": cur, "branches": branches}, "%s", strings.Join(lines, "\n"))
		return 0, true

	case "diff":
		if len(rest) > 2 {
			return 0, false
		}
		for _, arg := range rest {
			if strings.HasPrefix(arg, "-") {
				return 0, false
			}
		}
		d, err := vcsResolvePatch(root, rest)
		if err != nil {
			return a.fastErr(err), true
		}
		if d.Patch == "" {
			_ = a.out(d, "No differences")
		} else {
			_ = a.out(d, "%s", strings.TrimRight(d.Patch, "\n"))
		}
		return 0, true
	}
	return 0, false
}
