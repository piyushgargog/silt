package siltpm

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	runCmd := a.projectCommand(grp, "run --image IMAGE -- CMD [ARGS...]", "Run a command in a disposable clean Git copy inside Docker", cobra.MinimumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		image, _ := c.Flags().GetString("image")
		if _, err := checkDocker(c.Context()); err != nil {
			return err
		}
		if p.Root == "" {
			return fmt.Errorf("link a Git directory first")
		}
		status, err := gitRead(p.Root, "status", "--porcelain")
		if err != nil {
			return err
		}
		if status != "" {
			return fail(4, "working tree has uncommitted changes; refusing to create sandbox copy")
		}
		cloneDir, err := os.MkdirTemp("", "siltpm-sandbox-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(cloneDir)
		if _, err = gitRead(p.Root, "clone", "--local", "--no-hardlinks", p.Root, cloneDir); err != nil {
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
		diff, _ := gitRead(cloneDir, "diff")
		result := map[string]any{
			"exit_ok": runErr == nil,
			"stdout":  out.String(),
			"stderr":  diag.String(),
			"patch":   diff,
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
