package siltpm

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

var validImage = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@-]{0,127}$`)

type SandboxStatus struct {
	Available bool   `json:"available"`
	Backend   string `json:"backend"`
	Version   string `json:"version,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// checkDocker probes the Docker daemon with a short timeout and fails closed
// when the client or daemon is unavailable.
func checkDocker(ctx context.Context) (SandboxStatus, error) {
	st := SandboxStatus{Backend: "docker"}
	bin, err := exec.LookPath("docker")
	if err != nil {
		st.Reason = "Docker CLI not found on PATH"
		return st, fail(6, "Docker sandbox unavailable: %s", st.Reason)
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, bin, "info", "--format", "{{.ServerVersion}}")
	cmd.Dir = os.TempDir()
	cmd.WaitDelay = 2 * time.Second
	var out, diag limitedLog
	cmd.Stdout = &out
	cmd.Stderr = &diag
	if err = cmd.Run(); err != nil {
		msg := strings.TrimSpace(diag.String())
		if msg == "" {
			msg = err.Error()
		}
		st.Reason = msg
		return st, fail(6, "Docker engine unavailable (fail-closed): %.300s", msg)
	}
	st.Available = true
	st.Version = strings.TrimSpace(out.String())
	return st, nil
}

// sandboxArgs constructs a locked-down docker run invocation mounting only
// the disposable copy at /work — never host home, credentials, original
// checkout, or the Docker socket.
func sandboxArgs(workDir, image string, command []string) ([]string, error) {
	if !validImage.MatchString(image) || strings.HasPrefix(image, "-") {
		return nil, fmt.Errorf("invalid container image %q", image)
	}
	if len(command) == 0 {
		return nil, fmt.Errorf("sandbox command required")
	}
	abs, err := filepath.Abs(workDir)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(abs)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("sandbox directory must be a regular directory without symlinks")
	}
	args := []string{
		"run", "--rm",
		"--network=none",
		"--read-only",
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges",
		"--pids-limit=256",
		"--memory=512m",
		"--cpus=1",
		"--tmpfs=/tmp:rw,noexec,nosuid,size=64m",
		"--workdir=/work",
		"-v", fmt.Sprintf("%s:/work:rw", abs),
		image,
	}
	args = append(args, command...)
	return args, nil
}

// materializeSandboxCopy populates dstDir directly from a Silt snapshot without
// invoking Git or exposing any host .siltpm/ metadata inside the container mount.
func materializeSandboxCopy(srcRoot, dstDir string, snap vcsSnapshot) error {
	paths := make([]string, 0, len(snap.Tree))
	for rel := range snap.Tree {
		paths = append(paths, rel)
	}
	slices.Sort(paths)
	for _, rel := range paths {
		if vcsShouldSkip(rel) {
			continue
		}
		entry := checkoutFile{Hash: snap.Tree[rel], Mode: snap.Modes[rel]}
		if err := checkEntry(srcRoot, rel, entry); err != nil {
			return err
		}
		full := filepath.Join(dstDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			return err
		}
		switch entry.Mode {
		case gitLink:
			// Never copy host subproject contents; leave an empty placeholder directory.
			if err := os.MkdirAll(full, 0755); err != nil {
				return err
			}
		case gitSymlink:
			data, err := vcsReadBlob(srcRoot, entry.Hash)
			if err != nil {
				return err
			}
			if err := os.Symlink(filepath.FromSlash(string(data)), full); err != nil {
				return err
			}
		default:
			data, err := vcsReadBlob(srcRoot, entry.Hash)
			if err != nil {
				return err
			}
			perm := os.FileMode(entry.Mode)
			if perm == 0 {
				perm = 0644
			}
			if err := vcsWriteAtomic(full, data, perm); err != nil {
				return err
			}
		}
	}
	return nil
}

