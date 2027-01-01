package siltpm

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEncryptedBundleAndCorruptRollback(t *testing.T) {
	workspaceFixture(t)
	invoke(t, 0, "add", "Secret roadmap")
	invoke(t, 0, "journal", "PRIVATE_BUNDLE_SECRET_42")
	putTest(t, "app.txt", "encrypted payload\n")
	saveTest(t, "base")

	t.Setenv("SILT_TEST_PW", "correct-horse-battery-staple")
	bundlePath := filepath.Join(t.TempDir(), "proj.silt.enc")
	invoke(t, 0, "bundle", "create", bundlePath, "--passphrase-env", "SILT_TEST_PW")

	// Raw file must NOT contain plaintext secret or ZIP magic.
	raw, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "PRIVATE_BUNDLE_SECRET_42") {
		t.Fatal("encrypted bundle leaked plaintext private journal")
	}

	// Missing passphrase -> exit 5.
	dstDir := filepath.Join(t.TempDir(), "restored")
	invoke(t, 5, "bundle", "restore", bundlePath, dstDir, "--yes")

	// Wrong passphrase -> exit 7, dstDir must NOT be created.
	t.Setenv("SILT_WRONG_PW", "nope")
	invoke(t, 7, "bundle", "restore", bundlePath, dstDir, "--yes", "--passphrase-env", "SILT_WRONG_PW")
	if _, err := os.Stat(dstDir); !os.IsNotExist(err) {
		t.Fatal("failed decrypt left partial directory behind")
	}

	// Tampered ciphertext byte -> exit 7, dstDir must NOT be created.
	tampered := filepath.Join(t.TempDir(), "bad.silt.enc")
	bad := append([]byte(nil), raw...)
	bad[len(bad)-4] ^= 0x55
	_ = os.WriteFile(tampered, bad, 0600)
	invoke(t, 7, "bundle", "restore", tampered, dstDir, "--yes", "--passphrase-env", "SILT_TEST_PW")
	if _, err := os.Stat(dstDir); !os.IsNotExist(err) {
		t.Fatal("tampered bundle left partial directory behind")
	}

	// Fresh SILTPM_HOME + right passphrase restores project, private journal & files cleanly.
	t.Setenv("SILTPM_HOME", t.TempDir())
	invoke(t, 0, "bundle", "restore", bundlePath, dstDir, "--yes", "--passphrase-env", "SILT_TEST_PW")
	gotFile, err := os.ReadFile(filepath.Join(dstDir, "app.txt"))
	if err != nil || string(gotFile) != "encrypted payload\n" {
		t.Fatalf("restored file mismatch: %q err=%v", gotFile, err)
	}
	t.Chdir(dstDir)
	rec := invokeText(t, 0, "recall", "--private")
	if !strings.Contains(rec, "PRIVATE_BUNDLE_SECRET_42") {
		t.Fatal("private journal missing after encrypted bundle restore")
	}
}

func TestStatefulBisectAndRun(t *testing.T) {
	workspaceFixture(t)
	var ids []string
	// s0, s1 = GOOD; s2, s3, s4 = BAD (regression introduced at s2!).
	for i := range 5 {
		content := "ok\n"
		if i >= 2 {
			content = "broken\n"
		}
		putTest(t, "state.txt", content)
		id := invoke(t, 0, "snap", "save", "step")["data"].(map[string]any)["id"].(string)
		ids = append(ids, id)
	}

	// Interactive stateful bisect: start -> check -> good/bad -> reset.
	invoke(t, 0, "snap", "bisect", "start", ids[0], ids[4])
	for range 5 {
		st := invoke(t, 0, "snap", "bisect", "status")["data"].(map[string]any)
		if len(st["candidates"].([]any)) <= 1 {
			break
		}
		b, _ := os.ReadFile("state.txt")
		if string(b) == "ok\n" {
			invoke(t, 0, "snap", "bisect", "good")
		} else {
			invoke(t, 0, "snap", "bisect", "bad")
		}
	}
	final := invoke(t, 0, "snap", "bisect", "status")["data"].(map[string]any)
	if final["current"].(string) != ids[2] {
		t.Fatalf("interactive bisect found %s, want %s", final["current"], ids[2])
	}
	invoke(t, 0, "snap", "bisect", "reset")
	checkTest(t, "state.txt", "broken\n")

	// Automated bisect run using a small cross-platform Go check script.
	checker := filepath.Join(t.TempDir(), "check.go")
	_ = os.WriteFile(checker, []byte(`package main
import ("os"; "strings")
func main() {
	b, _ := os.ReadFile("state.txt")
	if strings.Contains(string(b), "broken") { os.Exit(1) }
}
`), 0644)
	res := invoke(t, 0, "snap", "bisect", "run", "--good", ids[0], "--bad", ids[4], "--", "go", "run", checker)["data"].(map[string]any)
	if res["first_bad"].(string) != ids[2] {
		t.Fatalf("bisect run found %s, want %s", res["first_bad"], ids[2])
	}
	if res["restored"].(string) != ids[4] {
		t.Fatalf("bisect run did not restore original tip %s (got %s)", ids[4], res["restored"])
	}
}

