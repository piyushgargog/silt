package siltpm

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDeepStorageHooksAndSync(t *testing.T) {
	workspaceFixture(t)
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	// 1. SLPK2 rolling sliding-window delta with middle insertion + --prune.
	partA := strings.Repeat("alpha block 0123456789abcdef\n", 30)
	partB := strings.Repeat("omega block fedcba9876543210\n", 30)
	base := partA + partB
	target := partA + "INSERTED MIDDLE LINE!\n" + partB
	delta := encodeDeltaV2([]byte(base), []byte(target))
	rebuilt, err := decodeDeltaV2([]byte(base), delta)
	if err != nil || string(rebuilt) != target {
		t.Fatalf("SLPK2 delta round-trip mismatch: err=%v len=%d", err, len(rebuilt))
	}
	if len(delta) >= len(target)/2 {
		t.Fatalf("expected compact delta, got %d vs %d", len(delta), len(target))
	}

	_ = os.WriteFile(filepath.Join(dir, "doc.txt"), []byte(base), 0644)
	invoke(t, 0, "snap", "save", "base")
	_ = os.WriteFile(filepath.Join(dir, "doc.txt"), []byte(target), 0644)
	invoke(t, 0, "snap", "save", "middle edit")
	pack := invoke(t, 0, "snap", "pack", "--verify", "--prune", "--force")["data"].(map[string]any)
	if int(pack["pruned"].(float64)) < 1 {
		t.Fatalf("expected loose objects pruned, got %+v", pack)
	}
	sum := sha256.Sum256([]byte(target))
	h := hex.EncodeToString(sum[:])
	got, err := vcsReadBlob(dir, h)
	if err != nil || string(got) != target {
		t.Fatalf("expected pruned blob readable from SLPK2 pack, err=%v", err)
	}

	// 2. Commit-graph write & status.
	cg := invoke(t, 0, "snap", "commit-graph", "write")["data"].(map[string]any)
	if int(cg["nodes"].(float64)) < 2 {
		t.Fatalf("expected >=2 commit-graph nodes, got %+v", cg)
	}
	if !strings.Contains(invokeJSONString(t, 0, "snap", "commit-graph", "status"), `"present":true`) {
		t.Fatal("expected commit-graph present")
	}

	// 3. Worktree auto-redirect: VCS store resolves back to main root!
	wtDir := filepath.Join(t.TempDir(), "linked-wt")
	invoke(t, 0, "snap", "worktree", "add", wtDir, "feat/redirect")
	if filepath.Clean(vcsDir(wtDir)) != filepath.Clean(vcsDir(dir)) {
		t.Fatalf("expected worktree vcsDir %s == main %s", vcsDir(wtDir), vcsDir(dir))
	}
	wtHead, err := vcsHead(wtDir)
	if err != nil || wtHead != "feat/redirect" {
		t.Fatalf("expected worktree HEAD feat/redirect, err=%v got=%q", err, wtHead)
	}
	invoke(t, 0, "snap", "worktree", "remove", wtDir, "--yes")

	// 4. Shallow pull --depth 1 + signature sync + fsck stays green.
	sigDir := filepath.Join(vcsDir(dir), "sigs")
	_ = os.MkdirAll(sigDir, 0700)
	_ = os.WriteFile(filepath.Join(sigDir, "dummy.gpg.sig"), []byte("sig"), 0600)
	cloneDir := filepath.Join(t.TempDir(), "shallow-clone")
	_ = os.MkdirAll(cloneDir, 0755)
	if _, _, _, err := vcsCopyObjectsDepth(dir, cloneDir, vcsBranchTip(dir, "main"), nil, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(vcsDir(cloneDir), "sigs", "dummy.gpg.sig")); err != nil {
		t.Fatal("expected signature synced to shallow clone")
	}
	if rep, err := vcsRunFsck(cloneDir); err != nil {
		t.Fatalf("expected shallow clone fsck OK, err=%v rep=%+v", err, rep)
	}

	// 5. Submodule add --yes guard.
	invoke(t, 5, "snap", "submodule", "add", "https://example.com/lib.git", "deps/lib")

	// 6. LFS push & pull with SHA-256 verification (plus corrupt detection).
	binData := []byte("large-binary-asset-payload-1234567890")
	binSum := sha256.Sum256(binData)
	binHash := hex.EncodeToString(binSum[:])
	_ = os.WriteFile(filepath.Join(dir, "asset.bin"), binData, 0644)
	invoke(t, 0, "snap", "lfs", "track", "*.bin")
	lfsRemote := filepath.Join(t.TempDir(), "lfs-store")
	pushed := invoke(t, 0, "snap", "lfs", "push", "--remote", lfsRemote)["data"].(map[string]any)
	if int(pushed["pushed"].(float64)) != 1 {
		t.Fatalf("expected 1 pushed LFS object, got %+v", pushed)
	}
	outAsset := filepath.Join(t.TempDir(), "fetched.bin")
	invoke(t, 0, "snap", "lfs", "pull", binHash, "--remote", lfsRemote, "--out", outAsset)
	fetched, _ := os.ReadFile(outAsset)
	if !bytes.Equal(fetched, binData) {
		t.Fatal("fetched LFS asset mismatch")
	}
	_ = os.WriteFile(filepath.Join(lfsRemote, binHash), []byte("corrupted"), 0600)
	invoke(t, 7, "snap", "lfs", "pull", binHash, "--remote", lfsRemote)

	// 7. Opt-in hooks (--yes guard + non-zero pre-save blocks snapshot).
	invoke(t, 0, "snap", "hooks", "init")
	invoke(t, 5, "snap", "hooks", "enable")
	hookName := "pre-save"
	hookBody := "#!/bin/sh\necho blocked\nexit 1\n"
	if runtime.GOOS == "windows" {
		hookName = "pre-save.cmd"
		hookBody = "@echo blocked\r\n@exit /b 1\r\n"
	}
	_ = os.WriteFile(filepath.Join(vcsHooksDir(dir), hookName), []byte(hookBody), 0755)
	// Disabled by default -> save still succeeds.
	invoke(t, 0, "snap", "save", "hook disabled ok")
	// Enabled -> failing pre-save aborts with exit 7!
	invoke(t, 0, "snap", "hooks", "enable", "--yes")
	invoke(t, 7, "snap", "save", "should be blocked")
	invoke(t, 0, "snap", "hooks", "disable")

	// 8. Pure-Go direct .git/objects reader (zero git subprocess).
	content := []byte("hello pure go object reader\n")
	rawObj := append([]byte(fmt.Sprintf("blob %d\x00", len(content))), content...)
	sha := sha1.Sum(rawObj)
	shaHex := hex.EncodeToString(sha[:])
	objPath := filepath.Join(dir, ".git", "objects", shaHex[:2], shaHex[2:])
	_ = os.MkdirAll(filepath.Dir(objPath), 0755)
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write(rawObj)
	_ = zw.Close()
	_ = os.WriteFile(objPath, zbuf.Bytes(), 0644)
	objData := invoke(t, 0, "snap", "git-object", shaHex)["data"].(map[string]any)
	if objData["type"] != "blob" || objData["content"] != string(content) {
		t.Fatalf("unexpected direct git object read: %+v", objData)
	}
}