// diffSandboxCopy computes a native unified patch between the baseline snapshot
// and the disposable sandbox directory without calling Git or mutating srcRoot.
func diffSandboxCopy(srcRoot, cloneDir string, snap vcsSnapshot, rules fileRules) (string, error) {
	afterTree, afterModes, err := scanDisk(cloneDir, false, rules)
	if err != nil {
		return "", err
	}
	allPaths := map[string]bool{}
	for rel := range snap.Tree {
		allPaths[rel] = true
	}
	for rel := range afterTree {
		allPaths[rel] = true
	}
	paths := make([]string, 0, len(allPaths))
	for rel := range allPaths {
		paths = append(paths, rel)
	}
	slices.Sort(paths)
	var patch strings.Builder
	for _, rel := range paths {
		if vcsShouldSkip(rel) {
			continue
		}
		oldH, existed := snap.Tree[rel]
		newH, exists := afterTree[rel]
		if oldH == newH && modeKind(snap.Modes[rel]) == modeKind(afterModes[rel]) {
			continue
		}
		if rules.policy(rel).Kind == "binary" {
			patch.WriteString("Binary file changed: " + rel + "\n")
			continue
		}
		var before, after []byte
		if existed {
			b, err := vcsReadBlob(srcRoot, oldH)
			if err != nil {
				return "", err
			}
			before = b
		}
		if exists {
			full := filepath.Join(cloneDir, filepath.FromSlash(rel))
			info, err := os.Lstat(full)
			if err != nil {
				return "", err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				dest, err := os.Readlink(full)
				if err != nil {
					return "", err
				}
				after = []byte(filepath.ToSlash(dest))
			} else if info.Mode().IsRegular() {
				if info.Size() > vcsMaxFileSize {
					return "", fail(2, "sandbox output %q exceeds %d MiB limit", rel, vcsMaxFileSize/(1<<20))
				}
				b, err := os.ReadFile(full)
				if err != nil {
					return "", err
				}
				after = rules.policy(rel).normalize(b)
			}
		}
		patch.WriteString(vcsFileDiff(rel, before, after, true, existed, exists, snap.Modes[rel], afterModes[rel]))
	}
	return patch.String(), nil
}

func (a *App) sandboxCommands(root *cobra.Command) {
	grp := &cobra.Command{Use: "sandbox", Short: "Inspect isolated Docker sandbox readiness"}
	root.AddCommand(grp)
	grp.AddCommand(&cobra.Command{
		Use:   "status",
		Short: "Check whether Docker isolation is available (fails closed if offline)",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, args []string) error {
			st, err := checkDocker(c.Context())
			if err != nil {
				return err
			}
			return a.out(st, "Docker sandbox ready (server %s)", st.Version)
		},
	})
	runCmd := a.projectCommand(grp, "run --image IMAGE -- CMD [ARGS...]", "Run a command in a disposable clean snapshot copy inside Docker", cobra.MinimumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		image, _ := c.Flags().GetString("image")
		if _, err := checkDocker(c.Context()); err != nil {
			return err
		}
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		if err := noPendingMerge(p.Root); err != nil {
			return err
		}
		lane, err := vcsHead(p.Root)
		if err != nil {
			return err
		}
		tipID := vcsBranchTip(p.Root, lane)
		if tipID == "" {
			return fail(4, "lane %q has no snapshots yet; save a snapshot before running sandbox", lane)
		}
		snap, err := vcsLoadSnapshot(p.Root, tipID)
		if err != nil {
			return err
		}
		rules, err := readAttributes(p.Root)
		if err != nil {
			return err
		}
		curTree, curModes, err := vcsScanTreeWithBase(p.Root, false, &snap)
		if err != nil {
			return err
		}
		d := vcsCompareModes(snap.Tree, curTree, snap.Modes, curModes)
		if len(d.Added)+len(d.Modified)+len(d.Deleted) > 0 {
			return fail(4, "working tree has unsaved changes; refusing to create sandbox copy")
		}
		cloneDir, err := os.MkdirTemp("", "siltpm-sandbox-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(cloneDir)
		if err = materializeSandboxCopy(p.Root, cloneDir, snap); err != nil {
			return err
		}
		dockerArgs, err := sandboxArgs(cloneDir, image, args)
		if err != nil {
			return err
		}
		limit, _ := c.Flags().GetDuration("timeout")
		if limit <= 0 || limit > 30*time.Minute {
			return fmt.Errorf("use a timeout up to 30m")
		}
		ctx, cancel := context.WithTimeout(c.Context(), limit)
		defer cancel()
		cmd := exec.CommandContext(ctx, "docker", dockerArgs...)
		var out, diag limitedLog
		cmd.Stdout = &out
		cmd.Stderr = &diag
		runErr := cmd.Run()
		diff, diffErr := diffSandboxCopy(p.Root, cloneDir, snap, rules)
		if diffErr != nil && runErr == nil {
			return diffErr
		}
		result := map[string]any{
			"exit_ok":  runErr == nil,
			"snapshot": snap.ID,
			"stdout":   out.String(),
			"stderr":   diag.String(),
			"patch":    diff,
		}
		if runErr != nil {
			return fail(7, "sandbox command failed: %v\n%s", runErr, diag.String())
		}
		return a.out(result, "%s\n%s", strings.TrimSpace(out.String()), strings.TrimSpace(diff))
	})
	runCmd.Flags().String("image", "", "Container image to execute inside (required)")
	runCmd.Flags().Duration("timeout", 5*time.Minute, "Maximum sandbox duration")
	_ = runCmd.MarkFlagRequired("image")
}
