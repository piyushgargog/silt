package siltpm

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func invokeJSONString(t *testing.T, code int, args ...string) string {
	t.Helper()
	b, _ := json.Marshal(invoke(t, code, args...))
	return string(b)
}

func TestSnapshotAdvancedFeatures(t *testing.T) {
	workspaceFixture(t)
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	// Initial commit with compressible multi-line files.
	baseContent := strings.Repeat("func exampleLine() { return 42 }\n", 40)
	if err := os.WriteFile(filepath.Join(dir, "alpha.go"), []byte(baseContent), 0644); err != nil {
		t.Fatal(err)
	}
	invoke(t, 0, "snap", "save", "init alpha")
	s1ID := invoke(t, 0, "snap", "show")["data"].(map[string]any)["id"].(string)

	// Slightly modified file -> pack delta should compress well and read transparently after removing loose object.
	modContent := baseContent + "// added tail line\n"
	if err := os.WriteFile(filepath.Join(dir, "alpha.go"), []byte(modContent), 0644); err != nil {
		t.Fatal(err)
	}
	invoke(t, 0, "snap", "save", "modify alpha")
	packData := invoke(t, 0, "snap", "pack", "--verify", "--force")["data"].(map[string]any)
	if packData["blobs"].(float64) < 2 {
		t.Fatalf("expected >=2 packed blobs, got %+v", packData)
	}
	// Delete loose object and confirm transparent packfile read returns identical bytes.
	sum := sha256.Sum256([]byte(modContent))
	h := hex.EncodeToString(sum[:])
	_ = os.Remove(filepath.Join(vcsDir(dir), "objects", h[:2], h[2:]))
	got, err := vcsReadBlob(dir, h)
	if err != nil || string(got) != modContent {
		t.Fatalf("expected transparent pack read, err=%v len=%d", err, len(got))
	}

	// Exact rename detection + blame-follow.
	s2ID := vcsBranchTip(dir, "main")
	invoke(t, 0, "snap", "mv", "alpha.go", "beta.go")
	invoke(t, 0, "snap", "save", "rename alpha to beta")
	renRaw := invokeJSONString(t, 0, "snap", "renames", s2ID)
	if !strings.Contains(renRaw, "alpha.go") || !strings.Contains(renRaw, "beta.go") {
		t.Fatalf("expected rename output, got %s", renRaw)
	}
	bfRaw := invokeJSONString(t, 0, "snap", "blame-follow", "beta.go")
	if !strings.Contains(bfRaw, "alpha.go") && !strings.Contains(bfRaw, "beta.go") {
		t.Fatalf("expected blame-follow attribution, got %s", bfRaw)
	}

	// Reflog, clean, rm guard, lfs, fsmonitor.
	if !strings.Contains(invokeJSONString(t, 0, "snap", "reflog"), "HEAD@{0}") {
		t.Fatal("expected HEAD@{0} in reflog")
	}
	junk := filepath.Join(dir, "tmp-untracked.txt")
	_ = os.WriteFile(junk, []byte("junk"), 0644)
	cleanPreview := invokeJSONString(t, 0, "snap", "clean")
	if !strings.Contains(cleanPreview, "tmp-untracked.txt") {
		t.Fatalf("expected untracked preview, got %s", cleanPreview)
	}
	if _, err := os.Stat(junk); err != nil {
		t.Fatal("clean preview must not delete file")
	}
	invoke(t, 0, "snap", "clean", "--yes")
	if _, err := os.Stat(junk); !os.IsNotExist(err) {
		t.Fatal("clean --yes should delete untracked file")
	}
	invoke(t, 5, "snap", "rm", "beta.go")

	invoke(t, 0, "snap", "lfs", "track", "*.bin")
	if !strings.Contains(invokeJSONString(t, 0, "snap", "lfs", "list"), "*.bin") {
		t.Fatal("expected *.bin in lfs list")
	}
	invoke(t, 0, "snap", "fsmonitor", "enable")
	if !strings.Contains(invokeJSONString(t, 0, "snap", "fsmonitor", "status"), `"enabled":true`) {
		t.Fatal("expected fsmonitor enabled")
	}
	invoke(t, 0, "snap", "fsmonitor", "disable")

	// Worktree add, list, remove guard & removal.
	wtPath := filepath.Join(t.TempDir(), "wt-feature")
	invoke(t, 0, "snap", "worktree", "add", wtPath, "feat/wt")
	if !strings.Contains(invokeJSONString(t, 0, "snap", "worktree", "list"), "feat/wt") {
		t.Fatal("expected worktree in list")
	}
	invoke(t, 5, "snap", "worktree", "remove", wtPath)
	invoke(t, 0, "snap", "worktree", "remove", wtPath, "--yes")

	// Interactive rebase (reword).
	tipID := vcsBranchTip(dir, "main")
	invoke(t, 0, "snap", "rebase-i", s1ID, "--plan", "reword "+tipID+" reworded tip")
	rebased, err := vcsLoadSnapshot(dir, "main")
	if err != nil || rebased.Message != "reworded tip" {
		t.Fatalf("expected reworded tip, err=%v msg=%q", err, rebased.Message)
	}

	// format-patch.
	pdir := filepath.Join(t.TempDir(), "patches")
	invoke(t, 0, "snap", "format-patch", s1ID+"..main", "--out-dir", pdir)
	ents, _ := os.ReadDir(pdir)
	if len(ents) == 0 {
		t.Fatal("expected at least 1 formatted patch")
	}
}

