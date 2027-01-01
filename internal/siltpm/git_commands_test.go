package siltpm

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestGitExchange(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	fixture(t)
	for _, key := range []string{"GIT_AUTHOR", "GIT_COMMITTER"} {
		t.Setenv(key+"_NAME", "Silt Test")
		t.Setenv(key+"_EMAIL", "test@example.invalid")
	}
	base, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(base, "origin.git")
	seed := filepath.Join(base, "seed")
	local := filepath.Join(base, "work tree")
	git := func(dir string, args ...string) string {
		t.Helper()
		out, e := gitExec(dir, gitNetworkTimeout, args...)
		if e != nil {
			t.Fatal(e)
		}
		return out
	}
	write := func(dir, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "readme"), []byte(value), 0644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(dir, value string) string {
		t.Helper()
		write(dir, value)
		git(dir, "add", "readme")
		git(dir, "commit", "-m", value)
		return git(dir, "rev-parse", "HEAD")
	}
	git(base, "init", "--bare", "-b", "main", remote)
	git(base, "init", "-b", "main", seed)
	first := commit(seed, "first")
	git(seed, "remote", "add", "origin", remote)
	git(seed, "push", "origin", "main")
	invoke(t, 0, "git", "clone", remote, "work tree", "--branch", "main")
	invoke(t, 4, "git", "clone", remote, "work tree")
	t.Chdir(local)
	if got := git(local, "status", "--porcelain"); got != "" {
		t.Fatal(got)
	}
	second := commit(seed, "second")
	git(seed, "push", "origin", "main")
	invoke(t, 0, "git", "fetch")
	if git(local, "rev-parse", "HEAD") != first || git(local, "rev-parse", "origin/main") != second {
		t.Fatal("fetch changed checkout or missed remote")
	}
	write(local, "dirty")
	invoke(t, 4, "git", "pull")
	if got, _ := os.ReadFile("readme"); string(got) != "dirty" {
		t.Fatal("local edit lost")
	}
	git(local, "restore", "readme")
	data := invoke(t, 0, "git", "pull")["data"].(map[string]any)
	for key, want := range map[string]string{"safety_snapshot": "first", "snapshot": "second"} {
		snap, err := vcsLoadSnapshot(local, data[key].(string))
		if err != nil {
			t.Fatal(err)
		}
		if got, e := vcsReadBlob(local, snap.Tree["readme"]); e != nil || string(got) != want {
			t.Fatalf("wrong %s", key)
		}
	}
	if data["git_commit"] != second {
		t.Fatal(data)
	}
	third := commit(local, "third")
	write(local, "uncommitted")
	invoke(t, 0, "git", "push")
	if git(remote, "rev-parse", "main") != third || git(local, "status", "--porcelain") == "" {
		t.Fatal("push changed local edits or pushed wrong commit")
	}
	git(local, "restore", "readme")
	fourth := commit(local, "fourth")
	invoke(t, 0, "git", "sync")
	if git(remote, "rev-parse", "main") != fourth {
		t.Fatal("sync missed outgoing commit")
	}
	git(seed, "pull", "--ff-only", "origin", "main")
	fifth := commit(seed, "fifth")
	git(seed, "push", "origin", "main")
	invoke(t, 0, "git", "sync")
	if git(local, "rev-parse", "HEAD") != fifth {
		t.Fatal("sync missed incoming commit")
	}
	before := git(local, "rev-parse", "HEAD")
	invoke(t, 0, "git", "sync")
	if git(local, "rev-parse", "HEAD") != before {
		t.Fatal("sync created a commit")
	}
	putTest(t, "independent", "local")
	git(local, "add", "independent")
	git(local, "commit", "-m", "local change")
	parent := git(local, "rev-parse", "HEAD")
	other := commit(seed, "independent upstream")
	git(seed, "push", "origin", "main")
	invoke(t, 4, "git", "pull")
	invoke(t, 0, "git", "pull", "--merge")
	if git(local, "rev-parse", "HEAD^1") != parent || git(local, "rev-parse", "HEAD^2") != other || git(remote, "rev-parse", "main") != other {
		t.Fatal("merge parents or remote changed unexpectedly")
	}
	left := commit(local, "left")
	right := commit(seed, "right")
	git(seed, "push", "origin", "main")
	invoke(t, 4, "git", "sync")
	invoke(t, 4, "git", "sync", "--merge")
	invoke(t, 6, "git", "push")
	if git(local, "rev-parse", "HEAD") != left || git(remote, "rev-parse", "main") != right {
		t.Fatal("overwrote divergence")
	}
	git(local, "checkout", "--detach")
	invoke(t, 4, "git", "push")
	invoke(t, 3, "git", "fetch", "--remote", "missing")
}
