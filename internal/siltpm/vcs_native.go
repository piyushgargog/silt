package siltpm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

type nativeSubproject struct {
	Path      string `json:"path"`
	Source    string `json:"source"`
	Branch    string `json:"branch"`
	Pin       string `json:"pin"` // 64-hex SHA-256 snapshot ID (or 40-hex legacy pin)
	ProjectID string `json:"project_id,omitempty"`
	UpdatedAt string `json:"updated_at"`
}

func subprojectsPath(root string) string { return filepath.Join(vcsDir(root), "subprojects.json") }

func loadSubprojects(root string) (map[string]nativeSubproject, error) {
	out := map[string]nativeSubproject{}
	raw, err := os.ReadFile(subprojectsPath(root))
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return nil, fail(7, "invalid subprojects metadata")
	}
	return out, nil
}

func saveSubprojects(root string, m map[string]nativeSubproject) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return vcsWriteAtomic(subprojectsPath(root), raw, 0600)
}

func cloneIntoStage(src, stage, branch, projectID string, sparse []string) (vcsSnapshot, int, int, error) {
	if err := vcsInit(stage); err != nil {
		return vcsSnapshot{}, 0, 0, err
	}
	var tip vcsSnapshot
	var sc, bc int
	var err error
	if strings.HasPrefix(src, "https://") {
		if projectID == "" {
			return tip, 0, 0, fail(2, "--project-id is required when cloning from an https:// siltpmd remote")
		}
		if uuid.Validate(projectID) != nil {
			return tip, 0, 0, fail(2, "invalid --project-id %q", projectID)
		}
		h, cerr := configured()
		if cerr != nil {
			return tip, 0, 0, cerr
		}
		h.server = strings.TrimRight(src, "/")
		tip, sc, bc, err = vcsPullHTTP(stage, projectID, branch, h, true, sparse)
	} else {
		absSrc, aerr := filepath.Abs(src)
		if aerr != nil {
			return tip, 0, 0, aerr
		}
		if _, serr := os.Stat(filepath.Join(absSrc, ".siltpm", "vcs")); serr != nil {
			return tip, 0, 0, fail(3, "source %q is not a Silt snapshot store", src)
		}
		tip, sc, bc, err = vcsCopyStore(absSrc, stage, branch, true, sparse)
		src = absSrc
	}
	if err != nil {
		return tip, sc, bc, err
	}
	if err := vcsSetBranchTip(stage, branch, tip.ID); err != nil {
		return tip, sc, bc, err
	}
	if err := vcsWriteAtomic(filepath.Join(vcsDir(stage), "HEAD"), []byte(branch+"\n"), 0600); err != nil {
		return tip, sc, bc, err
	}
	if len(sparse) > 0 {
		if err := vcsSaveSparse(stage, sparse); err != nil {
			return tip, sc, bc, err
		}
	}
	remotes := map[string]string{"origin": src}
	remBytes, err := json.MarshalIndent(remotes, "", "  ")
	if err != nil {
		return tip, sc, bc, err
	}
	if err := vcsWriteAtomic(vcsRemotesFile(stage), remBytes, 0600); err != nil {
		return tip, sc, bc, err
	}
	tree := vcsFilterTreeSparse(tip.Tree, sparse)
	if err := vcsApplyTreeWithModes(stage, tree, tip.Modes); err != nil {
		return tip, sc, bc, err
	}
	return tip, sc, bc, nil
}

func checkSubprojectState(root string, sp nativeSubproject) (string, error) {
	if err := vcsCheckPath(root, sp.Path); err != nil {
		return "", err
	}
	full := filepath.Join(root, filepath.FromSlash(sp.Path))
	info, err := os.Lstat(full)
	if os.IsNotExist(err) {
		return "missing", nil
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "corrupt", nil
	}
	ents, err := os.ReadDir(full)
	if err != nil {
		return "", err
	}
	if len(ents) == 0 {
		return "empty", nil
	}
	tipID := vcsBranchTip(full, sp.Branch)
	if tipID == "" {
		return "uninitialized", nil
	}
	if tipID != sp.Pin {
		return "drifted", nil
	}
	snap, err := vcsLoadSnapshot(full, tipID)
	if err != nil {
		return "corrupt", nil
	}
	curTree, curModes, err := vcsScanTreeWithBase(full, false, &snap)
	if err != nil {
		return "", err
	}
	d := vcsCompareModes(snap.Tree, curTree, snap.Modes, curModes)
	if len(d.Added)+len(d.Modified)+len(d.Deleted) > 0 {
		return "dirty", nil
	}
	return "clean", nil
}

