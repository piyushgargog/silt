package siltpm

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/hex"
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

// ── Opt-in Snapshot Hooks (trust stored OUTSIDE the repo in SILTPM_HOME) ────

func vcsHooksDir(root string) string { return filepath.Join(root, ".siltpm", "hooks") }

func vcsTrustedHooksPath() (string, error) {
	base := os.Getenv("SILTPM_HOME")
	if base == "" {
		cfg, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(cfg, "Silt")
	}
	return filepath.Join(base, "trusted-hooks.json"), nil
}

func vcsLoadTrustedHooks() map[string]map[string]string {
	out := map[string]map[string]string{}
	p, err := vcsTrustedHooksPath()
	if err != nil {
		return out
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
}

func vcsSaveTrustedHooks(m map[string]map[string]string) error {
	p, err := vcsTrustedHooksPath()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return vcsWriteAtomic(p, data, 0600)
}

func vcsHooksTrustKey(root string) string {
	abs, err := filepath.Abs(root)
	if err != nil {
		return filepath.Clean(root)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(real)
	}
	return filepath.Clean(abs)
}

func vcsFileSHA256(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func vcsHooksEnabled(root string) bool {
	trusted := vcsLoadTrustedHooks()
	_, ok := trusted[vcsHooksTrustKey(root)]
	return ok
}

// vcsRunHook executes .siltpm/hooks/<name> ONLY when both the repo path AND the
// exact SHA-256 digest of that script were explicitly trusted outside the repo.
// A cloned repo or archive can never self-enable hooks.
func vcsRunHook(root, name string) error {
	trusted := vcsLoadTrustedHooks()
	allowedScripts, ok := trusted[vcsHooksTrustKey(root)]
	if !ok {
		return nil
	}
	dir := vcsHooksDir(root)
	candidates := []string{name}
	if runtime.GOOS == "windows" {
		candidates = []string{name + ".ps1", name + ".cmd", name + ".bat", name}
	}
	var hookPath, hookName string
	for _, c := range candidates {
		p := filepath.Join(dir, c)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			hookPath = p
			hookName = c
			break
		}
	}
	if hookPath == "" {
		return nil
	}
	wantHash, approved := allowedScripts[hookName]
	if !approved {
		return fail(7, "hook %s is not in your trusted allowlist; run `siltpm snap hooks enable --yes` to review and trust it", hookName)
	}
	actualHash, err := vcsFileSHA256(hookPath)
	if err != nil {
		return err
	}
	if actualHash != wantHash {
		return fail(7, "hook %s changed since it was trusted; re-run `siltpm snap hooks enable --yes` to re-approve", hookName)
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
	hEn := a.projectCommand(hGrp, "enable", "Explicitly trust current scripts in .siltpm/hooks (stored outside repo in SILTPM_HOME; requires --yes)", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to trust and allow running local hook scripts in .siltpm/hooks")
		}
		hashes := map[string]string{}
		ents, _ := os.ReadDir(vcsHooksDir(p.Root))
		for _, e := range ents {
			if e.IsDir() || e.Name() == "enabled" {
				continue
			}
			h, err := vcsFileSHA256(filepath.Join(vcsHooksDir(p.Root), e.Name()))
			if err != nil {
				return err
			}
			hashes[e.Name()] = h
		}
		trusted := vcsLoadTrustedHooks()
		trusted[vcsHooksTrustKey(p.Root)] = hashes
		if err := vcsSaveTrustedHooks(trusted); err != nil {
			return err
		}
		return a.out(map[string]any{"enabled": true, "trusted_scripts": len(hashes)}, "Hooks enabled (%d script digest(s) pinned outside repo)", len(hashes))
	})
	hEn.Flags().Bool("yes", false, "Confirm trusting current hook script digests in this project")
	a.projectCommand(hGrp, "disable", "Revoke local hook trust for this project", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		trusted := vcsLoadTrustedHooks()
		delete(trusted, vcsHooksTrustKey(p.Root))
		if err := vcsSaveTrustedHooks(trusted); err != nil {
			return err
		}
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
