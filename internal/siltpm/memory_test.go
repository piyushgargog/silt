package siltpm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPortableMemory(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "Site")
	invoke(t, 0, "add", "One", "--check", "keyboard")
	invoke(t, 0, "add", "Two")
	invoke(t, 0, "goal", "Make accessible")
	invoke(t, 0, "note", "hidden-only", "--private")
	invoke(t, 0, "journal", "hidden-only")
	invoke(t, 0, "decide", "Keep buttons", "--task", "T1")
	invoke(t, 0, "handoff", "Keyboard fails", "--task", "T1", "--next", "Fix tab order")
	invoke(t, 0, "checkpoint", "Other task", "--task", "T2")
	invoke(t, 0, "resource", "https://example.org")
	invoke(t, 2, "context", "T1", "--budget", "1")
	b, _ := json.Marshal(invoke(t, 0, "context", "T1"))
	if strings.Contains(string(b), "hidden-only") || strings.Contains(string(b), "Other task") || !strings.Contains(string(b), "tab order") {
		t.Fatal(string(b))
	}
	invoke(t, 0, "export", "--out", "snapshot.json")
	raw, err := os.ReadFile("snapshot.json")
	if err != nil || strings.Contains(string(raw), "hidden-only") || strings.Contains(string(raw), "Root") {
		t.Fatal("snapshot leaked local data")
	}
	old, _ := os.Getwd()
	t.Setenv("SILTPM_HOME", filepath.Join(t.TempDir(), "db"))
	t.Chdir(t.TempDir())
	snap := filepath.Join(old, "snapshot.json")
	invoke(t, 0, "import", snap)
	invoke(t, 3, "-p", "Site", "status")
	invoke(t, 0, "import", snap, "--yes")
	invoke(t, 0, "import", snap, "--yes")
	invoke(t, 0, "-p", "Site", "link")
	b, _ = json.Marshal(invoke(t, 0, "resume"))
	if !strings.Contains(string(b), "Fix tab order") {
		t.Fatal(string(b))
	}
	invoke(t, 0, "note", "New")
	invoke(t, 4, "import", snap, "--yes")
	if err = os.WriteFile("bad.json", []byte(strings.Replace(string(raw), "\"T1\"", "\"T7\"", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	invoke(t, 2, "import", "bad.json", "--yes")
}