func (a *App) vcsNativeCommands(grp *cobra.Command) {
	// 1. siltpm snap clone SOURCE [DEST]
	cloneCmd := &cobra.Command{
		Use:   "clone SOURCE [DEST]",
		Short: "Clone a Silt project from a local directory or authenticated https:// siltpmd remote (no Git required)",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(c *cobra.Command, args []string) error {
			src := args[0]
			branch, _ := c.Flags().GetString("branch")
			name, _ := c.Flags().GetString("name")
			projectID, _ := c.Flags().GetString("project-id")
			sparse, _ := c.Flags().GetStringSlice("sparse")
			if branch == "" {
				branch = "main"
			}
			sparse = vcsCleanSparse(sparse)

			dest := ""
			if len(args) == 2 {
				dest = args[1]
			} else {
				base := filepath.Base(strings.TrimRight(src, "/\\"))
				if base == "" || base == "." || base == "/" {
					return fail(2, "specify DEST directory explicitly")
				}
				dest = base
			}
			absDst, err := filepath.Abs(dest)
			if err != nil {
				return err
			}
			if _, err := os.Lstat(absDst); !os.IsNotExist(err) {
				return fail(4, "destination %q already exists; refusing to overwrite", absDst)
			}
			if name == "" {
				name = filepath.Base(absDst)
			}
			// Guard against duplicate project ID or name before creating staging files.
			var existing int
			if projectID != "" {
				_ = a.db.QueryRow("SELECT COUNT(*) FROM projects WHERE id=? OR name=?", projectID, name).Scan(&existing)
			} else {
				_ = a.db.QueryRow("SELECT COUNT(*) FROM projects WHERE name=?", name).Scan(&existing)
			}
			if existing > 0 {
				return fail(4, "project %q already registered locally; pass --name to clone under a different name", name)
			}
			stage, err := os.MkdirTemp(filepath.Dir(absDst), ".silt-clone-*")
			if err != nil {
				return err
			}
			defer os.RemoveAll(stage)

			tip, sc, bc, err := cloneIntoStage(src, stage, branch, projectID, sparse)
			if err != nil {
				return err
			}
			if err := os.Rename(stage, absDst); err != nil {
				return err
			}
			p := newLocalProject(name)
			if projectID != "" {
				p.ID = projectID
			}
			scope := *a
			scope.cwd = absDst
			if err := scope.link(p); err != nil {
				return fmt.Errorf("cloned files to %s but registration failed: %w", absDst, err)
			}
			return a.out(map[string]any{
				"project":   p.ID,
				"name":      p.Name,
				"directory": absDst,
				"branch":    branch,
				"tip":       tip.ID,
				"snapshots": sc,
				"blobs":     bc,
				"sparse":    sparse,
			}, "Cloned %s (%s) -> %s (%s)", p.Name, branch, absDst, shortSnapID(tip.ID))
		},
	}
	cloneCmd.Flags().String("branch", "main", "Lane to check out")
	cloneCmd.Flags().String("name", "", "Local project name (default: destination folder name)")
	cloneCmd.Flags().String("project-id", "", "Remote project UUID (required for https:// siltpmd remotes)")
	cloneCmd.Flags().StringSlice("sparse", nil, "Sparse checkout path prefixes")
	grp.AddCommand(cloneCmd)

	// 2. siltpm snap subproject add|status|update|remove (native pinned subprojects, zero Git needed)
	spGrp := &cobra.Command{Use: "subproject", Short: "Manage native pinned Silt subprojects without .gitmodules or Git"}
	grp.AddCommand(spGrp)

	spAdd := a.projectCommand(spGrp, "add SOURCE PATH", "Pin and check out a Silt subproject at PATH (requires --yes)", cobra.ExactArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		if strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[1], "-") {
			return fail(2, "source and path must not start with '-'")
		}
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to add subproject %s at %s", args[0], args[1])
		}
		rel := filepath.ToSlash(filepath.Clean(args[1]))
		if err := vcsCheckPath(p.Root, rel); err != nil {
			return err
		}
		branch, _ := c.Flags().GetString("branch")
		if branch == "" {
			branch = "main"
		}
		projectID, _ := c.Flags().GetString("project-id")
		full := filepath.Join(p.Root, filepath.FromSlash(rel))
		if _, err := os.Lstat(full); !os.IsNotExist(err) {
			return fail(4, "path %q already exists", rel)
		}
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			return err
		}
		stage, err := os.MkdirTemp(filepath.Dir(full), ".silt-sub-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(stage)
		tip, _, _, err := cloneIntoStage(args[0], stage, branch, projectID, nil)
		if err != nil {
			return err
		}
		src := args[0]
		if !strings.HasPrefix(src, "https://") {
			if abs, aerr := filepath.Abs(src); aerr == nil {
				src = abs
			}
		}
		if err := os.Rename(stage, full); err != nil {
			return err
		}
		subs, err := loadSubprojects(p.Root)
		if err != nil {
			return err
		}
		pins, err := checkoutPins(p.Root)
		if err != nil {
			return err
		}
		entry := nativeSubproject{
			Path:      rel,
			Source:    src,
			Branch:    branch,
			Pin:       tip.ID,
			ProjectID: projectID,
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		}
		subs[rel] = entry
		pins[rel] = tip.ID
		if err := saveSubprojects(p.Root, subs); err != nil {
			return err
		}
		if err := savePins(p.Root, pins); err != nil {
			return err
		}
		return a.out(entry, "Pinned subproject %s at %s (%s)", rel, shortSnapID(tip.ID), branch)
	})
	spAdd.Flags().String("branch", "main", "Lane to pin")
	spAdd.Flags().String("project-id", "", "Remote project UUID for https:// siltpmd sources")
	spAdd.Flags().Bool("yes", false, "Confirm adding subproject")

	a.projectCommand(spGrp, "status", "Report clean/dirty/drifted/missing status for native pinned subprojects", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		subs, err := loadSubprojects(p.Root)
		if err != nil {
			return err
		}
		keys := make([]string, 0, len(subs))
		for k := range subs {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		var rows []map[string]any
		var lines []string
		for _, k := range keys {
			sp := subs[k]
			st, err := checkSubprojectState(p.Root, sp)
			if err != nil {
				return err
			}
			rows = append(rows, map[string]any{"path": sp.Path, "branch": sp.Branch, "pin": sp.Pin, "source": sp.Source, "state": st})
			lines = append(lines, fmt.Sprintf("%-12s %-20s %s (%s)", st, sp.Path, shortSnapID(sp.Pin), sp.Branch))
		}
		if len(lines) == 0 {
			lines = append(lines, "No native subprojects configured")
		}
		return a.out(rows, "%s", strings.Join(lines, "\n"))
	})

	spUpd := a.projectCommand(spGrp, "update [PATH]", "Refresh native subprojects safely (refuses dirty trees; requires --yes)", cobra.MaximumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to update pinned subprojects")
		}
		latest, _ := c.Flags().GetBool("latest")
		subs, err := loadSubprojects(p.Root)
		if err != nil {
			return err
		}
		pins, err := checkoutPins(p.Root)
		if err != nil {
			return err
		}
		var targets []string
		if len(args) == 1 {
			rel := filepath.ToSlash(filepath.Clean(args[0]))
			if _, ok := subs[rel]; !ok {
				return fail(3, "unknown subproject %q", rel)
			}
			targets = []string{rel}
		} else {
			for k := range subs {
				targets = append(targets, k)
			}
			slices.Sort(targets)
		}
		var updated []string
		for _, rel := range targets {
			sp := subs[rel]
			st, err := checkSubprojectState(p.Root, sp)
			if err != nil {
				return err
			}
			if st == "dirty" {
				return fail(4, "subproject %q has unsaved changes; refusing to overwrite", rel)
			}
			full := filepath.Join(p.Root, filepath.FromSlash(rel))
			stage, err := os.MkdirTemp(filepath.Dir(full), ".silt-sub-upd-*")
			if err != nil {
				return err
			}
			tip, _, _, cerr := cloneIntoStage(sp.Source, stage, sp.Branch, sp.ProjectID, nil)
			if cerr != nil {
				_ = os.RemoveAll(stage)
				return cerr
			}
			targetID := sp.Pin
			if latest {
				targetID = tip.ID
			} else if tip.ID != sp.Pin {
				snap, serr := vcsLoadSnapshot(stage, sp.Pin)
				if serr != nil {
					_ = os.RemoveAll(stage)
					return fail(3, "pinned snapshot %s not found in source %s", shortSnapID(sp.Pin), sp.Source)
				}
				if err := vcsApplyTreeWithModes(stage, snap.Tree, snap.Modes); err != nil {
					_ = os.RemoveAll(stage)
					return err
				}
				if err := vcsSetBranchTip(stage, sp.Branch, sp.Pin); err != nil {
					_ = os.RemoveAll(stage)
					return err
				}
			}
			bak := full + ".silt-bak-" + uuid.NewString()[:8]
			if err := os.Rename(full, bak); err != nil {
				_ = os.RemoveAll(stage)
				return err
			}
			if err := os.Rename(stage, full); err != nil {
				_ = os.Rename(bak, full)
				return err
			}
			_ = os.RemoveAll(bak)
			sp.Pin = targetID
			sp.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			subs[rel] = sp
			pins[rel] = targetID
			updated = append(updated, rel)
		}
		if err := saveSubprojects(p.Root, subs); err != nil {
			return err
		}
		if err := savePins(p.Root, pins); err != nil {
			return err
		}
		return a.out(map[string]any{"updated": updated, "latest": latest}, "Updated %d subproject(s)", len(updated))
	})
	spUpd.Flags().Bool("latest", false, "Advance pin to the remote lane tip")
	spUpd.Flags().Bool("yes", false, "Confirm updating subprojects")

	spRm := a.projectCommand(spGrp, "remove PATH", "Unregister a native subproject pin (requires --yes)", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			return fail(5, "pass --yes to remove subproject pin %s", args[0])
		}
		rel := filepath.ToSlash(filepath.Clean(args[0]))
		subs, err := loadSubprojects(p.Root)
		if err != nil {
			return err
		}
		if _, ok := subs[rel]; !ok {
			return fail(3, "unknown subproject %q", rel)
		}
		delete(subs, rel)
		pins, err := checkoutPins(p.Root)
		if err != nil {
			return err
		}
		delete(pins, rel)
		if err := saveSubprojects(p.Root, subs); err != nil {
			return err
		}
		if err := savePins(p.Root, pins); err != nil {
			return err
		}
		return a.out(map[string]any{"removed": rel}, "Removed subproject pin %s", rel)
	})
	spRm.Flags().Bool("yes", false, "Confirm removing pin")
}
