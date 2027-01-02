package siltpm

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

type LaneChange struct {
	Path    string `json:"path"`
	Content string `json:"content,omitempty"`
	Delete  bool   `json:"delete,omitempty"`
}

type LaneProposal struct {
	Changes []LaneChange `json:"changes"`
}

func parseLaneProposal(raw string) (LaneProposal, error) {
	var prop LaneProposal
	text := strings.TrimSpace(raw)
	if strings.HasPrefix(text, "```") {
		if idx := strings.Index(text, "\n"); idx >= 0 {
			text = text[idx+1:]
		}
		if idx := strings.LastIndex(text, "```"); idx >= 0 {
			text = text[:idx]
		}
		text = strings.TrimSpace(text)
	}
	if err := json.Unmarshal([]byte(text), &prop); err != nil {
		return prop, fail(7, "agent returned invalid multi-file JSON proposal: %v", err)
	}
	if len(prop.Changes) == 0 || len(prop.Changes) > 16 {
		return prop, fail(7, "lane proposal must contain 1 to 16 file changes")
	}
	seen := map[string]bool{}
	for i := range prop.Changes {
		ch := &prop.Changes[i]
		clean := filepath.Clean(ch.Path)
		if ch.Path == "" || !filepath.IsLocal(clean) || strings.ContainsAny(ch.Path, ":\x00") {
			return prop, fail(7, "unsafe path %q in lane proposal", ch.Path)
		}
		slash := filepath.ToSlash(clean)
		for _, part := range strings.Split(slash, "/") {
			if strings.HasPrefix(part, ".") {
				return prop, fail(7, "hidden path %q rejected in lane proposal", ch.Path)
			}
		}
		if seen[slash] {
			return prop, fail(7, "duplicate path %q in lane proposal", ch.Path)
		}
		if len(ch.Content) > 128*1024 {
			return prop, fail(7, "proposed content for %q exceeds 128 KiB", ch.Path)
		}
		ch.Path = slash
		seen[slash] = true
	}
	return prop, nil
}

