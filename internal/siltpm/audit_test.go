package siltpm

import (
	tea "github.com/charmbracelet/bubbletea"
	"os"
	"testing"
)

func TestProjectStateGuards(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "audit")
	invoke(t, 0, "add", "work")
	invoke(t, 0, "add", "ship", "--after", "T1")
	invoke(t, 4, "complete")
	a := opened(t)
	p, err := a.resolve()
	if err != nil {
		t.Fatal(err)
	}
	m := newTUIModel(a, p)
	m.cursor = 1
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	if updated.(tuiModel).errMsg == "" {
		t.Fatal("TUI started blocked task")
	}
	invoke(t, 0, "complete", "--allow-open")
	for _, state := range []string{"completed", "archive", "pause", "plan"} {
		if state != "completed" {
			invoke(t, 0, state)
		}
		if invoke(t, 0, "next")["data"] != nil || len(invoke(t, 0, "ready")["data"].([]any)) != 0 {
			t.Fatal(state)
		}
		invoke(t, 4, "start", "T1")
		invoke(t, 4, "done", "T1")
	}
	invoke(t, 0, "reopen")
	invoke(t, 0, "done", "T1")
	invoke(t, 0, "done", "T2")
	invoke(t, 0, "complete")
}
func TestExistingBranchNeedsSwitch(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "lanes")
	invoke(t, 0, "snap", "save", "base")
	invoke(t, 0, "snap", "branch", "topic")
	if err := os.WriteFile("topic", []byte("work"), 0644); err != nil {
		t.Fatal(err)
	}
	invoke(t, 0, "snap", "save", "topic")
	invoke(t, 0, "snap", "switch", "main")
	invoke(t, 4, "snap", "branch", "topic")
	if lane, _ := vcsHead("."); lane != "main" {
		t.Fatal(lane)
	}
	invoke(t, 0, "snap", "switch", "topic")
	if b, _ := os.ReadFile("topic"); string(b) != "work" {
		t.Fatal("missing topic")
	}
}
