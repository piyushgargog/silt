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
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

const (
	gitLink    = 0o160000
	gitSymlink = 0o120000
)

func modeKind(m uint32) uint32 {
	switch m {
	case gitLink, gitSymlink:
		return m
	}
	if m&0111 != 0 {
		return 0755
	}
	return 0644
}

func validPin(id string) bool {
	if len(id) != 40 && len(id) != 64 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil && strings.Trim(id, "0") != ""
}

func diskBlob(root string, data []byte, save bool) (string, error) {
	if save {
		return vcsWriteBlob(root, data)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func checkoutPins(root string) (map[string]string, error) {
	pins := map[string]string{}
	raw, err := os.ReadFile(filepath.Join(vcsDir(root), "pins.json"))
	if err == nil {
		if json.Unmarshal(raw, &pins) != nil || pins == nil {
			return nil, fail(7, "invalid submodule metadata")
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	// Uninitialized submodules in a Git checkout have only an index entry.
	if _, err := os.Lstat(filepath.Join(root, ".gitmodules")); err == nil {
		if _, err := os.Lstat(filepath.Join(root, ".git")); err == nil {
			entries, err := gitRead(root, "ls-files", "--stage", "-z")
			if err != nil {
				return nil, err
			}
			for _, record := range strings.Split(entries, "\x00") {
				meta, rel, ok := strings.Cut(record, "\t")
				if !ok || !strings.HasPrefix(meta, "160000 ") {
					continue
				}
				fields := strings.Fields(meta)
				if len(fields) == 3 && fields[2] == "0" && pins[rel] == "" {
					pins[rel] = fields[1]
				}
			}
		}
	}
	return pins, nil
}

type checkoutFile struct {
	Hash string
	Mode uint32
}
type checkoutChange struct {
	Path          string
	Before, After checkoutFile
}
type checkoutJournal struct {
	Lane, Tip string
	Sparse    []string
	Pins      map[string]string
	Changes   []checkoutChange
}

func journalPath(root string) string { return filepath.Join(vcsDir(root), "checkout.json") }

func checkEntry(root, rel string, f checkoutFile) error {
	if err := vcsCheckPath(root, rel); err != nil {
		return err
	}
	if f.Hash == "" {
		return nil
	}
	data, err := vcsReadBlob(root, f.Hash)
	if err != nil {
		return fail(7, "cannot restore %s: %v", rel, err)
	}
	switch f.Mode {
	case gitSymlink:
		dest := string(data)
		resolved := filepath.Join(filepath.Dir(filepath.FromSlash(rel)), filepath.FromSlash(dest))
		if dest == "" || strings.ContainsAny(dest, "\x00\\:") || strings.HasPrefix(dest, "/") || !filepath.IsLocal(resolved) || vcsShouldSkip(strings.ToLower(filepath.ToSlash(resolved))) || resolved == filepath.FromSlash(rel) {
			return fail(4, "unsafe symlink target at %s", rel)
		}
		// Walk the original components. Cleaning "link/../file" first
		// would miss traversal through an existing directory symlink.
		parent := filepath.Dir(filepath.FromSlash(rel))
		for _, part := range strings.Split(dest, "/") {
			parent = filepath.Join(parent, part)
			if !filepath.IsLocal(parent) || vcsShouldSkip(strings.ToLower(filepath.ToSlash(parent))) {
				return fail(4, "unsafe symlink component at %s", rel)
			}
			info, e := os.Lstat(filepath.Join(root, parent))
			if e != nil && !os.IsNotExist(e) {
				return e
			}
			if e == nil && info.Mode()&os.ModeSymlink != 0 {
				return fail(4, "symlink chain at %s", rel)
			}
		}
	case gitLink:
		if !validPin(string(data)) {
			return fail(7, "invalid submodule pin at %s", rel)
		}
	default:
		if f.Mode > 0777 {
			return fail(7, "invalid checkout mode at %s", rel)
		}
	}
	return nil
}

func savePins(root string, pins map[string]string) error {
	raw, err := json.Marshal(pins)
	if err != nil {
		return err
	}
	return vcsWriteAtomic(filepath.Join(vcsDir(root), "pins.json"), raw, 0600)
}

// Only remove an empty gitlink placeholder. Never recurse into a submodule.
func applyEntry(root, rel string, f checkoutFile, pins map[string]string) error {
	if err := checkEntry(root, rel, f); err != nil {
		return err
	}
	full := filepath.Join(root, filepath.FromSlash(rel))
	delete(pins, rel)
	if f.Hash == "" {
		err := os.Remove(full)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	data, err := vcsReadBlob(root, f.Hash)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		return err
	}
	switch f.Mode {
	case gitLink:
		if err = os.MkdirAll(full, 0755); err != nil {
			return err
		}
		pins[rel] = string(data)
		return nil
	case gitSymlink:
		// Create beside the destination, so a failed symlink creation leaves
		// the old file intact, including on Windows without link privileges.
		dir, e := os.MkdirTemp(filepath.Dir(full), ".silt-link-*")
		if e != nil {
			return e
		}
		defer os.Remove(dir)
		tmp := filepath.Join(dir, "link")
		if e = os.Symlink(filepath.FromSlash(string(data)), tmp); e != nil {
			return e
		}
		defer os.Remove(tmp)
		return os.Rename(tmp, full)
	default:
		perm := os.FileMode(f.Mode)
		if perm == 0 {
			perm = 0644
		}
		return vcsWriteAtomic(full, data, perm)
	}
}

func prepareCheckout(root string, target map[string]string, modes map[string]uint32) (checkoutJournal, error) {
	var j checkoutJournal
	if _, err := os.Lstat(journalPath(root)); !os.IsNotExist(err) {
		return j, fail(4, "pending checkout, run siltpm snap recover")
	}
	if err := vcsInit(root); err != nil {
		return j, err
	}
	// Journal the exact working bytes and permissions for rollback.
	current, diskModes, err := scanDisk(root, true, nil)
	if err != nil {
		return j, err
	}
	j.Lane, err = vcsHead(root)
	if err != nil {
		return j, err
	}
	j.Tip = vcsBranchTip(root, j.Lane)
	j.Sparse = vcsLoadSparse(root)
	j.Pins, err = checkoutPins(root)
	if err != nil {
		return j, err
	}
	paths := map[string]bool{}
	for rel := range current {
		paths[rel] = true
	}
	for rel := range target {
		if err := vcsCheckPath(root, rel); err != nil {
			return j, err
		}
		if target[rel] == "" {
			return j, fail(7, "empty blob ID at %s", rel)
		}
		for parent := filepath.Dir(filepath.FromSlash(rel)); parent != "."; parent = filepath.Dir(parent) {
			if _, ok := target[filepath.ToSlash(parent)]; ok {
				return j, fail(7, "overlapping checkout paths at %s", rel)
			}
		}
		paths[rel] = true
	}
	for rel := range paths {
		old := checkoutFile{current[rel], diskModes[rel]}
		next := checkoutFile{target[rel], modes[rel]}
		if old.Hash == next.Hash && modeKind(old.Mode) == modeKind(next.Mode) {
			continue
		}
		if err := checkEntry(root, rel, old); err != nil {
			return j, err
		}
		if err := checkEntry(root, rel, next); err != nil {
			return j, err
		}
		full := filepath.Join(root, filepath.FromSlash(rel))
		if old.Hash == "" {
			if _, err := os.Lstat(full); !os.IsNotExist(err) {
				return j, fail(4, "untracked path at %s", rel)
			}
		}
		if old.Mode == gitLink {
			entries, e := os.ReadDir(full)
			if e != nil || len(entries) != 0 {
				return j, fail(4, "submodule %s is populated, reconcile it separately", rel)
			}
		}
		if old.Hash != "" && next.Hash != "" && (old.Mode == gitLink) != (next.Mode == gitLink) {
			return j, fail(4, "submodule type change at %s requires manual checkout", rel)
		}
		j.Changes = append(j.Changes, checkoutChange{rel, old, next})
	}
	slices.SortFunc(j.Changes, func(a, b checkoutChange) int { return strings.Compare(a.Path, b.Path) })
	raw, err := json.Marshal(j)
	if err != nil {
		return j, err
	}
	return j, vcsWriteAtomic(journalPath(root), raw, 0600)
}

// Inspect exactly the journaled path. A half-applied .gitignore must not
// hide files from rollback, and symlinks must never be dereferenced.
func matchesEntry(root, rel string, f checkoutFile, pins map[string]string) (bool, error) {
	if err := vcsCheckPath(root, rel); err != nil {
		return false, err
	}
	path := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return f.Hash == "", nil
	}
	if err != nil {
		return false, err
	}
	if f.Hash == "" {
		return false, nil
	}
	var data []byte
	switch f.Mode {
	case gitLink:
		if !info.IsDir() {
			return false, nil
		}
		entries, e := os.ReadDir(path)
		if e != nil || len(entries) > 0 {
			return false, e
		}
		if pins[rel] == "" {
			return true, nil
		}
		data = []byte(pins[rel])
	case gitSymlink:
		if info.Mode()&os.ModeSymlink == 0 {
			return false, nil
		}
		dest, e := os.Readlink(path)
		if e != nil {
			return false, e
		}
		data = []byte(filepath.ToSlash(dest))
	default:
		if !info.Mode().IsRegular() || info.Size() > vcsMaxFileSize {
			return false, nil
		}
		if runtime.GOOS != "windows" && modeKind(uint32(info.Mode().Perm())) != modeKind(f.Mode) {
			return false, nil
		}
		data, err = os.ReadFile(path)
		if err != nil {
			return false, err
		}
	}
	h, err := diskBlob(root, data, false)
	return h == f.Hash, err
}

func restoreJournal(root string, j checkoutJournal) error {
	pins, err := checkoutPins(root)
	if err != nil {
		return err
	}
	var undo []checkoutChange
	for _, c := range j.Changes {
		if err := checkEntry(root, c.Path, c.Before); err != nil {
			return err
		}
		before, e := matchesEntry(root, c.Path, c.Before, pins)
		if e != nil {
			return e
		}
		if before {
			continue
		}
		after, e := matchesEntry(root, c.Path, c.After, pins)
		if e != nil {
			return e
		}
		if !after {
			return fail(4, "new edits at %s, preserve them before recovery", c.Path)
		}
		undo = append(undo, c)
	}
	for _, c := range undo {
		if err := applyEntry(root, c.Path, c.Before, pins); err != nil {
			return err
		}
	}
	if err := savePins(root, j.Pins); err != nil {
		return err
	}
	if err := vcsSaveSparse(root, j.Sparse); err != nil {
		return err
	}
	ref, err := vcsRefPath(root, j.Lane)
	if err != nil {
		return err
	}
	if j.Tip == "" {
		if err = os.Remove(ref); err != nil && !os.IsNotExist(err) {
			return err
		}
	} else if err = vcsSetBranchTip(root, j.Lane, j.Tip); err != nil {
		return err
	}
	if err = vcsWriteAtomic(filepath.Join(vcsDir(root), "HEAD"), []byte(j.Lane+"\n"), 0600); err != nil {
		return err
	}
	return os.Remove(journalPath(root))
}

func checkout(root string, target map[string]string, modes map[string]uint32, finish func() error) error {
	j, err := prepareCheckout(root, target, modes)
	if err != nil {
		return err
	}
	apply := func() error {
		pins, err := checkoutPins(root)
		if err != nil {
			return err
		}
		for _, c := range j.Changes {
			ok, e := matchesEntry(root, c.Path, c.Before, pins)
			if e != nil {
				return e
			}
			if !ok {
				return fail(4, "file changed during checkout: %s", c.Path)
			}
			if err = applyEntry(root, c.Path, c.After, pins); err != nil {
				return err
			}
		}
		if err = savePins(root, pins); err != nil {
			return err
		}
		if finish != nil {
			if err = finish(); err != nil {
				return err
			}
		}
		return os.Remove(journalPath(root))
	}
	if err = apply(); err != nil {
		if rollback := restoreJournal(root, j); rollback != nil {
			return errors.Join(err, fmt.Errorf("rollback incomplete, run siltpm snap recover: %w", rollback))
		}
		return err
	}
	return nil
}

func (a *App) recoveryCommand(grp *cobra.Command) {
	cmd := a.projectCommand(grp, "recover", "Inspect an interrupted checkout or roll it back with --yes", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a project directory first")
		}
		return vcsLock(p.Root, true, func() error {
			raw, err := os.ReadFile(journalPath(p.Root))
			if os.IsNotExist(err) {
				return a.out(map[string]any{"pending": false}, "No interrupted checkout")
			}
			if err != nil {
				return err
			}
			var j checkoutJournal
			if json.Unmarshal(raw, &j) != nil || j.Lane == "" || j.Pins == nil {
				return fail(7, "invalid checkout journal")
			}
			yes, _ := c.Flags().GetBool("yes")
			if !yes {
				return a.out(map[string]any{"pending": true, "lane": j.Lane, "changes": j.Changes}, "Interrupted checkout on %s (%d changes). Run siltpm snap recover --yes to roll back.", j.Lane, len(j.Changes))
			}
			if err := restoreJournal(p.Root, j); err != nil {
				return err
			}
			return a.out(map[string]any{"pending": false, "lane": j.Lane, "recovered": true}, "Recovered %s", j.Lane)
		})
	})
	cmd.Flags().Bool("yes", false, "Roll back interrupted checkout")
}
