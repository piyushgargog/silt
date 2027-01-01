package siltpm

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestVCSGitPatchRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	fixture(t)
	invoke(t, 0, "init", "patch")
	other := t.TempDir()
	write := func(dir, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	base := map[string]string{"gone": "", "fill": "", "empty": "abc", "line": "x\r\ny", "space name": "one\n"}
	base["asset.bin"] = "\x00\xffbefore"
	for name, body := range base {
		write(".", name, body)
		write(other, name, body)
	}
	invoke(t, 0, "snap", "save", "before")
	want := map[string]string{"new": "", "fill": "abc", "empty": "", "line": "x\r\ny\n", "space name": "two"}
	want["asset.bin"] = strings.Repeat("\x00\xffafter", 256)
	want["new.bin"] = "\x00\x01"
	for name, body := range want {
		write(".", name, body)
	}
	if err := os.Remove("gone"); err != nil {
		t.Fatal(err)
	}
	patch := filepath.Join(t.TempDir(), "out.patch")
	invoke(t, 0, "snap", "patch", "--out", patch)
	cmd := exec.Command("git", "-c", "core.autocrlf=false", "apply", patch)
	cmd.Dir = other
	if out, err := cmd.CombinedOutput(); err != nil {
		b, _ := os.ReadFile(patch)
		t.Fatalf("%v: %s\n%s", err, out, b)
	}
	for name, body := range want {
		if got, e := os.ReadFile(filepath.Join(other, name)); e != nil || string(got) != body {
			t.Fatalf("%s: got %q want %q %v", name, got, body, e)
		}
	}
	if _, err := os.Stat(filepath.Join(other, "gone")); !os.IsNotExist(err) {
		t.Fatal("empty file deletion lost")
	}
	cmd = exec.Command("git", "-c", "core.autocrlf=false", "apply", "--reverse", patch)
	cmd.Dir = other
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for name, body := range base {
		if got, e := os.ReadFile(filepath.Join(other, name)); e != nil || string(got) != body {
			t.Fatalf("reverse failed for %s", name)
		}
	}
}

func TestVCSCheckoutPreflight(t *testing.T) {
	root := t.TempDir()
	keep := filepath.Join(root, "keep")
	if err := os.WriteFile(keep, []byte("local"), 0644); err != nil {
		t.Fatal(err)
	}
	hash, err := vcsWriteBlob(root, []byte("wanted"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../escape", ".siltpm/state", ".git/config", "."} {
		if err := vcsApplyTreeWithModes(root, map[string]string{name: hash}, nil); err == nil {
			t.Fatal(name)
		}
	}
	if err := os.WriteFile(filepath.Join(vcsDir(root), "objects", hash[:2], hash[2:]), []byte("wrong"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{hash, strings.Repeat("0", 64)} {
		if err := vcsApplyTreeWithModes(root, map[string]string{"target": h}, nil); err == nil {
			t.Fatal("bad object accepted")
		}
	}
	if got, _ := os.ReadFile(keep); string(got) != "local" {
		t.Fatal("failed checkout removed existing files")
	}
}
