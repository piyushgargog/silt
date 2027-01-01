package siltpm

import (
	"strings"
	"testing"
	"time"
)

func TestRemovedTasksStayHistorical(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "demo")
	invoke(t, 0, "add", "parent")
	invoke(t, 0, "add", "old", "--parent", "T1", "--milestone")
	invoke(t, 0, "note", "archive note", "--task", "T2")
	invoke(t, 0, "done", "T2")
	pct(t, 100)
	invoke(t, 0, "remove", "T2", "--yes")
	pct(t, 0)
	invoke(t, 3, "edit", "T2", "--title", "edited")
	invoke(t, 3, "add", "invalid", "--after", "T2")
	invoke(t, 3, "depend", "T1", "T2")
	invoke(t, 0, "template", "save", "clean")
	if len(invoke(t, 0, "template", "apply", "clean", "--dry-run")["data"].([]any)) != 1 {
		t.Fatal("template restored tombstone")
	}
	invoke(t, 0, "start", "T1")
	invoke(t, 0, "add", "child", "--parent", "T1")
	invoke(t, 0, "remove", "T3", "--yes")
	invoke(t, 0, "start", "T1")
	invoke(t, 0, "done", "T1")
	invoke(t, 0, "add", "dependent", "--after", "T1")
	invoke(t, 0, "done", "T4")
	invoke(t, 0, "remove", "T4", "--yes")
	invoke(t, 0, "undo", "T1")
	if strings.Contains(invokeText(t, 0, "graph"), "T4") {
		t.Fatal("ghost dependency")
	}
	invoke(t, 0, "remove", "T1", "--yes")
	a := opened(t)
	p, err := a.resolve()
	if err != nil {
		t.Fatal(err)
	}
	if stats := p.stats(time.Now(), 7); stats.Tasks != 0 || stats.Milestones != 0 {
		t.Fatal(stats)
	}
	s, err := snapshot(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.project(); err != nil {
		t.Fatal(err)
	}
}
