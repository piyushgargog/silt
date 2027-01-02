package siltpm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeRulesWarmCacheBinaryDeleteAndManualMerge(t *testing.T) {
	workspaceFixture(t)
	t.Setenv("PATH", t.TempDir()) // Guarantee zero git binary available.
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	// 1. Warm cache invalidates when .siltpmattributes changes EOL or exec.
	putTest(t, ".siltpmattributes", "*.txt text eol=lf\n*.bin binary\n*.sh exec=on\n")
	putTest(t, "note.txt", "line1\r\nline2\r\n")
	putTest(t, "blob.bin", "SECRETBINARY\r\nDATA")
	putTest(t, "run.sh", "echo ok\n")
	invoke(t, 0, "snap", "save", "s1")
	s1ID := vcsBranchTip(dir, "main")
	s1, err := vcsLoadSnapshot(dir, s1ID)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := vcsReadBlob(dir, s1.Tree["note.txt"])
	if string(b) != "line1\nline2\n" {
		t.Fatalf("expected LF normalized blob, got %q", string(b))
	}
	if s1.Modes["run.sh"] != 0755 {
		t.Fatalf("expected exec=on mode 0755, got %o", s1.Modes["run.sh"])
	}

	// Switch EOL to crlf on a warm cache -> must detect modification & re-normalize!
	putTest(t, ".siltpmattributes", "*.txt text eol=crlf\n*.bin binary\n*.sh exec=off\n")
	st := invoke(t, 0, "snap", "status")["data"].(map[string]any)
	mods := st["modified"].([]any)
	foundNote, foundSh := false, false
	for _, m := range mods {
		if m == "note.txt" {
			foundNote = true
		}
		if m == "run.sh" {
			foundSh = true
		}
	}
	if !foundNote || !foundSh {
		t.Fatalf("expected note.txt and run.sh modified on rule change, got %v", mods)
	}
	invoke(t, 0, "snap", "save", "s2")
	s2, _ := vcsLoadSnapshot(dir, vcsBranchTip(dir, "main"))
	b2, _ := vcsReadBlob(dir, s2.Tree["note.txt"])
	if string(b2) != "line1\r\nline2\r\n" {
		t.Fatalf("expected CRLF normalized blob, got %q", string(b2))
	}
	if s2.Modes["run.sh"]&0111 != 0 {
		t.Fatalf("expected exec=off to clear exec bits, got %o", s2.Modes["run.sh"])
	}

	// 2. Removing .siltpmattributes AND deleting binary file MUST NOT leak binary bytes into patch!
	_ = os.Remove(filepath.Join(dir, ".siltpmattributes"))
	_ = os.Remove(filepath.Join(dir, "blob.bin"))
	diffData := invoke(t, 0, "snap", "patch")["data"].(map[string]any)
	patchText := diffData["patch"].(string)
	if strings.Contains(patchText, "SECRETBINARY") {
		t.Fatalf("binary content leaked into patch after removing .siltpmattributes:\n%s", patchText)
	}
	if !strings.Contains(patchText, "Binary file changed: blob.bin") {
		t.Fatalf("expected binary suppression message, got:\n%s", patchText)
	}

	// 3. Malformed .siltpmattributes fails loudly (exit 2) without stranding checkout.
	putTest(t, ".siltpmattributes", "*.txt unknown_option\n")
	invoke(t, 2, "snap", "save", "bad rules")
	_ = os.Remove(filepath.Join(dir, ".siltpmattributes"))

	// 4. Manual merge attribute stops with exit 4 even when the other lane removes the rule.
	putTest(t, ".siltpmattributes", "cfg.txt merge=manual\n")
	putTest(t, "cfg.txt", "base\n")
	invoke(t, 0, "snap", "save", "cfg base")
	invoke(t, 0, "snap", "branch", "other")
	invoke(t, 0, "snap", "switch", "other")
	_ = os.Remove(filepath.Join(dir, ".siltpmattributes"))
	putTest(t, "cfg.txt", "theirs\n")
	invoke(t, 0, "snap", "save", "theirs cfg")
	invoke(t, 0, "snap", "switch", "main")
	putTest(t, "cfg.txt", "ours\n")
	invoke(t, 0, "snap", "save", "ours cfg")
	invoke(t, 4, "snap", "merge", "other")
}