// vcsMergeLaneIntoCurrent performs a 3-way DAG merge of sourceLane into the
// current HEAD branch. Shared by `snap merge` and lane-based `siltpm approve`.
func vcsMergeLaneIntoCurrent(root, sourceLane, agent string) (vcsSnapshot, []string, error) {
	var mergeSnap vcsSnapshot
	var conflicts []string
	err := vcsWithLock(root, func() error {
		cur, err := vcsHead(root)
		if err != nil {
			return err
		}
		if sourceLane == cur {
			return fail(2, "cannot merge lane %q into itself", cur)
		}
		if err := noPendingMerge(root); err != nil {
			return err
		}
		rules, err := readAttributes(root)
		if err != nil {
			return err
		}
		theirs, err := vcsLoadSnapshot(root, sourceLane)
		if err != nil {
			return err
		}
		var ours vcsSnapshot
		if err = vcsCreateSnapshotLocked(root, cur, "", "auto", "auto-save before merge from "+sourceLane, &ours); err != nil {
			return err
		}
		lcaID, err := vcsFindLCA(root, ours.ID, theirs.ID)
		if err != nil {
			return err
		}
		baseTree := map[string]string{}
		baseModes := map[string]uint32{}
		if lcaID != "" {
			if base, err := vcsLoadSnapshot(root, lcaID); err == nil {
				baseTree = base.Tree
				baseModes = base.Modes
			}
		}
		allPaths := map[string]bool{}
		for _, tr := range []map[string]string{baseTree, ours.Tree, theirs.Tree} {
			for k := range tr {
				allPaths[k] = true
			}
		}
		paths := make([]string, 0, len(allPaths))
		for k := range allPaths {
			paths = append(paths, k)
		}
		slices.Sort(paths)
		mergedTree := map[string]string{}
		mergedModes := map[string]uint32{}
		pickMode := func(rel string, preferTheirs bool) {
			bm := baseModes[rel]
			om := ours.Modes[rel]
			tm := theirs.Modes[rel]
			var chosen uint32
			switch {
			case preferTheirs:
				chosen = tm
			case om == bm && tm != bm:
				chosen = tm
			default:
				chosen = om
			}
			if chosen != 0 {
				mergedModes[rel] = chosen
			}
		}
		for _, rel := range paths {
			bh, inB := baseTree[rel]
			oh, inO := ours.Tree[rel]
			th, inT := theirs.Tree[rel]
			if oh == th {
				if inO {
					mergedTree[rel] = oh
					pickMode(rel, false)
				}
				continue
			}
			if oh == bh && inO == inB {
				if inT {
					mergedTree[rel] = th
					pickMode(rel, true)
				}
				continue
			}
			if th == bh && inT == inB {
				if inO {
					mergedTree[rel] = oh
					pickMode(rel, false)
				}
				continue
			}
			if !inO || !inT {
				conflicts = append(conflicts, rel)
				if inO {
					mergedTree[rel] = oh
					pickMode(rel, false)
				} else if inT {
					mergedTree[rel] = th
					pickMode(rel, true)
				}
				continue
			}
			if ours.Modes[rel] >= gitSymlink || theirs.Modes[rel] >= gitSymlink || baseModes[rel] >= gitSymlink {
				return fail(4, "conflicting link or submodule at %s, reconcile manually", rel)
			}
			var bBytes []byte
			if inB {
				bBytes, err = vcsReadBlob(root, bh)
				if err != nil {
					return err
				}
			}
			oBytes, err := vcsReadBlob(root, oh)
			if err != nil {
				return err
			}
			tBytes, err := vcsReadBlob(root, th)
			if err != nil {
				return err
			}
			policy := rules.policy(rel)
			mergeMode := policy.Merge
			for _, attrTree := range []map[string]string{baseTree, ours.Tree, theirs.Tree} {
				if ah := attrTree[".siltpmattributes"]; ah != "" {
					if raw, rerr := vcsReadBlob(root, ah); rerr == nil {
						if tr, perr := parseAttributes(raw); perr == nil && tr.policy(rel).Merge == "manual" {
							mergeMode = "manual"
						}
					}
				}
			}
			if mergeMode == "manual" {
				return fail(4, "manual merge required at %s, reconcile the two versions before retrying", rel)
			}
			merged, hasConflict := merge3Text(bBytes, oBytes, tBytes, cur, sourceLane)
			merged = policy.normalize(merged)
			if hasConflict {
				conflicts = append(conflicts, rel)
			}
			mh, err := vcsWriteBlob(root, merged)
			if err != nil {
				return err
			}
			mergedTree[rel] = mh
			pickMode(rel, false)
		}
		if err = checkout(root, vcsFilterTreeSparse(mergedTree, vcsLoadSparse(root)), mergedModes, func() error {
			if len(conflicts) > 0 {
				return writePending(root, pendingMerge{cur, ours.ID, theirs.ID, conflicts})
			}
			var e error
			mergeSnap, e = vcsSaveSnapshotObj(root, cur, []string{ours.ID, theirs.ID}, "", agent, fmt.Sprintf("merge %s into %s", sourceLane, cur), mergedTree, mergedModes)
			return e
		}); err != nil {
			return err
		}
		if len(conflicts) > 0 {
			vcsAppendOp(root, vcsOp{Action: "merge-conflict", Branch: cur, SnapID: theirs.ID, Details: strings.Join(conflicts, ",")})
			return fail(4, "merge conflict in %d file(s): %s (resolve conflict markers and run siltpm snap save)", len(conflicts), strings.Join(conflicts, ", "))
		}
		vcsAppendOp(root, vcsOp{Action: "merge", Branch: cur, SnapID: mergeSnap.ID, Details: "merged " + sourceLane})
		return nil
	})
	return mergeSnap, conflicts, err
}

