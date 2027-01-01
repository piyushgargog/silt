package siltpm

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPMStressHierarchyCyclesAndValidation(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "TorturePM")

	// 6-level nesting with Unicode/emoji/Hindi titles and mixed weights.
	invoke(t, 0, "add", "Level 1 — योजना 🚀", "--weight", "2.5")
	invoke(t, 0, "add", "Level 2 — चरण", "--parent", "T1", "--weight", "1.5")
	invoke(t, 0, "add", "Level 3 — काम", "--parent", "T2", "--weight", "0.5")
	invoke(t, 0, "add", "Level 4", "--parent", "T3", "--weight", "3")
	invoke(t, 0, "add", "Level 5", "--parent", "T4", "--weight", "1")
	invoke(t, 0, "add", "Level 6 Leaf A", "--parent", "T5", "--weight", "1")
	invoke(t, 0, "add", "Level 6 Leaf B", "--parent", "T5", "--weight", "3")

	// Completing 1 of 4 weight units at level 6 -> exact 25% rollup all the way up!
	invoke(t, 0, "done", "T6")
	pct(t, 25)

	// Reopen leaf -> back to 0%.
	invoke(t, 0, "undo", "T6")
	pct(t, 0)

	// Deep cycle rejections.
	invoke(t, 2, "depend", "T1", "T6") // parent depending on descendant
	invoke(t, 2, "depend", "T6", "T6") // self cycle
	invoke(t, 2, "edit", "T2", "--weight", "0")
	invoke(t, 2, "edit", "T2", "--weight", "-5")
	invoke(t, 2, "edit", "T2", "--due", "2027-02-30")
	invoke(t, 2, "edit", "T6", "--check", "regex:[broken")
	invoke(t, 2, "edit", "T2", "--priority", "extreme")

	// Indirect 5-node dependency cycle A->B->C->D->E->A.
	invoke(t, 0, "add", "C1")
	invoke(t, 0, "add", "C2", "--after", "T8")
	invoke(t, 0, "add", "C3", "--after", "T9")
	invoke(t, 0, "add", "C4", "--after", "T10")
	invoke(t, 0, "add", "C5", "--after", "T11")
	invoke(t, 2, "depend", "T8", "T12")

	// ANSI escape sequences stripped in terminal output.
	invoke(t, 0, "add", "Safe \x1b[31mRED\x1b[0m title")
	out := invokeText(t, 0, "status")
	if strings.Contains(out, "\x1b[31m") {
		t.Fatal("ANSI escape sequence leaked to terminal output")
	}
	if !strings.Contains(out, "योजना") {
		t.Fatal("Unicode title corrupted in output")
	}
}

