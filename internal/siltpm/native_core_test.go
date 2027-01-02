package siltpm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativePatchApplyAndRollback(t *testing.T) {
	workspaceFixture(t)
	t.Setenv("PATH", t.TempDir()) // Zero git binary available.
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	putTest(t, "keep.txt", "alpha\nbeta\ngamma\n")
	putTest(t, "drop.txt", "bye\n")
	invoke(t, 0, "snap", "save", "base")
	baseID := vcsBranchTip(dir, "main")

	invoke(t, 0, "snap", "branch", "feat")
	invoke(t, 0, "snap", "switch", "feat")
	putTest(t, "keep.txt", "alpha\nBETA\ngamma\n")
	putTest(t, "added.sh", "#!/bin/sh\necho hi\n")
	_ = os.Chmod("added.sh", 0755)
	_ = os.Remove("drop.txt")
	invoke(t, 0, "snap", "save", "feat change")
	featID := vcsBranchTip(dir, "feat")

	patchDir := t.TempDir()
	fp := invoke(t, 0, "snap", "format-patch", baseID+".."+featID, "--out-dir", patchDir)["data"].(map[string]any)
	patchFile := fp["files"].([]any)[0].(string)

	// Apply pure-Go patch back onto a clean copy of base (no git binary).
	invoke(t, 0, "snap", "switch", "main")
	res := invoke(t, 0, "snap", "am", patchFile)["data"].(map[string]any)
	if len(res["applied"].([]any)) != 1 {
		t.Fatalf("expected 1 applied patch, got %+v", res)
	}
	gotKeep, _ := os.ReadFile("keep.txt")
	if string(gotKeep) != "alpha\nBETA\ngamma\n" {
		t.Fatalf("unexpected keep.txt after pure-Go apply: %q", string(gotKeep))
	}
	gotAdd, err := os.ReadFile("added.sh")
	if err != nil || string(gotAdd) != "#!/bin/sh\necho hi\n" {
		t.Fatalf("unexpected added.sh: %q (%v)", string(gotAdd), err)
	}
	if _, err := os.Stat("drop.txt"); !os.IsNotExist(err) {
		t.Fatalf("expected drop.txt deleted, err=%v", err)
	}

	// Transactional failure: context mismatch on second file leaves first file untouched.
	badPatch := strings.Join([]string{
		"diff --git a/keep.txt b/keep.txt",
		"--- a/keep.txt",
		"+++ b/keep.txt",
		"@@ -1,3 +1,3 @@",
		" alpha",
		"-BETA",
		"+SHOULD_NOT_WRITE",
		" gamma",
		"diff --git a/keep.txt b/keep.txt",
		"--- a/keep.txt",
		"+++ b/keep.txt",
		"@@ -1,3 +1,3 @@",
		" alpha",
		"-NONEXISTENT",
		"+FAIL",
		" gamma",
		"",
	}, "\n")
	badFile := filepath.Join(t.TempDir(), "bad.patch")
	if err := os.WriteFile(badFile, []byte(badPatch), 0644); err != nil {
		t.Fatal(err)
	}
	invoke(t, 4, "snap", "am", badFile)
	afterFail, _ := os.ReadFile("keep.txt")
	if string(afterFail) != "alpha\nBETA\ngamma\n" {
		t.Fatalf("transactional rollback failed; keep.txt mutated to %q", string(afterFail))
	}

	// Reject path traversal cleanly (vcsCheckPath exits 7).
	travPatch := "diff --git a/../escape.txt b/../escape.txt\nnew file mode 100644\n--- /dev/null\n+++ b/../escape.txt\n@@ -0,0 +1 @@\n+owned\n"
	travFile := filepath.Join(t.TempDir(), "trav.patch")
	_ = os.WriteFile(travFile, []byte(travPatch), 0644)
	invoke(t, 7, "snap", "am", travFile)

	// Reject binary patch with exit 2.
	binPatch := "diff --git a/x.bin b/x.bin\nindex 0000000..1111111\nGIT binary patch\nliteral 2\n"
	binFile := filepath.Join(t.TempDir(), "bin.patch")
	_ = os.WriteFile(binFile, []byte(binPatch), 0644)
	invoke(t, 2, "snap", "am", binFile)
}