func (a *App) delegateLane(p *Project, t *Task, c *cobra.Command, provider adapter) error {
	if p.Root == "" {
		return fmt.Errorf("link a project directory before using --lane")
	}
	if p.State != "active" {
		return fail(4, "reopen the project before delegating")
	}
	agent, _ := c.Flags().GetString("agent")
	limit, _ := c.Flags().GetDuration("timeout")
	include, _ := c.Flags().GetBool("with-context")
	files, _ := c.Flags().GetStringSlice("files")
	if single, _ := c.Flags().GetString("file"); single != "" {
		files = append(files, single)
	}
	if limit <= 0 || limit > 30*time.Minute {
		return fmt.Errorf("use a timeout up to 30m")
	}
	// Collect bounded input file contents (up to 192 KiB total).
	inputs := map[string]string{}
	totalBytes := 0
	for _, f := range files {
		clean := filepath.Clean(f)
		data, err := source(p, clean)
		if err != nil {
			return err
		}
		totalBytes += len(data)
		if totalBytes > 192*1024 {
			return fmt.Errorf("selected lane input files exceed 192 KiB total")
		}
		inputs[filepath.ToSlash(clean)] = string(data)
	}
	// Capture baseline snapshot on active branch without disturbing working tree.
	var baseSnap vcsSnapshot
	if err := vcsWithLock(p.Root, func() error {
		return vcsCreateSnapshotLocked(p.Root, "", t.ID, "auto", "lane base for "+t.ID, &baseSnap)
	}); err != nil {
		return err
	}
	lane := "agent/" + t.ID
	if err := vcsSetBranchTip(p.Root, lane, baseSnap.ID); err != nil {
		return err
	}
	promptText, err := p.prompt(t, include)
	if err != nil {
		return err
	}
	instruction := fmt.Sprintf(`Propose multi-file edits for the task below.
Return ONLY valid JSON matching: {"changes":[{"path":"relative/file.ext","content":"full replacement text","delete":false}]}
Rules: relative non-hidden paths only; no markdown fences or prose.
Task: %s`, promptText)
	payload, _ := json.Marshal(inputs)

	r := &Run{ID: uuid.NewString(), Task: t.ID, Agent: agent, State: "running", Lane: lane, BaseSnap: baseSnap.ID, Started: time.Now()}
	newLease := !t.held()
	if err = p.reserveRun(t, r, limit); err != nil {
		return err
	}
	t.Run = r.ID
	t.Lease = nil
	t.State = r.State
	t.Reason = ""
	if err = a.save(p, "Delegated "+t.ID+" (lane "+lane+")", r); err != nil {
		if newLease && r.Proof != "" {
			_, _ = p.remoteLease(t, r.Proof, "release", 0)
		}
		return err
	}
	ctx, cancel := context.WithTimeout(c.Context(), limit)
	defer cancel()
	raw, runErr := provider.Propose(ctx, instruction, payload)
	if runErr != nil {
		_ = a.finishRun(p.ID, r, "", runErr)
		return runErr
	}
	prop, err := parseLaneProposal(raw)
	if err != nil {
		_ = a.finishRun(p.ID, r, "", err)
		return err
	}
	// Build the new snapshot tree on agent/T1 without modifying the working tree.
	newTree := map[string]string{}
	maps.Copy(newTree, baseSnap.Tree)
	newModes := map[string]uint32{}
	maps.Copy(newModes, baseSnap.Modes)
	for _, ch := range prop.Changes {
		if ch.Delete {
			delete(newTree, ch.Path)
			delete(newModes, ch.Path)
			continue
		}
		h, err := vcsWriteBlob(p.Root, []byte(ch.Content))
		if err != nil {
			_ = a.finishRun(p.ID, r, "", err)
			return err
		}
		newTree[ch.Path] = h
	}
	var laneSnap vcsSnapshot
	if err = vcsWithLock(p.Root, func() error {
		var serr error
		laneSnap, serr = vcsSaveSnapshotObj(p.Root, lane, []string{baseSnap.ID}, t.ID, agent, "agent lane proposal for "+t.ID, newTree, newModes)
		if serr == nil {
			vcsAppendOp(p.Root, vcsOp{Action: "lane-propose", Branch: lane, SnapID: laneSnap.ID, Details: fmt.Sprintf("%d file(s)", len(prop.Changes))})
		}
		return serr
	}); err != nil {
		_ = a.finishRun(p.ID, r, "", err)
		return err
	}
	diffRes, err := vcsBuildPatch(p.Root, baseSnap.Tree, newTree, baseSnap.Modes, laneSnap.Modes)
	if err != nil {
		_ = a.finishRun(p.ID, r, "", err)
		return err
	}
	if err = a.finishRun(p.ID, r, diffRes.Patch, nil); err != nil {
		return err
	}
	r.Proof = ""
	return a.out(r, "%s  review (lane %s, %d file(s)) · siltpm review %s", t.ID, lane, len(prop.Changes), t.ID)
}