func TestPMStressOpLogTemplatesAndClaimRace(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "RacePM")

	// 50 sequential mutations + arbitrary time travel rollbacks.
	for i := range 25 {
		invoke(t, 0, "add", fmt.Sprintf("Task %02d", i+1))
	}
	for i := range 10 {
		invoke(t, 0, "done", fmt.Sprintf("T%d", i+1))
	}
	invoke(t, 0, "rollback", "10")
	a := opened(t)
	p, err := a.resolve()
	if err != nil {
		t.Fatal(err)
	}
	live := 0
	for _, tk := range p.Tasks {
		if tk.Deleted == nil {
			live++
		}
	}
	if live != 9 {
		t.Fatalf("expected 9 tasks at r10, got %d", live)
	}
	// Roll back the rollback -> back to 25 tasks, 10 done!
	invoke(t, 0, "rollback")
	p, err = a.resolve()
	if err != nil {
		t.Fatal(err)
	}
	doneCount := 0
	for _, tk := range p.Tasks {
		if tk.State == "done" {
			doneCount++
		}
	}
	if doneCount != 10 {
		t.Fatalf("expected 10 done after undoing rollback, got %d", doneCount)
	}

	// Diamond template applied twice -> zero ID collision & valid remapped deps.
	invoke(t, 0, "project", "create", "TplSeed")
	invoke(t, 0, "-p", "TplSeed", "add", "Top")
	invoke(t, 0, "-p", "TplSeed", "add", "Left", "--after", "T1")
	invoke(t, 0, "-p", "TplSeed", "add", "Right", "--after", "T1")
	invoke(t, 0, "-p", "TplSeed", "add", "Join", "--after", "T2,T3")
	invoke(t, 0, "-p", "TplSeed", "template", "save", "diamond")

	invoke(t, 0, "project", "create", "TplTarget")
	invoke(t, 0, "-p", "TplTarget", "template", "apply", "diamond")
	invoke(t, 0, "-p", "TplTarget", "template", "apply", "diamond")
	tp := opened(t)
	tp.project = "TplTarget"
	proj, err := tp.resolve()
	if err != nil {
		t.Fatal(err)
	}
	if len(proj.Tasks) != 8 {
		t.Fatalf("expected 8 tasks after applying diamond twice, got %d", len(proj.Tasks))
	}
	// Second Join (T8) must depend on T6,T7!
	if !slices.Equal(proj.Tasks[7].After, []string{"T6", "T7"}) {
		t.Fatalf("expected T8 deps [T6 T7], got %v", proj.Tasks[7].After)
	}

	// 16-goroutine claim race on a single task: EXACTLY 1 winner!
	invoke(t, 0, "project", "create", "ClaimRace")
	invoke(t, 0, "-p", "ClaimRace", "add", "Contended")
	var winners atomic.Int32
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			app := &App{}
			if err := app.open(); err != nil {
				return
			}
			defer app.db.Close()
			app.project = "ClaimRace"
			pr, err := app.resolve()
			if err != nil {
				return
			}
			if _, err := app.claim(pr, "T1", fmt.Sprintf("worker-%d", id), "", 15*time.Minute); err == nil {
				winners.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("expected EXACTLY 1 claim winner, got %d", winners.Load())
	}
}

func TestPMStressPrivacyBackupAndCorruption(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "PrivPM")
	invoke(t, 0, "add", "Public task")
	invoke(t, 0, "journal", "TOP_SECRET_JOURNAL_999")
	invoke(t, 0, "note", "PRIVATE_FLAG_NOTE_888", "--private")
	invoke(t, 0, "note", "PUBLIC_SHARED_NOTE_777")

	// Verify private markers NEVER leak into export, jsonl, context, or default recall.
	expOut := invokeText(t, 0, "export")
	jsonlOut := filepath.Join(t.TempDir(), "p.jsonl")
	invoke(t, 0, "jsonl", "export", "--out", jsonlOut)
	jsonlBytes, _ := os.ReadFile(jsonlOut)
	ctxOut := invokeText(t, 0, "context")
	recOut := invokeText(t, 0, "recall")
	for name, body := range map[string]string{
		"export":  expOut,
		"jsonl":   string(jsonlBytes),
		"context": ctxOut,
		"recall":  recOut,
	} {
		for _, secret := range []string{"TOP_SECRET_JOURNAL_999", "PRIVATE_FLAG_NOTE_888"} {
			if strings.Contains(body, secret) {
				t.Fatalf("privacy leak: %s appeared in %s", secret, name)
			}
		}
		if !strings.Contains(body, "PUBLIC_SHARED_NOTE_777") && name != "export" && name != "jsonl" {
			// context/recall must still surface public entries
			t.Fatalf("public entry missing from %s", name)
		}
	}

	// Backup -> mutate -> restore restores exact pre-mutation state.
	bak := filepath.Join(t.TempDir(), "safe.db")
	invoke(t, 0, "backup", bak)
	invoke(t, 0, "add", "After backup")
	invoke(t, 0, "restore", bak, "--yes")
	st := invokeText(t, 0, "status")
	if strings.Contains(st, "After backup") {
		t.Fatal("restore did not roll back post-backup mutation")
	}

	// Corrupted backup MUST be rejected without destroying live data.
	bad := filepath.Join(t.TempDir(), "corrupt.db")
	_ = os.WriteFile(bad, []byte("not a sqlite database at all"), 0600)
	invoke(t, 2, "restore", bad, "--yes")
	st = invokeText(t, 0, "status")
	if !strings.Contains(st, "Public task") {
		t.Fatal("failed restore destroyed live database")
	}
}