func TestGitHubOpsAndWebhooks(t *testing.T) {
	workspaceFixture(t)

	// Fail-closed --yes guards on all remote mutations.
	invoke(t, 5, "gh", "pr", "review", "--approve")
	invoke(t, 5, "gh", "pr", "merge", "--squash")
	invoke(t, 5, "gh", "issue", "close", "1")
	invoke(t, 5, "gh", "issue", "reopen", "1")
	invoke(t, 5, "gh", "issue", "edit", "1", "--title", "x")
	invoke(t, 5, "gh", "run", "rerun", "123")
	invoke(t, 5, "gh", "workflow", "run", "ci.yml")
	invoke(t, 5, "gh", "gist", "create", "README.md")
	invoke(t, 5, "gh", "repo", "create", "myrepo")
	invoke(t, 5, "gh", "repo", "fork", "org/repo")
	invoke(t, 5, "gh", "secret", "set", "FOO")
	invoke(t, 5, "gh", "secret", "delete", "FOO")
	invoke(t, 5, "gh", "variable", "set", "BAR")
	invoke(t, 5, "gh", "variable", "delete", "BAR")

	// Closing issue extraction.
	nums := extractClosingIssues("Ship feature — Fixes #12, closes #34 and resolves #12")
	if len(nums) != 2 || nums[0] != 12 || nums[1] != 34 {
		t.Fatalf("unexpected closing issues: %v", nums)
	}

	// HMAC-SHA256 webhook verification (strict).
	body := []byte(`{"action":"opened","issue":{"number":42,"title":"Webhook bug"}}`)
	secret := "top-secret-key"
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	goodSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if !verifyGitHubSignature(body, secret, goodSig) {
		t.Fatal("expected valid HMAC signature to verify")
	}
	if verifyGitHubSignature(body, "wrong-secret", goodSig) {
		t.Fatal("expected wrong secret to fail verification")
	}
	if verifyGitHubSignature(append(body, ' '), secret, goodSig) {
		t.Fatal("expected tampered payload to fail verification")
	}

	// Webhook event sync: open issue -> close via merged PR -> ci.failed automation blocks task.
	a := opened(t)
	p, err := a.resolve()
	if err != nil {
		t.Fatal(err)
	}
	_, changed, err := applyGitHubWebhookEvent(p, "issues", body)
	if err != nil || !changed || len(p.Tasks) != 1 {
		t.Fatalf("expected issue open to create T1, err=%v changed=%v tasks=%d", err, changed, len(p.Tasks))
	}
	prPayload := []byte(`{"action":"closed","pull_request":{"merged":true,"title":"Fix #42","body":"Closes #42"}}`)
	_, changed, err = applyGitHubWebhookEvent(p, "pull_request", prPayload)
	if err != nil || !changed || p.Tasks[0].State != "done" {
		t.Fatalf("expected merged PR to close T1, err=%v state=%s", err, p.Tasks[0].State)
	}
	p.add("Deploy service")
	p.Automations = append(p.Automations, Automation{ID: "A1", Name: "Block on red CI", Event: "ci.failed", Action: "block", Target: "T2"})
	wfPayload := []byte(`{"action":"completed","workflow_run":{"conclusion":"failure","name":"CI"}}`)
	_, changed, err = applyGitHubWebhookEvent(p, "workflow_run", wfPayload)
	if err != nil || !changed || p.Tasks[1].State != "blocked" {
		t.Fatalf("expected ci.failed webhook to block T2, err=%v state=%s", err, p.Tasks[1].State)
	}
}

