package siltpm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentVCSLifecycle(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "VCSDemo")
	invoke(t, 0, "add", "Write handler", "--priority", "high")

	if err := os.WriteFile("main.go", []byte("package main\nvar v = 1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	s1Env := invoke(t, 0, "snap", "save", "initial", "--task", "T1", "--agent", "claude")
	s1ID := s1Env["data"].(map[string]any)["id"].(string)

	st := invokeText(t, 0, "snap", "status")
	if !strings.Contains(st, "clean") {
		t.Fatalf("expected clean status, got:\n%s", st)
	}

	mem := invokeText(t, 0, "checkpoint", "--task", "T1")
	if !strings.Contains(mem, s1ID) {
		t.Fatalf("expected snapshot %s in task checkpoint:\n%s", s1ID, mem)
	}

	invoke(t, 0, "snap", "branch", "agent/T1")
	if err := os.WriteFile("main.go", []byte("package main\nvar v = 2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("extra.txt", []byte("new file\n"), 0644); err != nil {
		t.Fatal(err)
	}
	diffOut := invokeText(t, 0, "snap", "diff")
	if !strings.Contains(diffOut, "diff --git a/extra.txt b/extra.txt") || !strings.Contains(diffOut, "@@ ") || !strings.Contains(diffOut, "+var v = 2") {
		t.Fatalf("unexpected unified diff:\n%s", diffOut)
	}
	s2Env := invoke(t, 0, "snap", "save", "agent attempt", "--task", "T1", "--agent", "agy")
	s2ID := s2Env["data"].(map[string]any)["id"].(string)

	// Export git-compatible patch to file.
	patchPath := filepath.Join(t.TempDir(), "changes.patch")
	invoke(t, 0, "snap", "patch", s1ID, s2ID, "--out", patchPath)
	pb, err := os.ReadFile(patchPath)
	if err != nil || !strings.Contains(string(pb), "diff --git a/main.go b/main.go") {
		t.Fatalf("bad patch file: %q err=%v", string(pb), err)
	}

	logOut := invokeText(t, 0, "snap", "log", "--task", "T1")
	if !strings.Contains(logOut, s1ID) || !strings.Contains(logOut, s2ID) {
		t.Fatalf("expected both snapshots in task log:\n%s", logOut)
	}

	invoke(t, 0, "snap", "switch", "main")
	b, _ := os.ReadFile("main.go")
	if !strings.Contains(string(b), "var v = 1") {
		t.Fatalf("expected main.go restored to v=1, got %q", string(b))
	}
	if _, err := os.Stat("extra.txt"); !os.IsNotExist(err) {
		t.Fatal("expected extra.txt removed when switching back to main")
	}

	// Selective restore brings back only extra.txt without overwriting main.go.
	invoke(t, 0, "snap", "restore", s2ID, "--file", "extra.txt", "--yes")
	if _, err := os.Stat("extra.txt"); err != nil {
		t.Fatal("expected extra.txt restored selectively")
	}
	b, _ = os.ReadFile("main.go")
	if !strings.Contains(string(b), "var v = 1") {
		t.Fatal("selective restore must not touch main.go")
	}

	// Full restore requires --yes and saves safety snapshot.
	invoke(t, 5, "snap", "restore", s2ID)
	restEnv := invoke(t, 0, "snap", "restore", s2ID, "--yes")
	safetyID := restEnv["data"].(map[string]any)["safety_snapshot"].(string)
	if safetyID == "" {
		t.Fatal("expected safety_snapshot ID")
	}
	b, _ = os.ReadFile("main.go")
	if !strings.Contains(string(b), "var v = 2") {
		t.Fatalf("expected main.go restored to v=2, got %q", string(b))
	}
	invoke(t, 0, "snap", "restore", safetyID, "--yes")
	b, _ = os.ReadFile("main.go")
	if !strings.Contains(string(b), "var v = 1") {
		t.Fatalf("expected main.go undone back to v=1 via safety snapshot, got %q", string(b))
	}

	opLog := invokeText(t, 0, "snap", "oplog")
	if !strings.Contains(opLog, "restore") || !strings.Contains(opLog, "switch") {
		t.Fatalf("unexpected oplog:\n%s", opLog)
	}
}

func TestVCSIgnoreMergeCompressionAndGC(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "MergeDemo")

	// Ignore rules: *.log, build/, but keep !keep.log
	_ = os.WriteFile(".gitignore", []byte("*.log\n!keep.log\nbuild/\n"), 0644)
	_ = os.WriteFile("skip.log", []byte("ignore me"), 0644)
	_ = os.WriteFile("keep.log", []byte("keep me"), 0644)
	_ = os.MkdirAll("build", 0755)
	_ = os.WriteFile(filepath.Join("build", "out.bin"), []byte("compiled"), 0644)
	_ = os.WriteFile("notes.txt", []byte("line1\nline2\nline3\nline4\nline5\n"), 0644)

	baseEnv := invoke(t, 0, "snap", "save", "base")
	baseTree := baseEnv["data"].(map[string]any)["tree"].(map[string]any)
	if _, ok := baseTree["skip.log"]; ok {
		t.Fatal("skip.log should be ignored by .gitignore")
	}
	if _, ok := baseTree["build/out.bin"]; ok {
		t.Fatal("build/out.bin should be ignored by .gitignore")
	}
	if _, ok := baseTree["keep.log"]; !ok {
		t.Fatal("keep.log should be kept by negation rule")
	}

	// Verify blob on disk is gzip-compressed (magic bytes 0x1f 0x8b).
	noteHash := baseTree["notes.txt"].(string)
	blobPath := filepath.Join(".siltpm", "vcs", "objects", noteHash[:2], noteHash[2:])
	rawBlob, err := os.ReadFile(blobPath)
	if err != nil || len(rawBlob) < 2 || rawBlob[0] != 0x1f || rawBlob[1] != 0x8b {
		t.Fatalf("expected gzip-compressed blob, err=%v", err)
	}

	// Verify legacy raw uncompressed blob still reads transparently.
	fakeRaw := []byte("legacy uncompressed blob")
	legacyHash := digest(fakeRaw)
	legacyDir := filepath.Join(".siltpm", "vcs", "objects", legacyHash[:2])
	_ = os.MkdirAll(legacyDir, 0700)
	_ = os.WriteFile(filepath.Join(legacyDir, legacyHash[2:]), fakeRaw, 0600)
	gotLegacy, err := vcsReadBlob(".", legacyHash)
	if err != nil || string(gotLegacy) != string(fakeRaw) {
		t.Fatalf("legacy blob read failed: %q err=%v", gotLegacy, err)
	}

	// Clean 3-way merge of disjoint edits across main and agent/feat.
	invoke(t, 0, "snap", "branch", "agent/feat")
	_ = os.WriteFile("notes.txt", []byte("line1\nline2\nline3\nline4\nTHEIRS\n"), 0644)
	invoke(t, 0, "snap", "save", "edit end")

	invoke(t, 0, "snap", "switch", "main")
	_ = os.WriteFile("notes.txt", []byte("OURS\nline2\nline3\nline4\nline5\n"), 0644)
	invoke(t, 0, "snap", "save", "edit start")

	mergeEnv := invoke(t, 0, "snap", "merge", "agent/feat", "--agent", "claude")
	mergeData := mergeEnv["data"].(map[string]any)
	if len(mergeData["parents"].([]any)) != 2 {
		t.Fatalf("expected 2-parent merge snapshot, got %+v", mergeData["parents"])
	}
	mergedContent, _ := os.ReadFile("notes.txt")
	if !strings.Contains(string(mergedContent), "OURS") || !strings.Contains(string(mergedContent), "THEIRS") {
		t.Fatalf("3-way merge lost edits:\n%s", string(mergedContent))
	}

	// Conflicting 3-way merge inserts markers and returns exit 4.
	invoke(t, 0, "snap", "branch", "agent/conflict")
	_ = os.WriteFile("notes.txt", []byte("OURS\nline2\nCONFLICT_B\nline4\nTHEIRS\n"), 0644)
	invoke(t, 0, "snap", "save", "conflict B")

	invoke(t, 0, "snap", "switch", "main")
	_ = os.WriteFile("notes.txt", []byte("OURS\nline2\nCONFLICT_A\nline4\nTHEIRS\n"), 0644)
	invoke(t, 0, "snap", "save", "conflict A")

	invoke(t, 4, "snap", "merge", "agent/conflict")
	conflicted, _ := os.ReadFile("notes.txt")
	if !strings.Contains(string(conflicted), "<<<<<<< main") || !strings.Contains(string(conflicted), "CONFLICT_A") || !strings.Contains(string(conflicted), "CONFLICT_B") {
		t.Fatalf("expected conflict markers, got:\n%s", string(conflicted))
	}

	// GC removes orphan legacy blob while preserving live blobs.
	gcDry := invoke(t, 0, "snap", "gc", "--dry-run")["data"].(map[string]any)
	if int(gcDry["removed_blobs"].(float64)) < 1 {
		t.Fatalf("expected at least 1 orphan blob in dry-run, got %+v", gcDry)
	}
	gcRes := invoke(t, 0, "snap", "gc")["data"].(map[string]any)
	if int(gcRes["removed_blobs"].(float64)) < 1 {
		t.Fatalf("expected at least 1 orphan blob removed, got %+v", gcRes)
	}
	if _, err := os.Stat(filepath.Join(legacyDir, legacyHash[2:])); !os.IsNotExist(err) {
		t.Fatal("orphan blob should have been removed by gc")
	}
	if _, err := os.Stat(blobPath); err != nil {
		t.Fatal("live blob must be preserved by gc")
	}
}

func TestLCSDiffHandlesInsertion(t *testing.T) {
	before := []byte("a\nb\nc\nd\ne\n")
	after := []byte("inserted\na\nb\nc\nd\ne\n")
	d := vcsUnifiedDiff("f.txt", before, after, true)
	if !strings.Contains(d, "+inserted") || strings.Contains(d, "-a") {
		t.Fatalf("LCS diff should only mark inserted line, got:\n%s", d)
	}
}