func TestPortfolioOrchestrationSharedBudget(t *testing.T) {
	workspaceFixture(t)
	invoke(t, 0, "add", "Core API", "--hours", "4")
	invoke(t, 0, "policy", "--mode", "review", "--agent", "custom", "--jobs", "1")
	t.Setenv("SILTPM_CUSTOM_AGENT", `{"cmd":"go","args":["version"]}`)

	invoke(t, 0, "project", "create", "App")
	invoke(t, 0, "-p", "App", "add", "UI wiring", "--hours", "2")
	invoke(t, 0, "-p", "App", "depends-on", "T1", "portable", "T1")
	invoke(t, 0, "-p", "App", "policy", "--mode", "review", "--agent", "custom", "--jobs", "1")

	invoke(t, 0, "project", "create", "PausedProj")
	invoke(t, 0, "-p", "PausedProj", "add", "Ignore me")
	invoke(t, 0, "-p", "PausedProj", "policy", "--mode", "paused")

	// Preview portfolio dispatch: App/T1 blocked by portable/T1, PausedProj skipped.
	prev := invoke(t, 0, "orchestrate", "--portfolio", "--budget", "1")["data"].(map[string]any)
	skipped := prev["skipped_paused"].([]any)
	if len(skipped) != 1 || skipped[0].(string) != "PausedProj" {
		t.Fatalf("expected PausedProj to be skipped, got %v", skipped)
	}
	projects := prev["projects"].(map[string]any)
	workRep := projects["portable"].(map[string]any)
	if len(workRep["Ready"].([]any)) != 1 {
		t.Fatalf("expected portable/T1 ready, got %v", workRep)
	}
	appRep := projects["App"].(map[string]any)
	if len(appRep["Blocked"].([]any)) != 1 {
		t.Fatalf("expected App/T1 blocked by dependency, got %v", appRep)
	}
}

func TestReleaseManifestAndGitHubGuard(t *testing.T) {
	workspaceFixture(t)
	putTest(t, "app.txt", "release v1\n")
	saveTest(t, "release v1")
	invoke(t, 0, "release", "create", "v1.0.0")
	invoke(t, 0, "release", "approve", "v1.0.0")
	invoke(t, 0, "release", "publish", "v1.0.0")

	asset := filepath.Join(t.TempDir(), "siltpm.bin")
	payload := []byte("deterministic binary payload")
	_ = os.WriteFile(asset, payload, 0644)
	want := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(want[:])

	outFile := filepath.Join(t.TempDir(), "checksums.txt")
	m := invoke(t, 0, "release", "manifest", "v1.0.0", "--asset", asset, "--out", outFile)["data"].(map[string]any)
	if !strings.Contains(m["checksums"].(string), wantHex+"  siltpm.bin") {
		t.Fatalf("manifest missing expected SHA-256 %s: %v", wantHex, m["checksums"])
	}

	// GitHub release bridge fails closed without --yes (exit 5), previews cleanly with --dry-run.
	invoke(t, 5, "release", "github", "v1.0.0", "--asset", asset)
	dry := invoke(t, 0, "release", "github", "v1.0.0", "--asset", asset, "--dry-run")["data"].(map[string]any)
	if dry["dry_run"] != true {
		t.Fatalf("expected dry_run=true, got %v", dry)
	}
}
