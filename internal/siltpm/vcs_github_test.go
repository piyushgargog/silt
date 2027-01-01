package siltpm

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestVCSPublishOneCommand(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	fixture(t)
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")
	bare := t.TempDir()
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return string(out)
	}
	runGit(bare, "init", "--bare", "-b", "main")
	runGit(".", "init", "-b", "main")
	runGit(".", "remote", "add", "origin", bare)

	invoke(t, 0, "init", "PublishDemo")
	_ = os.WriteFile(".gitignore", []byte("local/\n"), 0644)
	_ = os.WriteFile("app.go", []byte("package main\nfunc main() {}\n"), 0644)

	// Dry-run does not commit or push.
	dry := invoke(t, 0, "snap", "publish", "First release", "--dry-run")["data"].(map[string]any)
	if dry["dry_run"] != true || dry["branch"] != "main" {
		t.Fatalf("unexpected dry-run result: %+v", dry)
	}

	// Real one-command publish: snapshots, ignores .siltpm/, commits, and pushes to bare origin.
	res := invoke(t, 0, "snap", "publish", "First release")["data"].(map[string]any)
	if res["committed"] != true || res["git_commit"] == "" || res["snapshot"] == "" {
		t.Fatalf("unexpected publish result: %+v", res)
	}

	// Verify bare remote received commit with Silt-Snapshot trailer and NO .siltpm/ files.
	logMsg := runGit(bare, "log", "-1", "--pretty=%B", "main")
	if !strings.Contains(logMsg, "First release") || !strings.Contains(logMsg, "Silt-Snapshot:") {
		t.Fatalf("missing commit message/trailer on remote:\n%s", logMsg)
	}
	files := runGit(bare, "ls-tree", "-r", "--name-only", "main")
	if strings.Contains(files, ".siltpm") {
		t.Fatalf(".siltpm/ leaked into GitHub push:\n%s", files)
	}
	if !strings.Contains(files, "app.go") {
		t.Fatalf("app.go missing from pushed commit:\n%s", files)
	}

	// Calling publish again with a clean tree succeeds without an empty commit error.
	status := invoke(t, 0, "snap", "git-status")["data"].(map[string]any)
	if status["synced_with_latest"] != true || status["git_silt_snapshot"] != res["snapshot"] {
		t.Fatal(status)
	}
	res2 := invoke(t, 0, "snap", "to-git", "No-op push", "--push")["data"].(map[string]any)
	if res2["committed"] != false || res2["snapshot"] != res["snapshot"] {
		t.Fatalf("expected committed=false on clean tree, got %+v", res2)
	}
	if err := os.WriteFile("changed", []byte("new"), 0644); err != nil {
		t.Fatal(err)
	}
	invoke(t, 0, "snap", "publish", "Release branch", "--branch", "release/test")
	if runGit(bare, "rev-parse", "release/test") != runGit(".", "rev-parse", "HEAD") {
		t.Fatal("wrong branch published")
	}
	runGit(".", "add", "-f", ".siltpm/project.json")
	invoke(t, 4, "snap", "publish", "Refuse metadata", "--no-add")
	invoke(t, 4, "snap", "to-git", "Refuse metadata")
	runGit(".", "checkout", "--detach")
	invoke(t, 4, "snap", "publish", "Detached")
}