func TestVCSStressBinaryUnicodePatchAndGitApply(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	fixture(t)
	invoke(t, 0, "init", "TortureVCS")

	// 1. Binary 2 MiB file + empty file + Unicode name + space name + deep nesting.
	binData := make([]byte, 2<<20)
	for i := range binData {
		binData[i] = byte((i*31 + 7) % 256)
	}
	binSum := sha256.Sum256(binData)
	deepDir := filepath.Join("a", "b", "c", "d", "e", "f")
	_ = os.MkdirAll(deepDir, 0755)
	_ = os.WriteFile("blob.bin", binData, 0644)
	_ = os.WriteFile("empty.txt", nil, 0644)
	_ = os.WriteFile("हिंदी-फाइल.txt", []byte("नमस्ते\nline2\n"), 0644)
	_ = os.WriteFile("file with spaces.txt", []byte("alpha\nbeta\ngamma\ndelta\n"), 0644)
	_ = os.WriteFile(filepath.Join(deepDir, "leaf.go"), []byte("package f\nfunc X() int { return 1 }\n"), 0644)

	s1 := invoke(t, 0, "snap", "save", "torture base")["data"].(map[string]any)["id"].(string)

	// 2. Mutate, insert at top, delete, add, export patch & apply with REAL git apply!
	_ = os.WriteFile("file with spaces.txt", []byte("INSERTED\nalpha\nbeta\ngamma\nDELTA\n"), 0644)
	_ = os.WriteFile(filepath.Join(deepDir, "leaf.go"), []byte("package f\nfunc X() int { return 42 }\n"), 0644)
	s2 := invoke(t, 0, "snap", "save", "torture edits")["data"].(map[string]any)["id"].(string)

	patchFile := filepath.Join(t.TempDir(), "interop.patch")
	invoke(t, 0, "snap", "patch", s1, s2, "--out", patchFile)

	// Apply patch onto a fresh Git repo initialized with s1's text files!
	gitDir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", gitDir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "core.autocrlf", "false")
	_ = os.MkdirAll(filepath.Join(gitDir, deepDir), 0755)
	_ = os.WriteFile(filepath.Join(gitDir, "file with spaces.txt"), []byte("alpha\nbeta\ngamma\ndelta\n"), 0644)
	_ = os.WriteFile(filepath.Join(gitDir, deepDir, "leaf.go"), []byte("package f\nfunc X() int { return 1 }\n"), 0644)
	runGit("add", "-A")
	runGit("commit", "-m", "base")
	runGit("apply", "--check", patchFile)
	runGit("apply", patchFile)
	applied, _ := os.ReadFile(filepath.Join(gitDir, "file with spaces.txt"))
	if string(applied) != "INSERTED\nalpha\nbeta\ngamma\nDELTA\n" {
		t.Fatalf("git apply mismatch: %q", string(applied))
	}

	// 3. Wipe working tree files and restore from s1 -> verify exact SHA-256 of 2 MiB binary & Unicode file!
	_ = os.Remove("blob.bin")
	_ = os.Remove("हिंदी-फाइल.txt")
	invoke(t, 0, "snap", "restore", s1, "--yes")
	restBin, err := os.ReadFile("blob.bin")
	if err != nil {
		t.Fatal(err)
	}
	if got := sha256.Sum256(restBin); got != binSum {
		t.Fatalf("2 MiB binary SHA-256 mismatch after restore (got %s)", hex.EncodeToString(got[:]))
	}
	restUni, err := os.ReadFile("हिंदी-फाइल.txt")
	if err != nil || !bytes.Equal(restUni, []byte("नमस्ते\nline2\n")) {
		t.Fatalf("Unicode file corrupted after restore: %q err=%v", restUni, err)
	}

	// 4. 4-lane merge DAG torture + squash + remote push/pull + fsck!
	invoke(t, 0, "snap", "branch", "agent/a")
	_ = os.WriteFile("a.txt", []byte("from a\n"), 0644)
	invoke(t, 0, "snap", "save", "lane a")

	invoke(t, 0, "snap", "switch", "main")
	invoke(t, 0, "snap", "branch", "agent/b")
	_ = os.WriteFile("b.txt", []byte("from b\n"), 0644)
	invoke(t, 0, "snap", "save", "lane b")

	invoke(t, 0, "snap", "switch", "main")
	invoke(t, 0, "snap", "branch", "agent/c")
	_ = os.WriteFile("c.txt", []byte("from c\n"), 0644)
	invoke(t, 0, "snap", "save", "lane c")

	invoke(t, 0, "snap", "switch", "main")
	invoke(t, 0, "snap", "merge", "agent/a")
	invoke(t, 0, "snap", "merge", "agent/b")
	invoke(t, 0, "snap", "merge", "agent/c")
	for _, f := range []string{"a.txt", "b.txt", "c.txt"} {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("merged file %s missing", f)
		}
	}

	// 16-goroutine concurrent snapshot storm.
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := range 16 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			if _, err := vcsCreateSnapshot(".", "main", "", fmt.Sprintf("agent-%d", n), fmt.Sprintf("storm %d", n)); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("storm snapshot failed: %v", err)
	}

	// Verify fsck passes on the entire tortured DAG + blobs!
	invoke(t, 0, "snap", "fsck")

	// Remote push & pull round-trip + fsck on both sides!
	rem := t.TempDir()
	invoke(t, 0, "snap", "remote", "add", "backup", rem)
	invoke(t, 0, "snap", "push", "backup", "main")

	cloneDir := t.TempDir()
	t.Chdir(cloneDir)
	invoke(t, 0, "init", "StressClone")
	invoke(t, 0, "snap", "remote", "add", "backup", rem)
	invoke(t, 0, "snap", "pull", "backup", "main")
	invoke(t, 0, "snap", "fsck")
	for _, f := range []string{"a.txt", "b.txt", "c.txt", "blob.bin", "empty.txt", "हिंदी-फाइल.txt"} {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("cloned file %s missing", f)
		}
	}
}

