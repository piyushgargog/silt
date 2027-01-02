package siltpm

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNativeMilestone(t *testing.T) {
	workspaceFixture(t)
	t.Setenv("PATH", t.TempDir())
	remote := t.TempDir()
	invoke(t, 0, "snap", "remote", "add", "origin", remote)
	putTest(t, ".siltpmattributes", "*.txt text eol=lf\n*.bin binary\n*.sh exec=on\n")
	putTest(t, ".siltpmignore", "*.local\n")
	putTest(t, "key.local", "hidden")
	putTest(t, "test.txt", "one\r\n")
	putTest(t, "raw.bin", "x\r\n")
	putTest(t, "run.sh", "echo hi")
	invoke(t, 0, "snap", "publish", "first", "--native", "--dry-run")
	if vcsBranchTip(remote, "main") != "" {
		t.Fatal("dry run published")
	}
	invoke(t, 0, "snap", "publish", "first", "--native")
	id := vcsBranchTip(remote, "main")
	snap, e := vcsLoadSnapshot(remote, id)
	if e != nil {
		t.Fatal(e)
	}
	if snap.Tree["key.local"] != "" || snap.Modes["run.sh"] != 0755 {
		t.Fatal(snap)
	}
	for name, want := range map[string]string{"test.txt": "one\n", "raw.bin": "x\r\n"} {
		b, e := vcsReadBlob(remote, snap.Tree[name])
		if e != nil || string(b) != want {
			t.Fatal(name, e)
		}
	}
	invoke(t, 0, "snap", "publish", "again", "--native")
	if vcsBranchTip(remote, "main") != id {
		t.Fatal("duplicated milestone")
	}
	if _, e := os.Stat(filepath.Join(".gitignore")); !os.IsNotExist(e) {
		t.Fatal("unexpected bridge metadata")
	}
	invoke(t, 0, "snap", "attributes", "run.sh")
	invoke(t, 2, "snap", "publish", "wrong", "--native", "--no-add")
}
