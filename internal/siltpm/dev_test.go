package siltpm

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestDev(t *testing.T) {
	if _, e := exec.LookPath("git"); e != nil {
		t.Skip("git not installed")
	}
	fixture(t)
	git := func(args ...string) {
		if b, e := exec.Command("git", args...).CombinedOutput(); e != nil {
			t.Fatalf("%v %s", e, b)
		}
	}
	git("init", "-q")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "example")
	invoke(t, 0, "init", "P")
	invoke(t, 0, "add", "Review")
	invoke(t, 0, "repo", "attach", "T1", "HEAD")
	invoke(t, 0, "command", "add", "localtest", "--", "git", "--version")
	invoke(t, 0, "command", "run", "localtest")
	invoke(t, 0, "command", "run", "localtest", "--yes")
	invoke(t, 0, "release", "v0.1 candidate")
	if err := os.WriteFile("dirty.txt", []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	rs := invoke(t, 0, "repo")["data"].([]any)
	if rs[0].(map[string]any)["Changes"].(float64) < 1 {
		t.Fatal(rs)
	}
	raw, _ := json.Marshal(invoke(t, 0, "export"))
	if strings.Contains(string(raw), "localtest") || !strings.Contains(string(raw), "Git main") {
		t.Fatal(string(raw))
	}
}