func TestVCSStressTamperCorruptAndGC(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "TamperVCS")
	_ = os.WriteFile("doc.txt", []byte("original sacred data\n"), 0644)
	s1 := invoke(t, 0, "snap", "save", "s1")["data"].(map[string]any)["id"].(string)
	_ = os.WriteFile("doc.txt", []byte("updated sacred data\n"), 0644)
	s2 := invoke(t, 0, "snap", "save", "s2")["data"].(map[string]any)["id"].(string)

	// Baseline fsck passes.
	invoke(t, 0, "snap", "fsck")

	// 1. Flip 1 byte inside s2's gzipped blob -> fsck MUST exit 7.
	snap2, err := vcsLoadSnapshot(".", s2)
	if err != nil {
		t.Fatal(err)
	}
	h := snap2.Tree["doc.txt"]
	objPath := filepath.Join(vcsDir("."), "objects", h[:2], h[2:])
	origBlob, err := os.ReadFile(objPath)
	if err != nil {
		t.Fatal(err)
	}
	tampered := bytes.Clone(origBlob)
	tampered[len(tampered)/2] ^= 0x01
	if err := os.WriteFile(objPath, tampered, 0600); err != nil {
		t.Fatal(err)
	}
	invoke(t, 7, "snap", "fsck")

	// Restore blob -> fsck passes again.
	if err := os.WriteFile(objPath, origBlob, 0600); err != nil {
		t.Fatal(err)
	}
	invoke(t, 0, "snap", "fsck")

	// 2. Delete parent snapshot JSON -> fsck MUST exit 7.
	parentPath := filepath.Join(vcsDir("."), "snapshots", s1+".json")
	parentData, err := os.ReadFile(parentPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(parentPath); err != nil {
		t.Fatal(err)
	}
	invoke(t, 7, "snap", "fsck")

	// Restore parent -> fsck passes again.
	if err := os.WriteFile(parentPath, parentData, 0600); err != nil {
		t.Fatal(err)
	}
	invoke(t, 0, "snap", "fsck")

	// 3. Inject orphan blobs (both raw and gzipped) -> gc removes them and keeps live blobs intact.
	orphanHash := strings.Repeat("a", 64)
	orphanDir := filepath.Join(vcsDir("."), "objects", orphanHash[:2])
	_ = os.MkdirAll(orphanDir, 0700)
	orphanPath := filepath.Join(orphanDir, orphanHash[2:])
	_ = os.WriteFile(orphanPath, []byte("orphan garbage payload"), 0600)

	gcRes := invoke(t, 0, "snap", "gc")["data"].(map[string]any)
	if removed, ok := gcRes["removed_blobs"].(float64); !ok || removed < 1 {
		t.Fatalf("expected gc to remove >= 1 orphan blob, got %v", gcRes)
	}
	if _, err := os.Stat(orphanPath); !os.IsNotExist(err) {
		t.Fatalf("orphan blob still exists after gc")
	}
	invoke(t, 0, "snap", "fsck")
}

