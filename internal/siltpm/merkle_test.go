package siltpm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/piyushgargog/silt/internal/tagref"
)

func TestMerkleCommitAndTreeIntegrity(t *testing.T) {
	workspaceFixture(t)
	putTest(t, "a.go", "package main\nfunc A() {}\n")
	putTest(t, "b.go", "package main\nfunc B() {}\n")
	res := invoke(t, 0, "snap", "save", "merkle base", "--agent", "claude")["data"].(map[string]any)
	id := res["id"].(string)
	treeHash, ok := res["tree_hash"].(string)
	if len(id) != 64 || !tagref.IsSnapshot(id) {
		t.Fatalf("expected full 64-hex SHA-256 commit ID, got %q (len=%d)", id, len(id))
	}
	if !ok || len(treeHash) != 64 {
		t.Fatalf("expected full 64-hex Merkle tree_hash, got %q", treeHash)
	}

	// Deterministic tree/commit hashes independent of map insertion order.
	t1 := map[string]string{"a.go": "111", "b.go": "222"}
	t2 := map[string]string{"b.go": "222", "a.go": "111"}
	if vcsComputeTreeHash(t1, nil) != vcsComputeTreeHash(t2, nil) {
		t.Fatal("tree hash is not order-independent")
	}

	// Unique short hex prefix resolves seamlessly (git-style).
	putTest(t, "a.go", "package main\nfunc A() { println(1) }\n")
	id2 := invoke(t, 0, "snap", "save", "second")["data"].(map[string]any)["id"].(string)
	loaded, err := vcsLoadSnapshot(".", id[:10])
	if err != nil || loaded.ID != id {
		t.Fatalf("short prefix %s failed to resolve to %s: got %q err=%v", id[:10], id, loaded.ID, err)
	}
	invoke(t, 0, "snap", "diff", id[:10], id2[:10])
	invoke(t, 0, "snap", "fsck")

	// Tamper commit message -> fsck MUST exit 7!
	snapPath := filepath.Join(vcsDir("."), "snapshots", id+".json")
	orig, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	var obj vcsSnapshot
	if err := json.Unmarshal(orig, &obj); err != nil {
		t.Fatal(err)
	}
	tampered := obj
	tampered.Message = "forged commit message"
	badRaw, _ := json.Marshal(tampered)
	_ = os.WriteFile(snapPath, badRaw, 0600)
	invoke(t, 7, "snap", "fsck")

	// Tamper file mode -> fsck MUST exit 7!
	badMode := obj
	badMode.Modes = map[string]uint32{"a.go": 0o755}
	badModeRaw, _ := json.Marshal(badMode)
	_ = os.WriteFile(snapPath, badModeRaw, 0600)
	invoke(t, 7, "snap", "fsck")

	// Restore original -> fsck passes again.
	_ = os.WriteFile(snapPath, orig, 0600)
	invoke(t, 0, "snap", "fsck")

	// Legacy s<11-hex> snapshot remains accepted and passes fsck.
	legacyID := "s0123456789a"
	legacySnap := vcsSnapshot{
		ID: legacyID, Branch: "legacy", Message: "old", At: "2027-01-01T00:00:00Z", Tree: obj.Tree,
	}
	legRaw, _ := json.Marshal(legacySnap)
	_ = os.WriteFile(filepath.Join(vcsDir("."), "snapshots", legacyID+".json"), legRaw, 0600)
	invoke(t, 0, "snap", "fsck")
}