func TestNativeCloneSubprojectsAndSandbox(t *testing.T) {
	workspaceFixture(t)
	t.Setenv("PATH", t.TempDir()) // Guarantee zero git binary available.
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	putTest(t, ".siltpmattributes", "*.txt text eol=lf\n*.bin binary\n")
	putTest(t, "app.txt", "hello world\n")
	putTest(t, "data.bin", "BINPAYLOAD")
	invoke(t, 0, "snap", "save", "initial")
	snap, err := vcsLoadSnapshot(dir, vcsBranchTip(dir, "main"))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Stale remote tip rejected by publish --native (exit 4).
	remote := t.TempDir()
	invoke(t, 0, "snap", "remote", "add", "origin", remote)
	invoke(t, 0, "snap", "publish", "pub1", "--native")
	// Advance remote directly via an unrelated snapshot to simulate divergence.
	_, err = vcsSaveSnapshotObj(remote, "main", nil, "", "other", "diverged", snap.Tree, snap.Modes)
	if err != nil {
		t.Fatal(err)
	}
	putTest(t, "app.txt", "local change\n")
	invoke(t, 4, "snap", "publish", "stale", "--native")

	// 2. Sandbox materialization & native diff without Git or leaking .siltpm/.
	putTest(t, "app.txt", "hello world\n")
	invoke(t, 0, "snap", "save", "clean for sandbox")
	cleanSnap, _ := vcsLoadSnapshot(dir, vcsBranchTip(dir, "main"))
	sbDir := t.TempDir()
	if err := materializeSandboxCopy(dir, sbDir, cleanSnap); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(sbDir, ".siltpm")); !os.IsNotExist(err) {
		t.Fatal("sandbox copy must never expose .siltpm metadata")
	}
	if err := os.WriteFile(filepath.Join(sbDir, "app.txt"), []byte("hello sandbox\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sbDir, "data.bin"), []byte("NEWBINPAYLOAD"), 0644); err != nil {
		t.Fatal(err)
	}
	rules, err := readAttributes(dir)
	if err != nil {
		t.Fatal(err)
	}
	patch, err := diffSandboxCopy(dir, sbDir, cleanSnap, rules)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(patch, "+hello sandbox") || strings.Contains(patch, "NEWBINPAYLOAD") || !strings.Contains(patch, "Binary file changed: data.bin") {
		t.Fatalf("unexpected sandbox native patch:\n%s", patch)
	}

	// 3. Native clone into fresh directory (separate SILTPM_HOME).
	cloneHome := t.TempDir()
	t.Setenv("SILTPM_HOME", cloneHome)
	cloneDst := filepath.Join(t.TempDir(), "cloned-app")
	invoke(t, 0, "snap", "clone", dir, cloneDst, "--name", "cloned-app")
	if _, err := os.Stat(filepath.Join(cloneDst, "app.txt")); err != nil {
		t.Fatal("expected cloned app.txt")
	}
	// Refuse overwriting existing destination (exit 4).
	invoke(t, 4, "snap", "clone", dir, cloneDst, "--name", "dup")

	// 4. Native pinned subproject (add, status clean, dirty guard, update --latest, remove).
	subSrc := filepath.Join(t.TempDir(), "lib-src")
	_ = os.MkdirAll(subSrc, 0755)
	prevCwd, _ := os.Getwd()
	_ = os.Chdir(subSrc)
	invoke(t, 0, "init", "lib-src")
	putTest(t, "lib.go", "package lib\nvar V = 1\n")
	invoke(t, 0, "snap", "save", "lib v1")
	_ = os.Chdir(cloneDst)
	invoke(t, 5, "snap", "subproject", "add", subSrc, "vendor/lib")
	invoke(t, 0, "snap", "subproject", "add", subSrc, "vendor/lib", "--yes")
	st := invoke(t, 0, "snap", "subproject", "status")["data"].([]any)
	if st[0].(map[string]any)["state"] != "clean" {
		t.Fatalf("expected clean subproject, got %+v", st)
	}
	// Dirty protection on update.
	putTest(t, "vendor/lib/lib.go", "package lib\nvar V = 999\n")
	invoke(t, 4, "snap", "subproject", "update", "vendor/lib", "--yes")
	// Restore clean, advance remote to v2, then update --latest.
	putTest(t, "vendor/lib/lib.go", "package lib\nvar V = 1\n")
	_ = os.Chdir(subSrc)
	putTest(t, "lib.go", "package lib\nvar V = 2\n")
	invoke(t, 0, "snap", "save", "lib v2")
	_ = os.Chdir(cloneDst)
	invoke(t, 0, "snap", "subproject", "update", "vendor/lib", "--latest", "--yes")
	got, _ := os.ReadFile("vendor/lib/lib.go")
	if !strings.Contains(string(got), "var V = 2") {
		t.Fatalf("expected updated subproject lib v2, got %q", string(got))
	}
	invoke(t, 0, "snap", "subproject", "remove", "vendor/lib", "--yes")
	_ = os.Chdir(prevCwd)
}

