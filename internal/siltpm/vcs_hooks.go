package siltpm

import (
	"bytes"
	"compress/zlib"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// ── Opt-in Snapshot Hooks (.siltpm/hooks/) ──────────────────────────────────

func vcsHooksDir(root string) string { return filepath.Join(root, ".siltpm", "hooks") }

func vcsHooksEnabled(root string) bool {
	_, err := os.Stat(filepath.Join(vcsHooksDir(root), "enabled"))
	return err == nil
}

// vcsRunHook executes .siltpm/hooks/<name> only when hooks are explicitly enabled.
// Any non-zero exit aborts the caller (exit 7).
func vcsRunHook(root, name string) error {
	if !vcsHooksEnabled(root) {
		return nil
	}
	dir := vcsHooksDir(root)
	candidates := []string{name}
	if runtime.GOOS == "windows" {
		candidates = []string{name + ".ps1", name + ".cmd", name + ".bat", name}
	}
	var hookPath string
	for _, c := range candidates {
		p := filepath.Join(dir, c)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			hookPath = p
			break
		}
	}
	if hookPath == "" {
		return nil
	}
	var cmd *exec.Cmd
	switch strings.ToLower(filepath.Ext(hookPath)) {
	case ".ps1":
		cmd = exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", hookPath)
	case ".cmd", ".bat":
		cmd = exec.Command("cmd", "/c", hookPath)
	default:
		cmd = exec.Command(hookPath)
	}
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "SILTPM_HOOK="+name, "SILTPM_ROOT="+root)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fail(7, "hook %s failed: %s", name, strings.TrimSpace(string(out)))
	}
	return nil
}

// ── Commit-graph reachability cache ─────────────────────────────────────────

type commitGraphEntry struct {
	ID      string   `json:"id"`
	Parents []string `json:"parents,omitempty"`
	Height  int      `json:"height"`
}

func vcsCommitGraphPath(root string) string { return filepath.Join(vcsDir(root), "commit-graph.json") }

func vcsBuildCommitGraph(root string) (map[string]commitGraphEntry, error) {
	snaps, err := vcsListSnapshots(root, "", "", 0)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]vcsSnapshot, len(snaps))
	for _, s := range snaps {
		byID[s.ID] = s
	}
	graph := make(map[string]commitGraphEntry, len(snaps))
	var height func(id string) int
	visiting := map[string]bool{}
	height = func(id string) int {
		if e, ok := graph[id]; ok {
			return e.Height
		}
		if visiting[id] {
			return 0
		}
		s, ok := byID[id]
		if !ok {
			return 0
		}
		visiting[id] = true
		best := 0
		ps := s.allParents()
		for _, pid := range ps {
			if h := height(pid); h > best {
				best = h
			}
		}
		delete(visiting, id)
		graph[id] = commitGraphEntry{ID: s.ID, Parents: ps, Height: best + 1}
		return best + 1
	}
	for _, s := range snaps {
		height(s.ID)
	}
	return graph, nil
}

// ── Pure-Go direct .git loose object reader (zero git subprocess) ───────────

func readGitLooseObject(repoRoot, sha string) (objType string, body []byte, err error) {
	sha = strings.ToLower(strings.TrimSpace(sha))
	if len(sha) != 40 {
		return "", nil, fail(2, "expected 40-hex Git object SHA")
	}
	raw, err := os.ReadFile(filepath.Join(repoRoot, ".git", "objects", sha[:2], sha[2:]))
	if err != nil {
		return "", nil, fail(3, "loose Git object %s not found: %v", sha[:12], err)
	}
	zr, err := zlib.NewReader(bytes.NewReader(raw))
	if err != nil {
		return "", nil, fail(7, "corrupt zlib object %s: %v", sha[:12], err)
	}
	defer zr.Close()
	data, err := io.ReadAll(io.LimitReader(zr, vcsMaxFileSize+1024))
	if err != nil {
		return "", nil, err
	}
	nul := bytes.IndexByte(data, 0)
	if nul < 0 {
		return "", nil, fail(7, "malformed Git object header for %s", sha[:12])
	}
	header := string(data[:nul])
	sp := strings.IndexByte(header, ' ')
	if sp < 0 {
		return "", nil, fail(7, "malformed Git object header %q", header)
	}
	return header[:sp], data[nul+1:], nil
}