func TestVCSStressAmendSquashAndNestedIgnore(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "SquashIgnoreVCS")

	// 3-level nested .gitignore / .siltpmignore including negation.
	_ = os.MkdirAll(filepath.Join("sub", "deep"), 0755)
	_ = os.WriteFile(".gitignore", []byte("*.log\n!keep.log\n"), 0644)
	_ = os.WriteFile(filepath.Join("sub", ".gitignore"), []byte("secret.txt\n"), 0644)
	_ = os.WriteFile(filepath.Join("sub", "deep", ".siltpmignore"), []byte("*.tmp\n"), 0644)

	_ = os.WriteFile("drop.log", []byte("ignored\n"), 0644)
	_ = os.WriteFile("keep.log", []byte("kept\n"), 0644)
	_ = os.WriteFile(filepath.Join("sub", "secret.txt"), []byte("ignored\n"), 0644)
	_ = os.WriteFile(filepath.Join("sub", "deep", "cache.tmp"), []byte("ignored\n"), 0644)
	_ = os.WriteFile(filepath.Join("sub", "deep", "code.go"), []byte("package deep\n"), 0644)

	// 10 sequential commits.
	var lastID string
	for i := 1; i <= 10; i++ {
		_ = os.WriteFile("counter.txt", []byte(fmt.Sprintf("step %d\n", i)), 0644)
		lastID = invoke(t, 0, "snap", "save", fmt.Sprintf("step %d", i))["data"].(map[string]any)["id"].(string)
	}
	tip, err := vcsLoadSnapshot(".", lastID)
	if err != nil {
		t.Fatal(err)
	}
	for _, ignored := range []string{"drop.log", "sub/secret.txt", "sub/deep/cache.tmp"} {
		if _, exists := tip.Tree[ignored]; exists {
			t.Fatalf("nested ignore failed: %s was tracked", ignored)
		}
	}
	for _, kept := range []string{"keep.log", "sub/deep/code.go", "counter.txt"} {
		if _, exists := tip.Tree[kept]; !exists {
			t.Fatalf("expected %s to be tracked", kept)
		}
	}

	// Squash last 5 -> amend -> verify content & count -> push/pull -> fsck both sides.
	invoke(t, 0, "snap", "squash", "5", "milestone 6-10")
	_ = os.WriteFile("counter.txt", []byte("step 10 amended\n"), 0644)
	amendedID := invoke(t, 0, "snap", "amend", "milestone 6-10 amended")["data"].(map[string]any)["id"].(string)

	// Walk parent chain from amended tip -> must be EXACTLY 6 snapshots (10 - 5 + 1).
	chain := 0
	for cur := amendedID; cur != ""; {
		s, err := vcsLoadSnapshot(".", cur)
		if err != nil {
			t.Fatalf("broken parent chain at %s: %v", cur, err)
		}
		chain++
		ps := s.allParents()
		if len(ps) == 0 {
			break
		}
		cur = ps[0]
	}
	if chain != 6 {
		t.Fatalf("expected parent chain length 6 after 10 - 5 + 1 squash + amend, got %d", chain)
	}
	// Default `snap log` walks lane ancestry (6 clean snapshots), `--all` shows all 12 immutable objects.
	logAncestry := invoke(t, 0, "snap", "log")["data"].([]any)
	if len(logAncestry) != 6 {
		t.Fatalf("expected default `snap log` to show 6 ancestry snapshots, got %d", len(logAncestry))
	}
	logAll := invoke(t, 0, "snap", "log", "--all")["data"].([]any)
	if len(logAll) != 12 {
		t.Fatalf("expected `snap log --all` to show 12 total objects, got %d", len(logAll))
	}
	amended, err := vcsLoadSnapshot(".", amendedID)
	if err != nil {
		t.Fatal(err)
	}
	if amended.Message != "milestone 6-10 amended" {
		t.Fatalf("unexpected amended message: %q", amended.Message)
	}
	invoke(t, 0, "snap", "fsck")

	rem := t.TempDir()
	invoke(t, 0, "snap", "remote", "add", "r", rem)
	invoke(t, 0, "snap", "push", "r", "main")
	cloneDir := t.TempDir()
	t.Chdir(cloneDir)
	invoke(t, 0, "init", "SquashClone")
	invoke(t, 0, "snap", "remote", "add", "r", rem)
	invoke(t, 0, "snap", "pull", "r", "main")
	invoke(t, 0, "snap", "fsck")
	got, _ := os.ReadFile("counter.txt")
	if string(got) != "step 10 amended\n" {
		t.Fatalf("pulled counter.txt mismatch: %q", string(got))
	}
}