func TestNativePublishHints(t *testing.T) {
	workspaceFixture(t)
	t.Setenv("PATH", t.TempDir())
	putTest(t, "a.txt", "hi\n")
	invoke(t, 0, "snap", "save", "init")

	// No .git and no Silt remote -> error points to native remote + --native.
	errRes := invoke(t, 3, "snap", "publish", "release")
	msg := errRes["error"].(map[string]any)["message"].(string)
	if !strings.Contains(msg, "--native") || !strings.Contains(msg, "snap remote add") {
		t.Fatalf("expected native publish hint without remote, got: %s", msg)
	}

	// Add native remote -> error points straight to --native --remote origin.
	remote := t.TempDir()
	invoke(t, 0, "snap", "remote", "add", "origin", remote)
	errRes2 := invoke(t, 3, "snap", "publish", "release")
	msg2 := errRes2["error"].(map[string]any)["message"].(string)
	if !strings.Contains(msg2, "--native --remote origin") {
		t.Fatalf("expected --native --remote origin hint, got: %s", msg2)
	}
}

func TestNativeEd25519KeygenSignVerify(t *testing.T) {
	workspaceFixture(t)
	t.Setenv("PATH", t.TempDir()) // Zero gpg, ssh-keygen, or git on PATH.
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	putTest(t, "code.go", "package p\n")
	invoke(t, 0, "snap", "save", "signed snap")
	snapID := vcsBranchTip(dir, "main")

	// Missing default key fails cleanly (exit 3, instructs keygen).
	invoke(t, 3, "snap", "sign")

	kg := invoke(t, 0, "snap", "keygen")["data"].(map[string]any)
	pubPath := kg["public_key"].(string)
	// Refuse overwrite without --force.
	invoke(t, 4, "snap", "keygen")
	// Generate a separate key for mismatch check.
	other := invoke(t, 0, "snap", "keygen", "--name", "other")["data"].(map[string]any)
	otherPub := other["public_key"].(string)

	sr := invoke(t, 0, "snap", "sign")["data"].(map[string]any)
	if sr["scheme"] != "ed25519" {
		t.Fatalf("expected ed25519 scheme, got %+v", sr)
	}
	sigPath := sr["sig"].(string)

	// Self-contained verify (reports trusted_key_checked: false).
	v1 := invoke(t, 0, "snap", "verify")["data"].(map[string]any)
	if v1["valid"] != true || v1["trusted_key_checked"] != false {
		t.Fatalf("unexpected verify result: %+v", v1)
	}
	// Verify pinned to expected public key.
	v2 := invoke(t, 0, "snap", "verify", "--pub", pubPath)["data"].(map[string]any)
	if v2["valid"] != true || v2["trusted_key_checked"] != true {
		t.Fatalf("unexpected trusted verify result: %+v", v2)
	}
	// Wrong public key fails loudly (exit 7).
	invoke(t, 7, "snap", "verify", "--pub", otherPub)

	// Pushing to a directory remote syncs .ed25519.sig cleanly.
	remote := t.TempDir()
	invoke(t, 0, "snap", "remote", "add", "origin", remote)
	invoke(t, 0, "snap", "push", "origin", "main")
	if _, err := os.Stat(filepath.Join(vcsDir(remote), "sigs", snapID+".ed25519.sig")); err != nil {
		t.Fatalf("expected synced ed25519 signature on remote: %v", err)
	}

	// Tampered signature fails verification (exit 7).
	raw, _ := os.ReadFile(sigPath)
	tampered := strings.Replace(string(raw), `"signature": "`, `"signature": "00`, 1)
	if len(tampered) > len(string(raw)) {
		tampered = strings.Replace(tampered, `"00`, `"`, 1)
	}
	tampered = strings.Replace(string(raw), snapID, strings.Repeat("a", 64), 1)
	_ = os.WriteFile(sigPath, []byte(tampered), 0600)
	invoke(t, 7, "snap", "verify")
}