func (a *App) vcsHooksAndToolsCommands(grp *cobra.Command) {
	// 1. snap hooks init|list|enable|disable
	hGrp := &cobra.Command{Use: "hooks", Short: "Manage opt-in local lifecycle hooks (pre-save, post-save, pre-publish)"}
	grp.AddCommand(hGrp)
	a.projectCommand(hGrp, "init", "Create .siltpm/hooks directory (disabled by default)", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		if err := os.MkdirAll(vcsHooksDir(p.Root), 0700); err != nil {
			return err
		}
		return a.out(map[string]any{"dir": vcsHooksDir(p.Root), "enabled": vcsHooksEnabled(p.Root)}, "Hooks directory ready at %s (run `enable` to opt in)", vcsHooksDir(p.Root))
	})
	hEn := a.projectCommand(hGrp, "enable", "Explicitly enable executing scripts in .siltpm/hooks (requires --yes)", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to allow running local hook scripts in .siltpm/hooks")
		}
		if err := vcsWriteAtomic(filepath.Join(vcsHooksDir(p.Root), "enabled"), []byte("1\n"), 0600); err != nil {
			return err
		}
		return a.out(map[string]any{"enabled": true}, "Hooks enabled")
	})
	hEn.Flags().Bool("yes", false, "Confirm trusting hook scripts in this project")
	a.projectCommand(hGrp, "disable", "Disable local hook execution", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		_ = os.Remove(filepath.Join(vcsHooksDir(p.Root), "enabled"))
		return a.out(map[string]any{"enabled": false}, "Hooks disabled")
	})
	a.projectCommand(hGrp, "list", "List installed hook files and enabled status", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		ents, _ := os.ReadDir(vcsHooksDir(p.Root))
		var names []string
		for _, e := range ents {
			if !e.IsDir() && e.Name() != "enabled" {
				names = append(names, e.Name())
			}
		}
		slices.Sort(names)
		return a.out(map[string]any{"enabled": vcsHooksEnabled(p.Root), "hooks": names}, "hooks enabled=%t · %d script(s)", vcsHooksEnabled(p.Root), len(names))
	})

	// 2. snap commit-graph write|status
	cgGrp := &cobra.Command{Use: "commit-graph", Short: "Build or inspect the topological reachability cache"}
	grp.AddCommand(cgGrp)
	a.projectCommand(cgGrp, "write", "Compute and write .siltpm/vcs/commit-graph.json", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		graph, err := vcsBuildCommitGraph(p.Root)
		if err != nil {
			return err
		}
		b, err := json.Marshal(map[string]any{"generated": time.Now().UTC().Format(time.RFC3339), "nodes": graph})
		if err != nil {
			return err
		}
		if err := vcsWriteAtomic(vcsCommitGraphPath(p.Root), b, 0600); err != nil {
			return err
		}
		return a.out(map[string]any{"nodes": len(graph), "path": vcsCommitGraphPath(p.Root)}, "Wrote commit-graph with %d snapshot(s)", len(graph))
	})
	a.projectCommand(cgGrp, "status", "Inspect commit-graph cache size and generation time", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		b, err := os.ReadFile(vcsCommitGraphPath(p.Root))
		if err != nil {
			return a.out(map[string]any{"present": false}, "No commit-graph written yet")
		}
		var doc struct {
			Generated string                      `json:"generated"`
			Nodes     map[string]commitGraphEntry `json:"nodes"`
		}
		if err := json.Unmarshal(b, &doc); err != nil {
			return fail(7, "corrupt commit-graph: %v", err)
		}
		return a.out(map[string]any{"present": true, "generated": doc.Generated, "nodes": len(doc.Nodes)}, "commit-graph: %d snapshot(s) (generated %s)", len(doc.Nodes), doc.Generated)
	})

	// 3. snap watch — cross-platform workspace change watcher
	watchCmd := a.projectCommand(grp, "watch", "Watch workspace for file changes and report A/M/D events (optional --auto-save)", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		interval, _ := c.Flags().GetDuration("interval")
		autoSave, _ := c.Flags().GetBool("auto-save")
		if interval < 100*time.Millisecond {
			interval = 100 * time.Millisecond
		}
		prev, _, err := vcsScanTreeWithModes(p.Root, false)
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(c.Context(), os.Interrupt)
		defer stop()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		fmt.Fprintf(os.Stderr, "Watching %s every %s (Ctrl-C to stop)\n", p.Root, interval)
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
				cur, _, err := vcsScanTreeWithModes(p.Root, false)
				if err != nil {
					continue
				}
				d := vcsCompareTrees(prev, cur)
				if len(d.Added)+len(d.Modified)+len(d.Deleted) == 0 {
					continue
				}
				prev = cur
				ts := time.Now().Format("15:04:05")
				for _, f := range d.Added {
					fmt.Printf("[%s] A %s\n", ts, f)
				}
				for _, f := range d.Modified {
					fmt.Printf("[%s] M %s\n", ts, f)
				}
				for _, f := range d.Deleted {
					fmt.Printf("[%s] D %s\n", ts, f)
				}
				if autoSave {
					var s vcsSnapshot
					if err := vcsWithLock(p.Root, func() error {
						return vcsCreateSnapshotLocked(p.Root, "", "", "watch", fmt.Sprintf("auto-save (%d A, %d M, %d D)", len(d.Added), len(d.Modified), len(d.Deleted)), &s)
					}); err == nil {
						fmt.Printf("[%s] saved %s\n", ts, shortSnapID(s.ID))
					}
				}
			}
		}
	})
	watchCmd.Flags().Duration("interval", 500*time.Millisecond, "Poll interval (min 100ms)")
	watchCmd.Flags().Bool("auto-save", false, "Automatically create a snapshot on each change batch")

	// 4. snap git-object SHA — pure-Go loose .git/objects reader (no git subprocess)
	a.projectCommand(grp, "git-object SHA", "Read a loose .git/objects object directly in Go without calling git", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		typ, body, err := readGitLooseObject(p.Root, args[0])
		if err != nil {
			return err
		}
		preview := string(body)
		if isBinary(body) {
			preview = fmt.Sprintf("<binary %d bytes>", len(body))
		}
		return a.out(map[string]any{"sha": args[0], "type": typ, "size": len(body), "content": preview}, "%s (%d bytes)\n%s", typ, len(body), preview)
	})
}