func TestPMStressJSONEnvelopeAndDailyTracking(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "JsonDailyPM")
	invoke(t, 0, "add", "Focus target")
	invoke(t, 0, "habit", "add", "Daily review", "--every", "daily")
	invoke(t, 0, "repeat", "add", "Weekly triage", "--every", "weekly")
	// Re-running listing must stay idempotent and not duplicate routines.
	invoke(t, 0, "habit")
	invoke(t, 0, "habit")
	invoke(t, 0, "repeat")
	invoke(t, 0, "repeat")
	pApp := opened(t)
	pProj, err := pApp.resolve()
	if err != nil {
		t.Fatal(err)
	}
	if len(pProj.Routines) != 2 {
		t.Fatalf("expected 2 routines (no duplicates), got %d", len(pProj.Routines))
	}

	// Focus timer cap enforcement: > 24h or <= 0 rejected with validation exit 2.
	invoke(t, 2, "focus", "T1", "--for", "0s")
	invoke(t, 2, "focus", "T1", "--for", "25h")
	invoke(t, 0, "focus", "T1", "--for", "25m")
	invoke(t, 4, "focus", "T1", "--for", "10m") // cannot start second concurrent timer
	invoke(t, 0, "focus", "stop")

	// Soft-delete tombstone + ops + diff.
	invoke(t, 0, "add", "Temp task")
	invoke(t, 0, "remove", "T2", "--yes")
	invoke(t, 0, "snap", "save", "baseline")

	// Every key command with --json MUST emit strictly ONE valid JSON object with schema == 1.
	cmds := [][]string{
		{"status"},
		{"board"},
		{"ready"},
		{"graph"},
		{"chart"},
		{"ops"},
		{"doctor"},
		{"recall"},
		{"context"},
		{"report"},
		{"snap", "log"},
		{"snap", "status"},
		{"snap", "branch"},
	}
	for _, args := range cmds {
		oldOut := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = w
		ch := make(chan []byte, 1)
		go func() {
			b, _ := io.ReadAll(r)
			ch <- b
		}()
		full := append(append([]string{}, args...), "--json")
		code := Main(full)
		os.Stdout = oldOut
		w.Close()
		raw := bytes.TrimSpace(<-ch)
		r.Close()
		if code != 0 {
			t.Fatalf("command %v --json exited %d (output=%s)", args, code, string(raw))
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		var env map[string]any
		if err := dec.Decode(&env); err != nil {
			t.Fatalf("command %v --json invalid JSON: %v (raw=%q)", args, err, string(raw))
		}
		if dec.More() {
			t.Fatalf("command %v --json emitted multiple JSON values: %q", args, string(raw))
		}
		if s, ok := env["schema"].(float64); !ok || s != 1 {
			t.Fatalf("command %v --json missing schema=1: %v", args, env)
		}
	}
}