func TestNativeSparseCloneNestedIgnoreAndCheckoutRecovery(t *testing.T) {
	workspaceFixture(t)
	t.Setenv("PATH", t.TempDir()) // Zero git binary available.
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	// 1. Nested .siltpmignore + .siltpmattributes + metadata guard.
	for _, sub := range []string{"docs", "src"} {
		if err := os.MkdirAll(sub, 0755); err != nil {
			t.Fatal(err)
		}
	}
	putTest(t, ".siltpmignore", "root.tmp\n")
	putTest(t, ".siltpmattributes", "*.txt text eol=lf\n")
	putTest(t, "docs/guide.txt", "guide v1\r\n")
	putTest(t, "src/app.txt", "app v1\r\n")
	putTest(t, "src/.siltpmignore", "*.local\n")
	putTest(t, "src/secret.local", "do not track")
	putTest(t, "root.tmp", "ignore me")
	invoke(t, 0, "snap", "save", "nested rules")
	snap, err := vcsLoadSnapshot(dir, vcsBranchTip(dir, "main"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := snap.Tree["src/secret.local"]; ok {
		t.Fatal("nested .siltpmignore failed to exclude src/secret.local")
	}
	if _, ok := snap.Tree["root.tmp"]; ok {
		t.Fatal("root .siltpmignore failed to exclude root.tmp")
	}
	for k := range snap.Tree {
		if strings.HasPrefix(k, ".siltpm/") || k == ".siltpm" {
			t.Fatalf("metadata leaked into snapshot tree: %s", k)
		}
	}
	b, _ := vcsReadBlob(dir, snap.Tree["docs/guide.txt"])
	if string(b) != "guide v1\n" {
		t.Fatalf("expected LF normalized docs/guide.txt, got %q", string(b))
	}

	// 2. Sparse native clone keeps only selected prefix and records sparse config.
	prevHome := os.Getenv("SILTPM_HOME")
	cloneHome := t.TempDir()
	t.Setenv("SILTPM_HOME", cloneHome)
	sparseDst := filepath.Join(t.TempDir(), "sparse-app")
	invoke(t, 0, "snap", "clone", dir, sparseDst, "--name", "sparse-app", "--sparse", "docs/")
	if _, err := os.Stat(filepath.Join(sparseDst, "docs", "guide.txt")); err != nil {
		t.Fatal("expected docs/guide.txt in sparse clone")
	}
	if _, err := os.Stat(filepath.Join(sparseDst, "src", "app.txt")); !os.IsNotExist(err) {
		t.Fatal("unexpected src/app.txt in sparse clone")
	}
	prevCwd, _ := os.Getwd()
	if err := os.Chdir(sparseDst); err != nil {
		t.Fatal(err)
	}
	sp := invoke(t, 0, "snap", "sparse")["data"].(map[string]any)
	prefixes := sp["prefixes"].([]any)
	if len(prefixes) != 1 || prefixes[0] != "docs" {
		t.Fatalf("unexpected sparse prefixes: %+v", sp)
	}
	_ = os.Chdir(prevCwd)
	t.Setenv("SILTPM_HOME", prevHome)

	// 3. Checkout recovery restores working tree even if .siltpmattributes is malformed mid-checkout.
	putTest(t, "docs/guide.txt", "modified before interrupt\r\n")
	putTest(t, ".siltpmattributes", "*.txt bad_rule\n")
	midDocHash, err := vcsWriteBlob(dir, []byte("modified before interrupt\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	midAttrHash, err := vcsWriteBlob(dir, []byte("*.txt bad_rule\n"))
	if err != nil {
		t.Fatal(err)
	}
	// Write a pending checkout journal simulating an interrupted switch whose partial writes are on disk.
	pending := checkoutJournal{
		Lane:   "main",
		Tip:    snap.ID,
		Sparse: nil,
		Pins:   map[string]string{},
		Changes: []checkoutChange{
			{
				Path:   "docs/guide.txt",
				Before: checkoutFile{Hash: snap.Tree["docs/guide.txt"], Mode: 0644},
				After:  checkoutFile{Hash: midDocHash, Mode: 0644},
			},
			{
				Path:   ".siltpmattributes",
				Before: checkoutFile{Hash: snap.Tree[".siltpmattributes"], Mode: 0644},
				After:  checkoutFile{Hash: midAttrHash, Mode: 0644},
			},
		},
	}
	raw, err := json.Marshal(pending)
	if err != nil {
		t.Fatal(err)
	}
	if err := vcsWriteAtomic(journalPath(dir), raw, 0600); err != nil {
		t.Fatal(err)
	}
	invoke(t, 0, "snap", "recover", "--yes")
	restoredAttrs, err := os.ReadFile(filepath.Join(dir, ".siltpmattributes"))
	if err != nil || string(restoredAttrs) != "*.txt text eol=lf\n" {
		t.Fatalf("expected recovered .siltpmattributes, got %q (%v)", string(restoredAttrs), err)
	}
	restoredDoc, err := os.ReadFile(filepath.Join(dir, "docs", "guide.txt"))
	if err != nil || string(restoredDoc) != "guide v1\n" {
		t.Fatalf("expected recovered docs/guide.txt, got %q (%v)", string(restoredDoc), err)
	}
}
