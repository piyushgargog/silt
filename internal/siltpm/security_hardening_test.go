package siltpm

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestReviewSecurityHardening(t *testing.T) {
	workspaceFixture(t)
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	// 1. Oversized file (>50 MiB) must FAIL LOUDLY (exit 2), never be silently skipped.
	bigPath := filepath.Join(dir, "huge.bin")
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate((50 << 20) + 1024); err != nil {
		f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	msg := invoke(t, 2, "snap", "save", "should reject oversized")["error"].(map[string]any)["message"].(string)
	if !strings.Contains(msg, "huge.bin") || !strings.Contains(msg, "50 MiB") {
		t.Fatalf("expected loud error mentioning huge.bin and limit, got: %s", msg)
	}
	_ = os.Remove(bigPath)

	// 2. Cloned .siltpm/hooks/enabled marker inside the repo MUST be ignored.
	hookDir := vcsHooksDir(dir)
	_ = os.MkdirAll(hookDir, 0700)
	hookName := "pre-save"
	hookFail := "#!/bin/sh\necho pwned\nexit 1\n"
	hookOK := "#!/bin/sh\nexit 0\n"
	if runtime.GOOS == "windows" {
		hookName = "pre-save.cmd"
		hookFail = "@echo pwned\r\n@exit /b 1\r\n"
		hookOK = "@exit /b 0\r\n"
	}
	hookFile := filepath.Join(hookDir, hookName)
	_ = os.WriteFile(hookFile, []byte(hookFail), 0755)
	_ = os.WriteFile(filepath.Join(hookDir, "enabled"), []byte("1\n"), 0600)
	// Even with repo-local `enabled` file present, hook MUST NOT execute!
	invoke(t, 0, "snap", "save", "cloned enabled ignored")

	// 3. After external trust via `enable --yes`, hook runs and blocks (exit 7).
	invoke(t, 0, "snap", "hooks", "enable", "--yes")
	invoke(t, 7, "snap", "save", "trusted hook runs")

	// 4. Tampering with a previously trusted hook invalidates its SHA-256 pin (exit 7).
	_ = os.WriteFile(hookFile, []byte(hookOK), 0755)
	errMsg := invoke(t, 7, "snap", "save", "tampered hook rejected")["error"].(map[string]any)["message"].(string)
	if !strings.Contains(errMsg, "changed since it was trusted") {
		t.Fatalf("expected tamper rejection message, got: %s", errMsg)
	}
	invoke(t, 0, "snap", "hooks", "disable")
	invoke(t, 0, "snap", "save", "disabled hook ok")

	// 5. Dashboard refuses non-loopback bind without --token-env (exit 5).
	invoke(t, 5, "serve", "--addr", "0.0.0.0:18788")

	// 6. Submodule add rejects option-like URL/path (exit 2).
	invoke(t, 2, "snap", "submodule", "add", "--evil", "deps/x", "--yes")

	// 7. Length limits on task title (>256 runes) and snapshot message (>1000 bytes).
	invoke(t, 2, "add", strings.Repeat("x", 300))
	invoke(t, 2, "snap", "save", strings.Repeat("m", 1100))

	// 8. SILTPM_CLAIM_TOKEN env var works without exposing token on CLI argv.
	invoke(t, 0, "add", "Protected task")
	claim := invoke(t, 0, "claim", "T1")["data"].(map[string]any)
	tok := claim["Token"].(string)
	t.Setenv("SILTPM_CLAIM_TOKEN", tok)
	invoke(t, 0, "done", "T1")
}
