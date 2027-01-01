package siltpm

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestTUIModelNavigationAndMutations(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "TUIDemo")
	invoke(t, 0, "add", "First task", "--priority", "high")
	invoke(t, 0, "add", "Second task")

	a := opened(t)
	p, err := a.resolve()
	if err != nil {
		t.Fatal(err)
	}
	m := newTUIModel(a, p)

	v := m.View()
	if !strings.Contains(v, "SILT · TUIDemo") || !strings.Contains(v, "First task") {
		t.Fatalf("unexpected initial TUI view:\n%s", v)
	}

	// Move down and mark second task done.
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	m = next.(tuiModel)
	if m.cursor != 1 {
		t.Fatalf("expected cursor 1, got %d", m.cursor)
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	m = next.(tuiModel)
	if m.selectedTask().State != "done" {
		t.Fatalf("expected T2 done, got %s", m.selectedTask().State)
	}

	// Switch to Board tab and verify DONE column shows T2.
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	m = next.(tuiModel)
	if !strings.Contains(m.View(), "DONE (1)") {
		t.Fatalf("expected DONE (1) in board tab:\n%s", m.View())
	}

	// Switch to Ready tab and verify only T1 remains ready.
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	m = next.(tuiModel)
	if !strings.Contains(m.View(), "First task") {
		t.Fatalf("expected First task in Ready tab:\n%s", m.View())
	}
}
