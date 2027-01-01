package siltpm

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckoutInterrupted(t *testing.T) {
	if os.Getenv("SILT_TEST_CRASH") == "checkout" {
		err := vcsWithLock(".", func() error {
			h, err := vcsWriteBlob(".", []byte("new"))
			if err != nil {
				return err
			}
			j, err := prepareCheckout(".", map[string]string{"a": h, "b": h}, nil)
			if err != nil {
				return err
			}
			c := j.Changes[0]
			if err := applyEntry(".", c.Path, c.After, j.Pins); err != nil {
				return err
			}
			os.Exit(42)
			return nil
		})
		t.Fatal(err)
	}
	fixture(t)
	invoke(t, 0, "init", "crash")
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("a", "before")
	write("b", "before")
	invoke(t, 0, "snap", "save", "start")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestCheckoutInterrupted$")
	cmd.Env = append(os.Environ(), "SILT_TEST_CRASH=checkout")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 42 {
		t.Fatalf("crash helper: %v %s", err, out)
	}
	check := func(name, want string) {
		t.Helper()
		if got, err := os.ReadFile(name); err != nil || string(got) != want {
			t.Fatalf("%s: %q %v", name, got, err)
		}
	}
	check("a", "new")
	check("b", "before")
	if invoke(t, 0, "snap", "recover")["data"].(map[string]any)["pending"] != true {
		t.Fatal("missing journal")
	}
	invoke(t, 4, "snap", "save", "partial")
	invoke(t, 4, "snap", "gc")
	write("a", "other agent")
	invoke(t, 4, "snap", "recover", "--yes")
	check("a", "other agent")
	write("a", "new")
	invoke(t, 0, "snap", "recover", "--yes")
	check("a", "before")
	check("b", "before")
	if invoke(t, 0, "snap", "recover", "--yes")["data"].(map[string]any)["pending"] != false {
		t.Fatal("not idempotent")
	}
	h, err := vcsWriteBlob(".", []byte("new"))
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("failed metadata update")
	err = checkout(".", map[string]string{"a": h, "created": h}, nil, func() error {
		if err := vcsSetBranchTip(".", "main", "partial"); err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	check("a", "before")
	check("b", "before")
	if _, err := os.Stat("created"); !os.IsNotExist(err) || vcsBranchTip(".", "main") == "partial" {
		t.Fatal("rollback incomplete")
	}
}

func TestGitSpecialEntries(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires Git")
	}
	fixture(t)
	t.Setenv("SILTPM_HOME", t.TempDir())
	for _, key := range []string{"GIT_AUTHOR", "GIT_COMMITTER"} {
		t.Setenv(key+"_NAME", "Silt Test")
		t.Setenv(key+"_EMAIL", "test@example.invalid")
	}
	git := func(input string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("", "init", "-b", "main")
	git("", "commit", "--allow-empty", "-m", "base")
	pin := git("", "rev-parse", "HEAD")
	link := git("dest", "hash-object", "-w", "--stdin")
	git("", "update-index", "--add", "--cacheinfo", "120000,"+link+",alias")
	git("", "update-index", "--add", "--cacheinfo", "160000,"+pin+",mod")
	git("", "commit", "-m", "links")
	invoke(t, 0, "init", "links")
	first := invoke(t, 0, "snap", "from-git", "HEAD~")["data"].(map[string]any)["id"].(string)
	id := invoke(t, 0, "snap", "from-git")["data"].(map[string]any)["id"].(string)
	snap, err := vcsLoadSnapshot(".", id)
	if err != nil || snap.Modes["alias"] != gitSymlink || snap.Modes["mod"] != gitLink {
		t.Fatal(snap, err)
	}
	patch := filepath.Join(t.TempDir(), "links.patch")
	invoke(t, 0, "snap", "patch", first, id, "--out", patch)
	git("", "read-tree", "HEAD~")
	git("", "apply", "--cached", patch)
	if git("", "write-tree") != git("", "rev-parse", "HEAD^{tree}") {
		t.Fatal("special entries changed on patch round trip")
	}
	invoke(t, 0, "snap", "restore", id, "--file", "mod", "--yes")
	if info, e := os.Stat("mod"); e != nil || !info.IsDir() {
		t.Fatal("missing submodule placeholder")
	}
	git("", "read-tree", "HEAD~")
	if err := ensureSiltIgnored("."); err != nil {
		t.Fatal(err)
	}
	if err := gitStageProject("."); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(git("", "ls-files", "--stage", "mod"), "160000 "+pin) {
		t.Fatal("lost gitlink while staging")
	}
	if err := os.Symlink("dest", "probe"); err == nil {
		if e := os.Remove("probe"); e != nil {
			t.Fatal(e)
		}
		invoke(t, 0, "snap", "restore", id, "--file", "alias", "--yes")
		if dest, e := os.Readlink("alias"); e != nil || dest != "dest" {
			t.Fatal(dest, e)
		}
	}
	saved := invoke(t, 0, "snap", "save", "check")["data"].(map[string]any)["id"].(string)
	after, e := vcsLoadSnapshot(".", saved)
	if e != nil || after.Tree["mod"] != snap.Tree["mod"] || after.Modes["mod"] != gitLink {
		t.Fatal(after, e)
	}
	if err := os.WriteFile("mod/keep", []byte("keep"), 0644); err != nil {
		t.Fatal(err)
	}
	invoke(t, 4, "snap", "restore", first, "--yes")
	if b, _ := os.ReadFile("mod/keep"); string(b) != "keep" {
		t.Fatal("submodule content lost")
	}
}

func TestUnsafeLinkRefused(t *testing.T) {
	root := t.TempDir()
	for _, dest := range []string{"../outside", "/absolute", ".siltpm/project.json", ".git/config"} {
		h, err := vcsWriteBlob(root, []byte(dest))
		if err != nil {
			t.Fatal(err)
		}
		if err = vcsApplyTreeWithModes(root, map[string]string{"link": h}, map[string]uint32{"link": gitSymlink}); err == nil {
			t.Fatal(dest)
		}
	}
}

func TestSymlinkDoesNotSupplyIgnoreRules(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	rules := filepath.Join(outside, "rules")
	if err := os.WriteFile(rules, []byte("visible\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rules, filepath.Join(root, ".gitignore")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "visible"), []byte("keep"), 0644); err != nil {
		t.Fatal(err)
	}
	tree, modes, err := vcsDiskTree(root, true)
	if err != nil || tree["visible"] == "" || modes[".gitignore"] != gitSymlink {
		t.Fatal(tree, modes, err)
	}
	for _, dest := range []string{"linked/rules", "linked/../other", "alias"} {
		h, err := vcsWriteBlob(root, []byte(dest))
		if err != nil {
			t.Fatal(err)
		}
		if err := checkEntry(root, "alias", checkoutFile{h, gitSymlink}); err == nil {
			t.Fatal(dest)
		}
	}
}
