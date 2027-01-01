package siltpm

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestVCSBranchDeleteAndGuards(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "BranchDelVCS")
	_ = os.WriteFile("a.txt", []byte("base\n"), 0644)
	invoke(t, 0, "snap", "save", "base")

	// Cannot delete active lane.
	invoke(t, 4, "snap", "branch", "-d", "main")
	// Create unmerged lane.
	invoke(t, 0, "snap", "branch", "agent/wip")
	_ = os.WriteFile("wip.txt", []byte("wip\n"), 0644)
	invoke(t, 0, "snap", "save", "wip")
	invoke(t, 0, "snap", "switch", "main")
	// Refuses deleting unmerged lane without -D.
	invoke(t, 4, "snap", "branch", "-d", "agent/wip")
	// Merge it -> now -d succeeds cleanly.
	invoke(t, 0, "snap", "merge", "agent/wip")
	invoke(t, 0, "snap", "branch", "-d", "agent/wip")
	// Force delete works on unmerged lane.
	invoke(t, 0, "snap", "branch", "agent/drop")
	_ = os.WriteFile("drop.txt", []byte("drop\n"), 0644)
	invoke(t, 0, "snap", "save", "drop")
	invoke(t, 0, "snap", "switch", "main")
	invoke(t, 0, "snap", "branch", "-D", "agent/drop")
}

func TestVCSAutoRebaseOnAmendAndSquash(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "RebaseVCS")
	_ = os.WriteFile("base.txt", []byte("v1\n"), 0644)
	invoke(t, 0, "snap", "save", "s1")
	_ = os.WriteFile("base.txt", []byte("v2\n"), 0644)
	invoke(t, 0, "snap", "save", "s2")

	// Create child lane off main's s2.
	invoke(t, 0, "snap", "branch", "agent/child")
	_ = os.WriteFile("child.txt", []byte("child work\n"), 0644)
	childOrigTip := invoke(t, 0, "snap", "save", "child commit")["data"].(map[string]any)["id"].(string)

	// Amend main's s2 -> agent/child MUST auto-rebase onto amended tip!
	invoke(t, 0, "snap", "switch", "main")
	_ = os.WriteFile("base.txt", []byte("v2-amended\n"), 0644)
	amendRes := invoke(t, 0, "snap", "amend", "s2 amended")["data"].(map[string]any)
	amendedID := amendRes["id"].(string)
	if rebased, ok := amendRes["rebased_lanes"].([]any); !ok || len(rebased) != 1 || rebased[0].(string) != "agent/child" {
		t.Fatalf("expected agent/child to be auto-rebased on amend, got %v", amendRes["rebased_lanes"])
	}
	newChildTip := vcsBranchTip(".", "agent/child")
	if newChildTip == childOrigTip {
		t.Fatal("expected agent/child tip to change after rebase")
	}
	childSnap, err := vcsLoadSnapshot(".", newChildTip)
	if err != nil {
		t.Fatal(err)
	}
	if childSnap.Parent != amendedID {
		t.Fatalf("expected rebased child parent %s, got %s", amendedID, childSnap.Parent)
	}
	invoke(t, 0, "snap", "fsck")

	// Squash main's 2 snapshots -> agent/child MUST auto-rebase onto squashed tip!
	squashRes := invoke(t, 0, "snap", "squash", "2", "milestone 1-2")["data"].(map[string]any)
	squashedID := squashRes["id"].(string)
	if rebased, ok := squashRes["rebased_lanes"].([]any); !ok || len(rebased) != 1 || rebased[0].(string) != "agent/child" {
		t.Fatalf("expected agent/child to be auto-rebased on squash, got %v", squashRes["rebased_lanes"])
	}
	finalChildTip := vcsBranchTip(".", "agent/child")
	finalChildSnap, err := vcsLoadSnapshot(".", finalChildTip)
	if err != nil {
		t.Fatal(err)
	}
	if finalChildSnap.Parent != squashedID {
		t.Fatalf("expected rebased child parent %s after squash, got %s", squashedID, finalChildSnap.Parent)
	}
	invoke(t, 0, "snap", "fsck")
}

