package siltpm

import (
	"strings"
	"testing"
	"time"
)

func TestParsePlanJSON(t *testing.T) {
	// Wrapped JSON with markdown fences.
	raw := "```json\n{\"tasks\":[{\"title\":\"Design\",\"priority\":\"high\"},{\"title\":\"Build\",\"after\":[1]},{\"title\":\"Ship\",\"after\":[2],\"milestone\":true}]}\n```"
	plan, err := parsePlanJSON(raw)
	if err != nil || len(plan) != 3 || plan[1].After[0] != 1 {
		t.Fatalf("unexpected plan: %+v err=%v", plan, err)
	}

	// Bare JSON array works too.
	rawArr := `[{"title":"Only task","weight":2}]`
	plan, err = parsePlanJSON(rawArr)
	if err != nil || len(plan) != 1 || plan[0].Weight != 2 {
		t.Fatalf("unexpected bare array plan: %+v err=%v", plan, err)
	}

	// Reject forward/cyclic deps, invalid priority, invalid regex, empty list.
	for _, bad := range []string{
		`[]`,
		`not json`,
		`[{"title":"A","after":[1]}]`,
		`[{"title":"A","after":[2]},{"title":"B"}]`,
		`[{"title":"A","priority":"urgent"}]`,
		`[{"title":"A","check":"regex:[unclosed"}]`,
		`[{"title":"  "}]`,
	} {
		if _, err := parsePlanJSON(bad); err == nil {
			t.Fatalf("expected error for %s", bad)
		}
	}
}

func TestAttemptBudgetEnforcement(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "BudgetDemo")
	invoke(t, 0, "add", "Task A")
	a := opened(t)
	p, err := a.resolve()
	if err != nil {
		t.Fatal(err)
	}
	// Seed one prior run for T1.
	r := &Run{ID: "run-1", Task: "T1", State: "failed", Agent: "claude", Started: time.Now()}
	if err := a.save(p, "seed run", r); err != nil {
		t.Fatal(err)
	}
	if err := a.enforceAttemptBudget(p.ID, "T1", 2); err != nil {
		t.Fatalf("expected budget 2 to allow 1 prior run, got %v", err)
	}
	err = a.enforceAttemptBudget(p.ID, "T1", 1)
	if prob, ok := err.(problem); !ok || prob.Code != 5 {
		t.Fatalf("expected exit 5 budget exhausted error, got %v", err)
	}
}

func TestTaskTombstoneAndDeleteVsEditConflict(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "TombstoneDemo")
	invoke(t, 0, "add", "Parent task")
	invoke(t, 0, "add", "Dependent task", "--after", "T1")

	// Removing T1 fails without --yes and fails while T2 depends on it.
	invoke(t, 5, "remove", "T1")
	invoke(t, 4, "remove", "T1", "--yes")

	// Removing T2 succeeds and hides it from status/ready/board.
	invoke(t, 0, "remove", "T2", "--yes")
	st := invokeText(t, 0, "status")
	if strings.Contains(st, "Dependent task") {
		t.Fatalf("tombstoned task should be hidden from status:\n%s", st)
	}
	invoke(t, 0, "done", "T1")
	pct(t, 100)

	// Delete-vs-edit merge conflict detection (use JSON round-trip so snapshots never share pointers).
	mkSnap := func(title string, deleted *time.Time) Snapshot {
		p := &Project{ID: "5a47aee5-c014-4188-8d78-dd8df2a79848", Name: "Shop", Mode: "tasks", State: "active", Priority: "normal"}
		tk := p.add(title)
		tk.UID = "11111111-1111-4111-8111-111111111111"
		tk.Deleted = deleted
		s, err := snapshot(p)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	now := time.Now().UTC()
	cleanBase := mkSnap("Item", nil)
	local := mkSnap("Item", &now)
	remote := mkSnap("Edited remotely", nil)

	m := mergePlan{}
	if _, err := m.merge(cleanBase, local, remote); err != nil {
		t.Fatal(err)
	}
	if len(m.conflicts) != 1 || m.conflicts[0].Field != "T1.deleted" {
		t.Fatalf("expected T1.deleted conflict, got %+v", m.conflicts)
	}

	// Resolving with take=remote preserves the edited task.
	mr := mergePlan{take: "remote"}
	resolved, err := mr.merge(cleanBase, local, remote)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Tasks[0].Deleted != nil || resolved.Tasks[0].Title != "Edited remotely" {
		t.Fatalf("expected remote edit to win, got %+v", resolved.Tasks[0])
	}
}