func TestPlanningAndAutomationFeatures(t *testing.T) {
	workspaceFixture(t)
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	// Sprint lifecycle + burndown + velocity.
	invoke(t, 0, "add", "Task A", "--assignee", "piyush", "--hours", "8", "--sprint", "S1", "--due", "2020-01-01")
	invoke(t, 0, "add", "Task B", "--assignee", "piyush", "--hours", "6", "--sprint", "S1")
	invoke(t, 0, "sprint", "create", "S1", "--start", "2027-01-01", "--end", "2027-01-10", "--goal", "Ship v0.2")
	invoke(t, 0, "sprint", "start", "S1")
	invoke(t, 0, "done", "T1")
	bd := invoke(t, 0, "sprint", "burndown", "S1")["data"].(map[string]any)
	if bd["tasks_done"].(float64) != 1 || bd["tasks"].(float64) != 2 {
		t.Fatalf("unexpected burndown: %+v", bd)
	}
	invoke(t, 0, "sprint", "close", "S1")
	spList := invoke(t, 0, "sprint", "list")["data"].(map[string]any)
	if spList["velocity_hours"].(float64) != 8 {
		t.Fatalf("expected rolling velocity 8, got %+v", spList)
	}

	// Custom fields + enum validation.
	invoke(t, 0, "field", "add", "tier", "--type", "enum", "--options", "p0,p1,p2")
	invoke(t, 0, "field", "set", "T2", "tier", "p0")
	invoke(t, 2, "field", "set", "T2", "tier", "invalid")

	// Custom workflow statuses + validation.
	invoke(t, 0, "workflow", "set", "backlog", "doing", "qa", "shipped")
	invoke(t, 0, "workflow", "move", "T2", "qa")
	invoke(t, 2, "workflow", "move", "T2", "bogus")

	// Automations + notifications + SLA breach check.
	invoke(t, 0, "automation", "add", "Alert CI", "--on", "ci.failed", "--do", "block", "--target", "T2")
	invoke(t, 0, "automation", "test", "ci.failed")
	invoke(t, 0, "notify", "send", "hello local")
	if !strings.Contains(invokeJSONString(t, 0, "notify", "list"), "hello local") {
		t.Fatal("expected local notification")
	}
	invoke(t, 0, "sla", "set", "T2", "--hours", "4")
	invoke(t, 0, "add", "Overdue SLA", "--assignee", "piyush", "--hours", "5", "--due", "2020-01-01")
	invoke(t, 0, "sla", "set", "T3", "--hours", "2")
	if !strings.Contains(invokeJSONString(t, 0, "sla", "check"), "Overdue SLA") {
		t.Fatal("expected SLA breach on T3")
	}

	// Attachments round-trip with SHA-256 verification.
	srcFile := filepath.Join(dir, "spec.txt")
	_ = os.WriteFile(srcFile, []byte("architecture spec bytes"), 0644)
	invoke(t, 0, "attach", "add", "T2", srcFile)
	outFile := filepath.Join(t.TempDir(), "spec-copy.txt")
	invoke(t, 0, "attach", "get", "T2", "spec.txt", "--out", outFile)
	got, _ := os.ReadFile(outFile)
	if string(got) != "architecture spec bytes" {
		t.Fatalf("unexpected attachment round-trip: %q", string(got))
	}

	// Linked Markdown docs + search.
	invoke(t, 0, "doc", "create", "auth-rfc", "--title", "Auth RFC", "--body", "Use OAuth2 PKCE tokens", "--task", "T2")
	if !strings.Contains(invokeJSONString(t, 0, "doc", "search", "PKCE"), "Auth RFC") {
		t.Fatal("expected doc search match")
	}

	// Saved views.
	invoke(t, 0, "view", "save", "my-sprint", "--sprint", "S1", "--assignee", "piyush")
	if !strings.Contains(invokeJSONString(t, 0, "view", "run", "my-sprint"), "Task A") {
		t.Fatal("expected saved view match")
	}

	// Billing rates + CSV export.
	invoke(t, 0, "billing", "rate", "piyush", "100")
	csvOut := invoke(t, 0, "billing", "export", "--format", "csv")["data"].(string)
	if !strings.Contains(csvOut, "task_id,title,assignee") || !strings.Contains(csvOut, "800.00") {
		t.Fatalf("unexpected CSV billing export: %s", csvOut)
	}

	// Automated resource leveling.
	invoke(t, 0, "add", "Peer Task", "--assignee", "alex", "--hours", "1")
	lvl := invoke(t, 0, "level", "--capacity", "6")["data"].(map[string]any)
	moves := lvl["moves"].([]any)
	if len(moves) == 0 {
		t.Fatalf("expected leveling move proposal, got %+v", lvl)
	}
	lvlApplied := invoke(t, 0, "level", "--capacity", "6", "--apply")["data"].(map[string]any)
	if lvlApplied["applied"] != true {
		t.Fatalf("expected applied=true, got %+v", lvlApplied)
	}
}
