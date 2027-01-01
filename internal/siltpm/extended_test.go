package siltpm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func workspaceFixture(t *testing.T) {
	fixture(t)
	t.Setenv("SILTPM_HOME", t.TempDir())
	invoke(t, 0, "init", "portable")
}
func putTest(t *testing.T, file, body string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}
func checkTest(t *testing.T, file, body string) {
	t.Helper()
	got, e := os.ReadFile(file)
	if e != nil || string(got) != body {
		t.Fatalf("%s got %q want %q (%v)", file, got, body, e)
	}
}
func saveTest(t *testing.T, msg string) string {
	return invoke(t, 0, "snap", "save", msg)["data"].(map[string]any)["id"].(string)
}
func TestBundleFreshMachine(t *testing.T) {
	workspaceFixture(t)
	invoke(t, 0, "add", "ship")
	invoke(t, 0, "note", "private note", "--private", "--task", "T1")
	putTest(t, "file", "old")
	saveTest(t, "base")
	invoke(t, 0, "snap", "tag", "baseline")
	putTest(t, "file", "changed")
	tmp := t.TempDir()
	file := filepath.Join(tmp, "project.zip")
	invoke(t, 0, "bundle", "create", file)
	t.Setenv("SILTPM_HOME", t.TempDir())
	t.Chdir(tmp)
	invoke(t, 5, "bundle", "restore", file, "recovered")
	putTest(t, "bad", "truncated")
	invoke(t, 2, "bundle", "restore", "bad", "failed", "--yes")
	if _, err := os.Stat("failed"); !os.IsNotExist(err) {
		t.Fatal("partial checkout")
	}
	invoke(t, 0, "bundle", "restore", file, "recovered", "--yes")
	invoke(t, 4, "bundle", "restore", file, "recovered", "--yes")
	t.Chdir(filepath.Join(tmp, "recovered"))
	checkTest(t, "file", "changed")
	if !strings.Contains(invokeText(t, 0, "note", "--private"), "private note") {
		t.Fatal("private note lost")
	}
	invoke(t, 0, "snap", "fsck")
	invoke(t, 0, "snap", "restore", "baseline", "--yes")
	checkTest(t, "file", "old")
}
func TestReplayStashMerge(t *testing.T) {
	workspaceFixture(t)
	putTest(t, "a", "base")
	base := saveTest(t, "start")
	invoke(t, 0, "snap", "branch", "feature")
	putTest(t, "b", "side")
	side := saveTest(t, "side")
	invoke(t, 0, "snap", "switch", "main")
	putTest(t, "a", "new")
	main := saveTest(t, "main")
	invoke(t, 0, "snap", "cherry-pick", side)
	checkTest(t, "b", "side")
	invoke(t, 0, "snap", "revert", side)
	if _, err := os.Stat("b"); !os.IsNotExist(err) {
		t.Fatal("revert failed")
	}
	putTest(t, "a", "dirty")
	invoke(t, 0, "snap", "stash")
	checkTest(t, "a", "new")
	invoke(t, 0, "snap", "stash", "pop")
	checkTest(t, "a", "dirty")
	invoke(t, 4, "snap", "revert", main)
	putTest(t, "a", "new")
	if !strings.Contains(invokeText(t, 0, "snap", "blame", "a"), main) {
		t.Fatal("blame")
	}
	invoke(t, 0, "snap", "bisect", base, "main")
	invoke(t, 0, "snap", "switch", "feature")
	invoke(t, 0, "snap", "rebase", main, "--dry-run")
	invoke(t, 0, "snap", "rebase", main, "--yes")
	checkTest(t, "a", "new")
	checkTest(t, "b", "side")
	putTest(t, "a", "left")
	left := saveTest(t, "left")
	invoke(t, 0, "snap", "switch", "main")
	putTest(t, "a", "right")
	saveTest(t, "right")
	invoke(t, 4, "snap", "merge", "feature")
	invoke(t, 4, "snap", "save", "bad")
	putTest(t, "a", "resolved")
	id := saveTest(t, "resolved")
	snap, e := vcsLoadSnapshot(".", id)
	if e != nil || len(snap.Parents) != 2 || snap.Parents[1] != left {
		t.Fatal(snap, e)
	}
	invoke(t, 0, "snap", "fsck")
}