func TestVCSSparsePullAndTamperRejection(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "SparseSrc")
	_ = os.MkdirAll("docs", 0755)
	_ = os.MkdirAll("src", 0755)
	_ = os.WriteFile(filepath.Join("docs", "guide.md"), []byte("guide\n"), 0644)
	_ = os.WriteFile(filepath.Join("src", "app.go"), []byte("package main\n"), 0644)
	s1 := invoke(t, 0, "snap", "save", "init")["data"].(map[string]any)["id"].(string)

	rem := t.TempDir()
	invoke(t, 0, "snap", "remote", "add", "r", rem)
	invoke(t, 0, "snap", "push", "r", "main")

	// Sparse pull docs/ only into a fresh clone!
	cloneDir := t.TempDir()
	t.Chdir(cloneDir)
	invoke(t, 0, "init", "SparseClone")
	invoke(t, 0, "snap", "remote", "add", "r", rem)
	invoke(t, 0, "snap", "pull", "r", "main", "--no-apply", "--sparse", "docs/")
	if vcsBranchTip(".", "main") != "" {
		t.Fatal("fetch advanced active lane without applying")
	}
	invoke(t, 0, "snap", "pull", "r", "main", "--sparse", "docs/")
	if _, err := os.Stat(filepath.Join("docs", "guide.md")); err != nil {
		t.Fatalf("expected docs/guide.md to be materialized: %v", err)
	}
	if _, err := os.Stat(filepath.Join("src", "app.go")); !os.IsNotExist(err) {
		t.Fatal("expected src/app.go NOT to be materialized under --sparse docs/")
	}
	// Verify src/app.go blob was NOT even downloaded!
	srcSnap, _ := vcsLoadSnapshot(".", s1)
	srcHash := srcSnap.Tree["src/app.go"]
	if deleted := invoke(t, 0, "snap", "status")["data"].(map[string]any)["deleted"].([]any); len(deleted) > 0 {
		t.Fatal(deleted)
	}
	if err := os.WriteFile("docs/guide.md", []byte("local"), 0644); err != nil {
		t.Fatal(err)
	}
	invoke(t, 4, "snap", "pull", "r", "main", "--force")
	if got, _ := os.ReadFile("docs/guide.md"); string(got) != "local" {
		t.Fatal("overwrote local changes")
	}
	tree, err := vcsScanTree(".", true)
	if err != nil || tree["src/app.go"] != srcHash {
		t.Fatal("sparse save dropped hidden file", err)
	}
	if err := os.WriteFile("docs/guide.md", []byte("guide\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(vcsDir("."), "objects", srcHash[:2], srcHash[2:])); !os.IsNotExist(err) {
		t.Fatal("expected src/app.go blob not to be fetched under sparse pull")
	}

	// Tamper remote src/app.go blob -> full pull MUST fail SHA-256 verification (exit 7)!
	remBlob := filepath.Join(vcsDir(rem), "objects", srcHash[:2], srcHash[2:])
	raw, _ := os.ReadFile(remBlob)
	raw[len(raw)/2] ^= 0xff
	_ = os.WriteFile(remBlob, raw, 0600)
	invoke(t, 7, "snap", "pull", "r", "main", "--full")
}

func TestVCSGitStatusAndFromGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	t.Setenv("GIT_AUTHOR_NAME", "T")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "T")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")

	fixture(t)
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	_ = os.WriteFile(".gitignore", []byte("/.siltpm/\n"), 0644)
	_ = os.WriteFile("app.go", []byte("package main\n"), 0644)
	_ = os.WriteFile("run.sh", []byte("#!/bin/sh\necho ok\n"), 0755)
	runGit("add", "-A")
	runGit("update-index", "--chmod=+x", "run.sh")
	runGit("commit", "-m", "git seed commit")

	invoke(t, 0, "init", "ColocatedVCS")
	invoke(t, 3, "snap", "from-git", "HEAD", "--task", "T1")
	invoke(t, 0, "add", "Import seed")
	imp := invoke(t, 0, "snap", "from-git", "HEAD", "--task", "T1")["data"].(map[string]any)
	impID := imp["id"].(string)
	snap, err := vcsLoadSnapshot(".", impID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snap.Message, "git seed commit") {
		t.Fatalf("expected git subject in message, got %q", snap.Message)
	}
	if snap.Modes["run.sh"] != 0o755 {
		t.Fatalf("expected imported run.sh mode 0755, got %o", snap.Modes["run.sh"])
	}
	st := invoke(t, 0, "snap", "git-status")["data"].(map[string]any)
	if st["git_branch"].(string) != "main" || st["silt_tip"].(string) != impID {
		t.Fatalf("unexpected git-status output: %v", st)
	}
}

func TestVCSGCLockedConcurrency(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "GCRaceVCS")
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(2)
		go func(n int) {
			defer wg.Done()
			_ = os.WriteFile("file.txt", []byte(strings.Repeat("x", n+1)), 0644)
			_, _ = vcsCreateSnapshot(".", "main", "", "agent", "save")
		}(i)
		go func() {
			defer wg.Done()
			_ = vcsWithLock(".", func() error {
				_, _ = vcsListSnapshots(".", "", "", 0)
				return nil
			})
		}()
	}
	wg.Wait()
	invoke(t, 0, "snap", "fsck")
}
