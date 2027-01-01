package siltpm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeTags(t *testing.T) {
	fixture(t)
	t.Setenv("SILTPM_HOME", t.TempDir())
	invoke(t, 0, "init", "tags")
	invoke(t, 3, "snap", "tag", "empty")
	write := func(v string) {
		if err := os.WriteFile("data", []byte(v), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("one")
	first := invoke(t, 0, "snap", "save", "init")["data"].(map[string]any)["id"].(string)
	write("dirty")
	if invoke(t, 0, "snap", "tag", "v1.0.0", "-m", "first release")["data"].(map[string]any)["snapshot"] != first {
		t.Fatal("tag captured dirty files")
	}
	invoke(t, 4, "snap", "tag", "v1.0.0")
	invoke(t, 4, "snap", "tag", "main")
	invoke(t, 4, "snap", "branch", "v1.0.0")
	for _, name := range []string{"../bad", "foo//bar", "HEAD", "x.lock", first, ".hidden", "a b"} {
		invoke(t, 2, "snap", "tag", name)
	}
	invoke(t, 3, "snap", "tag", "bad", "missing")
	write("two")
	invoke(t, 0, "snap", "amend", "updated")
	invoke(t, 0, "snap", "tag", "rc/v2")
	invoke(t, 0, "snap", "tag", "old", first)
	invoke(t, 0, "snap", "tag", "--force", "old", "rc/v2")
	invoke(t, 0, "snap", "tag", "-d", "old")
	invoke(t, 3, "snap", "tag", "-d", "old")
	invoke(t, 0, "snap", "gc")
	if !strings.Contains(invokeText(t, 0, "snap", "diff", "v1.0.0", "rc/v2"), "+two") {
		t.Fatal("tag diff failed")
	}
	remote := t.TempDir()
	invoke(t, 0, "snap", "remote", "add", "origin", remote)
	invoke(t, 0, "snap", "push", "--tags")
	if invoke(t, 0, "snap", "push", "--tags")["data"].(map[string]any)["tags"] != float64(0) {
		t.Fatal("not idempotent")
	}
	t.Chdir(t.TempDir())
	invoke(t, 0, "init", "other")
	invoke(t, 0, "snap", "remote", "add", "origin", remote)
	invoke(t, 0, "snap", "pull", "--tags")
	tags := invoke(t, 0, "snap", "tag", "--list")["data"].([]any)
	if len(tags) != 2 || tags[1].(map[string]any)["message"] != "first release" {
		t.Fatal(tags)
	}
	if _, e := os.Stat("data"); !os.IsNotExist(e) || vcsBranchTip(".", "main") != "" {
		t.Fatal("tag fetch changed checkout")
	}
	invoke(t, 0, "snap", "restore", "v1.0.0", "--yes")
	if got, _ := os.ReadFile("data"); string(got) != "one" {
		t.Fatal("bad restore")
	}
	invoke(t, 0, "snap", "tag", "v1.0.0", "rc/v2", "--force")
	invoke(t, 4, "snap", "push", "--tags")
	invoke(t, 4, "snap", "pull", "--tags")
	invoke(t, 0, "snap", "fsck")
	invoke(t, 0, "snap", "tag", "old", first)
	if err := os.Remove(filepath.Join(vcsDir("."), "snapshots", first+".json")); err != nil {
		t.Fatal(err)
	}
	invoke(t, 7, "snap", "fsck")
}
