package siltpm

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRegexAndParentEdits(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "Demo")
	invoke(t, 2, "add", "bad", "--check", "regex:[")
	invoke(t, 0, "add", "First")
	invoke(t, 0, "add", "Second", "--parent", "T1", "--check", "regex:^GO [0-9]+$")
	invoke(t, 0, "edit", "T2", "--parent", "-")
	invoke(t, 0, "done", "T1")
	invoke(t, 7, "verify", "T2", "--answer", "GO")
	invoke(t, 0, "verify", "T2", "--answer", "GO 42")
	pct(t, 100)
}
func TestStaleApprovalDoesNotWrite(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "Demo")
	invoke(t, 0, "add", "Edit")
	if e := os.WriteFile("hello.txt", []byte("old"), 0600); e != nil {
		t.Fatal(e)
	}
	submit(t, "new")
	invoke(t, 0, "verify", "T1")
	a := &App{}
	if e := a.open(); e != nil {
		t.Fatal(e)
	}
	defer a.db.Close()
	p, e := a.resolve()
	if e != nil {
		t.Fatal(e)
	}
	r, e := a.run(p, p.task("T1"))
	if e != nil {
		t.Fatal(e)
	}
	invoke(t, 0, "reject", "T1")
	r.State = "approved"
	if e = a.save(p, "stale", r); e == nil {
		t.Fatal("stale approval succeeded")
	}
	if b, e := os.ReadFile("hello.txt"); e != nil || string(b) != "old" {
		t.Fatal("unexpected file update")
	}
}
func TestSnapshotAndLink(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "A")
	invoke(t, 0, "add", "One")
	invoke(t, 0, "export", "--out", "snapshot.json")
	invoke(t, 2, "export", "--out", "snapshot.json")
	if e := os.Mkdir("other", 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir(filepath.Join("other", ".siltpm"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join("other", ".siltpm", "project.json"), []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	t.Chdir("other")
	invoke(t, 3, "status")
	invoke(t, 2, "link", "--project", "A")
}
