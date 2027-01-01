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
	// Save initial snapshot linked to T1 by agent claude.
	s1Env := invoke(t, 0, "snap", "save", "initial", "--task", "T1", "--agent", "claude")
	s1ID := s1Env["data"].(map[string]any)["id"].(string)

	// Verify status is clean right after snapshot.
	st := invokeText(t, 0, "snap", "status")
	if !strings.Contains(st, "clean") {
		t.Fatalf("expected clean status, got:\n%s", st)
	}

	// Verify checkpoint was auto-recorded on T1.
	mem := invokeText(t, 0, "checkpoint", "--task", "T1")
	if !strings.Contains(mem, s1ID) {
		t.Fatalf("expected snapshot %s in task checkpoint:\n%s", s1ID, mem)
	}

	// Branch into an agent lane and modify + add files.
	invoke(t, 0, "snap", "branch", "agent/T1")
	if err := os.WriteFile("main.go", []byte("package main\nvar v = 2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("extra.txt", []byte("new file\n"), 0644); err != nil {
		t.Fatal(err)
	}
	diffOut := invokeText(t, 0, "snap", "diff")
	if !strings.Contains(diffOut, "+ extra.txt") || !strings.Contains(diffOut, "~ main.go") || !strings.Contains(diffOut, "+ main.go:2: var v = 2") {
		t.Fatalf("unexpected diff:\n%s", diffOut)
	}
	s2Env := invoke(t, 0, "snap", "save", "agent attempt", "--task", "T1", "--agent", "agy")
	s2ID := s2Env["data"].(map[string]any)["id"].(string)

	// Log filtered by task returns both snapshots.
	logOut := invokeText(t, 0, "snap", "log", "--task", "T1")
	if !strings.Contains(logOut, s1ID) || !strings.Contains(logOut, s2ID) {
		t.Fatalf("expected both snapshots in task log:\n%s", logOut)
	}

	// Switching back to main restores main's files cleanly (and auto-saves agent/T1).
	invoke(t, 0, "snap", "switch", "main")
	b, _ := os.ReadFile("main.go")
	if !strings.Contains(string(b), "var v = 1") {
		t.Fatalf("expected main.go restored to v=1, got %q", string(b))
	}
	if _, err := os.Stat("extra.txt"); !os.IsNotExist(err) {
		t.Fatal("expected extra.txt removed when switching back to main")
	}

	// Restore requires --yes and auto-creates a safety snapshot.
	invoke(t, 5, "snap", "restore", s2ID)
	restEnv := invoke(t, 0, "snap", "restore", s2ID, "--yes")
	restData := restEnv["data"].(map[string]any)
	safetyID := restData["safety_snapshot"].(string)
	if safetyID == "" {
		t.Fatal("expected safety_snapshot ID")
	}
	b, _ = os.ReadFile("main.go")
	if !strings.Contains(string(b), "var v = 2") {
		t.Fatalf("expected main.go restored to v=2, got %q", string(b))
	}
	// Safety snapshot allows instant undo back to v=1!
	invoke(t, 0, "snap", "restore", safetyID, "--yes")
	b, _ = os.ReadFile("main.go")
	if !strings.Contains(string(b), "var v = 1") {
		t.Fatalf("expected main.go undone back to v=1 via safety snapshot, got %q", string(b))
	}

	// Internal .siltpm/vcs objects must never be overwritten or tracked as user files.
	if _, err := os.Stat(filepath.Join(".siltpm", "vcs", "oplog.jsonl")); err != nil {
		t.Fatal("expected oplog.jsonl to exist")
	}
	opLog := invokeText(t, 0, "snap", "oplog")
	if !strings.Contains(opLog, "restore") || !strings.Contains(opLog, "switch") {
		t.Fatalf("unexpected oplog:\n%s", opLog)
	}
}
