package siltpm

import (
	"bytes"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

// vcsGitBackendCommands provides jj-style colocated Git awareness: inspect Git
// alignment and import any Git commit tree (with POSIX modes) into .siltpm/vcs/.
func (a *App) vcsGitBackendCommands(grp *cobra.Command) {
	a.projectCommand(grp, "git-status", "Show colocated Git HEAD, branch, dirty state, and last Silt-Snapshot trailer", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		if _, err := exec.LookPath("git"); err != nil {
			return fail(6, "git CLI not found on PATH")
		}
		gitBranch, err := gitRead(p.Root, "rev-parse", "--abbrev-ref", "HEAD")
		if err != nil {
			return fail(3, "directory is not a colocated Git repository")
		}
		gitHead, _ := gitRead(p.Root, "rev-parse", "--short", "HEAD")
		dirtyRaw, err := gitRead(p.Root, "status", "--porcelain", "--", ".", ":(exclude).siltpm")
		if err != nil {
			return err
		}
		logMsg, err := gitRead(p.Root, "log", "-1", "--pretty=%(trailers:key=Silt-Snapshot,valueonly)")
		if err != nil {
			return err
		}
		trailer := ""
		for _, line := range strings.Split(logMsg, "\n") {
			if fields := strings.Fields(line); len(fields) > 0 {
				trailer = fields[0]
			}
		}
		siltBranch, _ := vcsHead(p.Root)
		siltTip := vcsBranchTip(p.Root, siltBranch)
		info := map[string]any{
			"colocated":          true,
			"git_branch":         gitBranch,
			"git_head":           gitHead,
			"git_dirty":          strings.TrimSpace(dirtyRaw) != "",
			"git_silt_snapshot":  trailer,
			"silt_lane":          siltBranch,
			"silt_tip":           siltTip,
			"synced_with_latest": trailer != "" && trailer == siltTip,
		}
		return a.out(info, "Git %s@%s (dirty=%v)  ·  Silt %s@%s  ·  last trailer=%s", gitBranch, gitHead, info["git_dirty"], siltBranch, siltTip, trailer)
	})

	fromGit := a.projectCommand(grp, "from-git [REF]", "Import a Git commit tree (including POSIX modes) directly into the current Silt lane", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fmt.Errorf("link a project directory first")
		}
		if _, err := exec.LookPath("git"); err != nil {
			return fail(6, "git CLI not found on PATH")
		}
		ref := "HEAD"
		if len(args) == 1 {
			ref = args[0]
		}
		if strings.HasPrefix(ref, "-") {
			return fail(2, "invalid git ref %q", ref)
		}
		fullSHA, err := gitRead(p.Root, "rev-parse", "--verify", ref+"^{commit}")
		if err != nil {
			return fail(3, "unknown git commit %q", ref)
		}
		subject, _ := gitRead(p.Root, "log", "-1", "--pretty=%s", fullSHA)
		lsCmd := exec.Command("git", "-C", p.Root, "ls-tree", "-r", "-z", fullSHA)
		lsOut, err := lsCmd.Output()
		if err != nil {
			return fail(2, "git ls-tree failed: %v", err)
		}
		taskID, _ := c.Flags().GetString("task")
		if taskID != "" {
			t := p.task(taskID)
			if t == nil {
				return fail(3, "unknown task %s", taskID)
			}
			taskID = t.ID
		}
		var result vcsSnapshot
		err = vcsWithLock(p.Root, func() error {
			branch, err := vcsHead(p.Root)
			if err != nil {
				return err
			}
			tree := map[string]string{}
			modes := map[string]uint32{}
			for _, rec := range bytes.Split(lsOut, []byte{0}) {
				if len(rec) == 0 {
					continue
				}
				meta, pathBytes, ok := bytes.Cut(rec, []byte{'\t'})
				if !ok {
					continue
				}
				fields := strings.Fields(string(meta))
				if len(fields) != 3 || (fields[1] != "blob" && fields[0] != "160000") {
					return fail(4, "unsupported Git entry at %q", pathBytes)
				}
				rel := string(pathBytes)
				if vcsShouldSkip(rel) {
					continue
				}
				var blob []byte
				if fields[0] == "160000" {
					blob = []byte(fields[2])
					modes[rel] = gitLink
				} else {
					showCmd := exec.Command("git", "-C", p.Root, "cat-file", "blob", fields[2])
					blob, err = showCmd.Output()
					if err != nil {
						return fmt.Errorf("git cat-file failed for %s: %w", rel, err)
					}
					if fields[0] == "120000" {
						modes[rel] = gitSymlink
					}
				}
				if len(blob) > vcsMaxFileSize {
					return fmt.Errorf("file %s exceeds %d byte limit", rel, vcsMaxFileSize)
				}
				h, err := vcsWriteBlob(p.Root, blob)
				if err != nil {
					return err
				}
				tree[rel] = h
				if parsed, perr := strconv.ParseUint(fields[0], 8, 32); perr == nil && (parsed&0o111) != 0 {
					modes[rel] = uint32(parsed & 0o777)
				}
			}
			var parents []string
			if tip := vcsBranchTip(p.Root, branch); tip != "" {
				parents = []string{tip}
			}
			msg := strings.TrimSpace(subject)
			if msg == "" {
				msg = "import from git " + fullSHA[:min(12, len(fullSHA))]
			}
			msg = fmt.Sprintf("%s (git:%s)", msg, fullSHA[:min(12, len(fullSHA))])
			snap, err := vcsSaveSnapshotObj(p.Root, branch, parents, taskID, "git-import", msg, tree, modes)
			if err != nil {
				return err
			}
			vcsAppendOp(p.Root, vcsOp{Action: "from-git", Branch: branch, SnapID: snap.ID, Details: "git=" + fullSHA[:min(12, len(fullSHA))]})
			result = snap
			return nil
		})
		if err != nil {
			return err
		}
		return a.out(result, "Imported Git %s -> %s  [%s]  %d files", fullSHA[:min(12, len(fullSHA))], result.ID, result.Branch, len(result.Tree))
	})
	fromGit.Flags().String("task", "", "Optional Silt task ID to link with the imported snapshot")
}