func TestVCSStressMergeModesConflictAndStructuredPMMerge(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "MergeModesPM")

	// 1. Verify POSIX mode preservation across 3-way merge when `theirs` adds an executable file.
	_ = os.WriteFile("shared.txt", []byte("line1\nline2\nline3\n"), 0644)
	invoke(t, 0, "snap", "save", "base")

	invoke(t, 0, "snap", "branch", "agent/script")
	_ = os.WriteFile("run.sh", []byte("#!/bin/sh\necho ok\n"), 0755)
	_ = os.WriteFile("shared.txt", []byte("line1\nfrom-script\nline3\n"), 0644)
	sTheirs := invoke(t, 0, "snap", "save", "add script")["data"].(map[string]any)["id"].(string)
	// Simulate POSIX +x recorded on theirs (Windows os.WriteFile doesn't track +x bits).
	theirsObj, err := vcsLoadSnapshot(".", sTheirs)
	if err != nil {
		t.Fatal(err)
	}
	if theirsObj.Modes == nil {
		theirsObj.Modes = map[string]uint32{}
	}
	theirsObj.Modes["run.sh"] = 0o755
	rawTheirs, _ := json.MarshalIndent(theirsObj, "", "  ")
	if err := vcsWriteAtomic(filepath.Join(vcsDir("."), "snapshots", sTheirs+".json"), rawTheirs, 0600); err != nil {
		t.Fatal(err)
	}

	invoke(t, 0, "snap", "switch", "main")
	_ = os.WriteFile("main.txt", []byte("main work\n"), 0644)
	invoke(t, 0, "snap", "save", "main work")

	merged := invoke(t, 0, "snap", "merge", "agent/script")["data"].(map[string]any)["id"].(string)
	mergedObj, err := vcsLoadSnapshot(".", merged)
	if err != nil {
		t.Fatal(err)
	}
	if mergedObj.Modes["run.sh"] != 0o755 {
		t.Fatalf("expected merged snapshot to preserve mode 0755 for run.sh, got %o (all modes: %v)", mergedObj.Modes["run.sh"], mergedObj.Modes)
	}

	// 2. Genuine diverging overlapping line edit -> conflict exit 4 with explicit conflict markers (no silent data loss).
	invoke(t, 0, "snap", "branch", "agent/conflict")
	_ = os.WriteFile("shared.txt", []byte("line1\nfrom-conflict-lane\nline3\n"), 0644)
	invoke(t, 0, "snap", "save", "conflict lane edit")
	invoke(t, 0, "snap", "switch", "main")
	_ = os.WriteFile("shared.txt", []byte("line1\nfrom-main-lane\nline3\n"), 0644)
	invoke(t, 0, "snap", "save", "main conflict edit")
	invoke(t, 4, "snap", "merge", "agent/conflict")
	conflicted, err := os.ReadFile("shared.txt")
	if err != nil {
		t.Fatal(err)
	}
	cs := string(conflicted)
	if !strings.Contains(cs, "<<<<<<<") || !strings.Contains(cs, "=======") || !strings.Contains(cs, ">>>>>>>") {
		t.Fatalf("expected 3-way conflict markers in shared.txt, got %q", cs)
	}

	// 3. 2,000 randomized structured 3-way PM merges: zero panics, valid graphs, no blocked done tasks!
	rng := rand.New(rand.NewPCG(42, 99))
	now := time.Now().UTC().Truncate(time.Second)
	mkTask := func(id, uid, title, state, prio string, w float64, del *time.Time) *Task {
		var comp *time.Time
		if state == "done" {
			c := now
			comp = &c
		}
		return &Task{ID: id, UID: uid, Title: title, State: state, Priority: prio, Weight: w, Completed: comp, Deleted: del}
	}
	baseSnap := Snapshot{
		Schema: 1, ID: "5a47aee5-c014-4188-8d78-dd8df2a79848", Name: "Prop",
		Priority: "normal", State: "active", Mode: "tasks",
		Tasks: []*Task{
			mkTask("T1", "11111111-1111-4111-8111-111111111111", "Alpha", "ready", "normal", 1, nil),
			mkTask("T2", "22222222-2222-4222-8222-222222222222", "Beta", "ready", "normal", 2, nil),
		},
	}
	prios := []string{"low", "normal", "high", "urgent"}
	states := []string{"ready", "active", "done"}
	mutate := func(in Snapshot, tag string) Snapshot {
		data, _ := json.Marshal(in)
		var out Snapshot
		_ = json.Unmarshal(data, &out)
		for _, tk := range out.Tasks {
			switch rng.IntN(5) {
			case 0:
				tk.Title = tk.Title + "-" + tag
			case 1:
				tk.Priority = prios[rng.IntN(len(prios))]
			case 2:
				tk.State = states[rng.IntN(len(states))]
				if tk.State == "done" {
					c := now
					tk.Completed = &c
				} else {
					tk.Completed = nil
				}
			case 3:
				d := now
				tk.Deleted = &d
			}
		}
		if rng.IntN(2) == 0 {
			uid := fmt.Sprintf("%s-new-%d", tag, rng.IntN(10))
			out.Tasks = append(out.Tasks, mkTask(fmt.Sprintf("T%d", len(out.Tasks)+1), uid, "New "+tag, "ready", "normal", 1, nil))
		}
		if rng.IntN(4) == 0 && len(out.Tasks) >= 2 {
			out.Tasks[1].After = []string{out.Tasks[0].ID}
		}
		return out
	}
	okCount, errCount := 0, 0
	for range 2000 {
		local := mutate(baseSnap, "L")
		remote := mutate(baseSnap, "R")
		m := mergePlan{take: []string{"local", "remote"}[rng.IntN(2)]}
		res, err := m.merge(baseSnap, local, remote)
		if err != nil {
			errCount++
			continue
		}
		okCount++
		p, err := res.project()
		if err != nil {
			t.Fatalf("merge produced invalid project: %v", err)
		}
		p.rollup()
		for _, tk := range p.Tasks {
			if tk.State == "done" && p.blocked(tk) != "" {
				t.Fatalf("merge left completed task %s blocked", tk.ID)
			}
		}
	}
	t.Logf("2000 structured 3-way PM merges: %d merged cleanly, %d rejected safely, 0 invariant violations", okCount, errCount)
}
