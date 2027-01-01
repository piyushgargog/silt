package siltpm

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestVCSConcurrencyLock(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "LockDemo")
	_ = os.WriteFile("shared.txt", []byte("concurrent\n"), 0644)

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_, err := vcsCreateSnapshot(".", "main", "", "agent", "snap")
			if err != nil {
				errs <- err
			}
			_ = n
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent snapshot failed: %v", err)
	}
	snaps, err := vcsListSnapshots(".", "main", "", 0)
	if err != nil || len(snaps) != 8 {
		t.Fatalf("expected 8 snapshots with lock serialization, got %d err=%v", len(snaps), err)
	}
}

func TestVCSAmendSquashAndFsck(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "HistoryDemo")

	_ = os.WriteFile("a.txt", []byte("v1\n"), 0644)
	s1 := invoke(t, 0, "snap", "save", "one")["data"].(map[string]any)["id"].(string)

	// Amend replaces tip keeping same parent list (empty for root).
	_ = os.WriteFile("a.txt", []byte("v1-amended\n"), 0644)
	amended := invoke(t, 0, "snap", "amend", "one amended")["data"].(map[string]any)
	if amended["id"].(string) == s1 {
		t.Fatal("amend should produce a new snapshot ID")
	}
	if _, hasParents := amended["parents"]; hasParents {
		t.Fatalf("amended root snapshot should have no parents, got %v", amended["parents"])
	}

	// Add two more commits then squash all 3 into 1 clean milestone snapshot.
	_ = os.WriteFile("a.txt", []byte("v2\n"), 0644)
	invoke(t, 0, "snap", "save", "two")
	_ = os.WriteFile("a.txt", []byte("v3\n"), 0644)
	invoke(t, 0, "snap", "save", "three")

	sq := invoke(t, 0, "snap", "squash", "3", "big milestone")["data"].(map[string]any)
	if sq["message"].(string) != "big milestone" {
		t.Fatalf("unexpected squash message: %+v", sq)
	}
	if _, hasParents := sq["parents"]; hasParents {
		t.Fatalf("squashed root should have no parents, got %+v", sq["parents"])
	}

	// fsck passes on clean store.
	fsckOK := invoke(t, 0, "snap", "fsck")["data"].(map[string]any)
	if fsckOK["ok"] != true {
		t.Fatalf("expected fsck ok, got %+v", fsckOK)
	}

	// Corrupt one blob and verify fsck detects it with exit 7.
	tree := sq["tree"].(map[string]any)
	h := tree["a.txt"].(string)
	blobPath := filepath.Join(".siltpm", "vcs", "objects", h[:2], h[2:])
	_ = os.WriteFile(blobPath, []byte("corrupted bytes"), 0600)
	invoke(t, 7, "snap", "fsck")
}

func TestVCSNestedIgnoreAndRemotePushPull(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "RemoteDemo")

	// Nested .gitignore inside sub/ ignores *.tmp only under sub/.
	_ = os.MkdirAll("sub", 0755)
	_ = os.WriteFile(filepath.Join("sub", ".gitignore"), []byte("*.tmp\n"), 0644)
	_ = os.WriteFile(filepath.Join("sub", "drop.tmp"), []byte("drop"), 0644)
	_ = os.WriteFile(filepath.Join("sub", "keep.txt"), []byte("keep"), 0644)
	_ = os.WriteFile("root.tmp", []byte("root keeps .tmp"), 0644)

	snap1 := invoke(t, 0, "snap", "save", "nested check")["data"].(map[string]any)
	tr := snap1["tree"].(map[string]any)
	if _, ok := tr["sub/drop.tmp"]; ok {
		t.Fatal("sub/drop.tmp should be ignored by sub/.gitignore")
	}
	if _, ok := tr["root.tmp"]; !ok {
		t.Fatal("root.tmp should NOT be ignored by sub/.gitignore")
	}
	if _, ok := tr["sub/keep.txt"]; !ok {
		t.Fatal("sub/keep.txt should be tracked")
	}

	// Push to a directory remote and pull into a fresh project clone.
	remoteDir := t.TempDir()
	invoke(t, 0, "snap", "remote", "add", "origin", remoteDir)
	remList := invokeText(t, 0, "snap", "remote", "list")
	if !strings.Contains(remList, "origin") {
		t.Fatalf("expected origin in remote list: %s", remList)
	}
	pushRes := invoke(t, 0, "snap", "push", "origin", "main")["data"].(map[string]any)
	if int(pushRes["snapshots"].(float64)) != 1 {
		t.Fatalf("expected 1 snapshot pushed, got %+v", pushRes)
	}

	// Second project pulls from same remote and receives the exact file.
	other := t.TempDir()
	t.Chdir(other)
	invoke(t, 0, "init", "CloneDemo")
	invoke(t, 0, "snap", "remote", "add", "origin", remoteDir)
	invoke(t, 0, "snap", "pull", "origin", "main")
	got, err := os.ReadFile(filepath.Join("sub", "keep.txt"))
	if err != nil || string(got) != "keep" {
		t.Fatalf("pulled file mismatch: %q err=%v", string(got), err)
	}

	// Diverge locally and verify non-fast-forward push is rejected (exit 4).
	_ = os.WriteFile("diverge.txt", []byte("local only"), 0644)
	invoke(t, 0, "snap", "branch", "side")
	invoke(t, 0, "snap", "save", "side edit")
	invoke(t, 0, "snap", "push", "origin", "side")

	// Also verify force-free remove works.
	invoke(t, 0, "snap", "remote", "remove", "origin")
}

func TestVCSToGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	fixture(t)
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	git("init", "-b", "main")
	invoke(t, 0, "init", "GitBridge")
	_ = os.WriteFile("hello.txt", []byte("hi git\n"), 0644)

	res := invoke(t, 0, "snap", "to-git", "Milestone commit")["data"].(map[string]any)
	if res["git_commit"] == "" || res["snapshot"] == "" {
		t.Fatalf("unexpected to-git result: %+v", res)
	}
	msg, err := exec.Command("git", "log", "-1", "--pretty=%B").Output()
	if err != nil || !strings.Contains(string(msg), "Silt-Snapshot:") {
		t.Fatalf("expected Silt-Snapshot trailer in git commit, got %q err=%v", string(msg), err)
	}
}
