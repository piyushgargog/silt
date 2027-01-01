package siltpm

import "testing"

func TestAddAssigneeAndGHBridgeGuards(t *testing.T) {
	workspaceFixture(t)

	// 1. --assignee works directly on `add` and `edit` (including `-` clear).
	invoke(t, 0, "add", "Ship API", "--assignee", "@piyush", "--hours", "3")
	a := opened(t)
	p, err := a.resolve()
	if err != nil {
		t.Fatal(err)
	}
	if p.Tasks[0].Assignee != "piyush" {
		t.Fatalf("expected assignee piyush on add, got %q", p.Tasks[0].Assignee)
	}
	invoke(t, 0, "edit", "T1", "--assignee", "-")
	p, _ = a.resolve()
	if p.Tasks[0].Assignee != "" {
		t.Fatalf("expected empty assignee after clear, got %q", p.Tasks[0].Assignee)
	}

	// 2. Idempotent GitHub issue import (tags gh:#N, never duplicates on re-import).
	issues := []ghIssue{
		{Number: 12, Title: "Fix login bug", State: "OPEN", Labels: []struct {
			Name string `json:"name"`
		}{{Name: "bug"}}},
		{Number: 13, Title: "Old task", State: "CLOSED"},
	}
	added, skipped := importGHIssuesIntoProject(p, issues)
	if added != 2 || skipped != 0 {
		t.Fatalf("first import: added=%d skipped=%d want 2/0", added, skipped)
	}
	added, skipped = importGHIssuesIntoProject(p, issues)
	if added != 0 || skipped != 2 {
		t.Fatalf("second import: added=%d skipped=%d want 0/2", added, skipped)
	}
	if p.Tasks[2].State != "done" {
		t.Fatalf("expected closed GitHub issue to import as done, got %s", p.Tasks[2].State)
	}

	// 3. Fail-closed --yes confirmation guards on remote GitHub mutations.
	invoke(t, 5, "gh", "comment", "12", "hello")
	invoke(t, 5, "gh", "pr", "create", "--title", "My PR")
	invoke(t, 5, "gh", "issue", "create", "My Issue")
}
