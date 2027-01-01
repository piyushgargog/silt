package siltpm

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

type releaseAsset struct {
	Path   string `json:"path"`
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type releaseManifest struct {
	Version  string         `json:"version"`
	Snapshot string         `json:"snapshot"`
	State    string         `json:"state"`
	Tasks    []string       `json:"tasks,omitempty"`
	Agents   []string       `json:"agents,omitempty"`
	Assets   []releaseAsset `json:"assets"`
	Text     string         `json:"checksums"`
}

func buildReleaseManifest(r releaseRecord, assetPaths []string) (releaseManifest, error) {
	m := releaseManifest{
		Version:  r.Version,
		Snapshot: r.Snapshot,
		State:    r.State,
		Tasks:    r.Tasks,
		Agents:   r.Agents,
		Assets:   []releaseAsset{},
	}
	var lines []string
	sorted := slices.Clone(assetPaths)
	slices.Sort(sorted)
	for _, ap := range sorted {
		info, err := os.Stat(ap)
		if err != nil || !info.Mode().IsRegular() {
			return m, fail(3, "release asset %q is missing or not a regular file", ap)
		}
		f, err := os.Open(ap)
		if err != nil {
			return m, err
		}
		h := sha256.New()
		n, err := io.Copy(h, f)
		_ = f.Close()
		if err != nil {
			return m, err
		}
		sum := hex.EncodeToString(h.Sum(nil))
		name := filepath.Base(ap)
		m.Assets = append(m.Assets, releaseAsset{Path: ap, Name: name, Bytes: n, SHA256: sum})
		lines = append(lines, fmt.Sprintf("%s  %s", sum, name))
	}
	m.Text = strings.Join(lines, "\n")
	if m.Text != "" {
		m.Text += "\n"
	}
	return m, nil
}

func (a *App) registerReleaseBridgeCommands(group *cobra.Command) {
	manifestCmd := a.projectCommand(group, "manifest VERSION", "Generate a deterministic SHA-256 checksum manifest for a release and its assets", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		r, ok := releases(p)[args[0]]
		if !ok {
			return fail(3, "unknown release %q", args[0])
		}
		assets, _ := c.Flags().GetStringArray("asset")
		outFile, _ := c.Flags().GetString("out")
		m, err := buildReleaseManifest(r, assets)
		if err != nil {
			return err
		}
		if outFile != "" {
			if err := vcsWriteAtomic(outFile, []byte(m.Text), 0644); err != nil {
				return err
			}
			return a.out(m, "Wrote checksum manifest %s (%d asset(s))", outFile, len(m.Assets))
		}
		return a.out(m, "%s", strings.TrimRight(m.Text, "\n"))
	})
	manifestCmd.Flags().StringArray("asset", nil, "Asset file to include in the SHA-256 manifest")
	manifestCmd.Flags().String("out", "", "Write checksums.txt file to disk")

	ghCmd := a.projectCommand(group, "github VERSION", "Create a GitHub release from a published Silt release (opt-in; requires --yes)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		r, ok := releases(p)[args[0]]
		if !ok {
			return fail(3, "unknown release %q", args[0])
		}
		if r.State != "published" {
			return fail(4, "publish the local Silt release %q first", r.Version)
		}
		assets, _ := c.Flags().GetStringArray("asset")
		draft, _ := c.Flags().GetBool("draft")
		dryRun, _ := c.Flags().GetBool("dry-run")
		yes, _ := c.Flags().GetBool("yes")
		m, err := buildReleaseManifest(r, assets)
		if err != nil {
			return err
		}
		notes := r.Notes
		if m.Text != "" {
			notes += "\n\n### SHA-256 Checksums\n```text\n" + m.Text + "```\n"
		}
		ghArgs := []string{"release", "create", r.Version, "--title", r.Version}
		if draft {
			ghArgs = append(ghArgs, "--draft")
		}
		for _, a := range m.Assets {
			ghArgs = append(ghArgs, a.Path)
		}
		if dryRun {
			return a.out(map[string]any{"dry_run": true, "command": append([]string{"gh"}, ghArgs...), "manifest": m}, "Dry-run: gh %s", strings.Join(ghArgs, " "))
		}
		if !yes {
			return fail(5, "pass --yes to create GitHub release %s", r.Version)
		}
		if _, err := exec.LookPath("gh"); err != nil {
			return fail(6, "gh CLI not found on PATH")
		}
		notesFile, err := os.CreateTemp("", "silt-release-notes-*.md")
		if err != nil {
			return err
		}
		defer os.Remove(notesFile.Name())
		_, _ = notesFile.WriteString(notes)
		_ = notesFile.Close()
		ghArgs = append(ghArgs, "--notes-file", notesFile.Name())
		cmd := exec.CommandContext(c.Context(), "gh", ghArgs...)
		if p.Root != "" {
			cmd.Dir = p.Root
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fail(6, "gh release create failed: %v\n%s", err, strings.TrimSpace(string(out)))
		}
		return a.out(map[string]any{"version": r.Version, "url": strings.TrimSpace(string(out)), "manifest": m}, "Created GitHub release %s: %s", r.Version, strings.TrimSpace(string(out)))
	})
	ghCmd.Flags().StringArray("asset", nil, "Asset file to attach and checksum")
	ghCmd.Flags().Bool("draft", false, "Create GitHub release as a draft")
	ghCmd.Flags().Bool("dry-run", false, "Preview the gh command and checksums without calling GitHub")
	ghCmd.Flags().Bool("yes", false, "Confirm creating the GitHub release")
}
