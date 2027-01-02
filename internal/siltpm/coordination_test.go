package siltpm

import (
	"fmt"
	"os"
	"testing"
)

func TestTeamInboxFilters(t *testing.T) {
	workspaceFixture(t)
	invoke(t, 0, "add", "release", "--sprint", "week")
	invoke(t, 0, "add", "QA", "--after", "T1", "--sprint", "week")
	invoke(t, 0, "assign", "T2", "Ada")
	invoke(t, 0, "comment", "@ADA, please review", "--task", "T2")
	invoke(t, 0, "comment", "@ada private", "--task", "T2", "--private")
	invoke(t, 0, "comment", "@adam wrong person", "--task", "T2")
	count := func(n int, args ...string) {
		t.Helper()
		rows := invoke(t, 0, append([]string{"inbox", "@ada"}, args...)...)["data"].([]any)
		if len(rows) != n {
			t.Fatalf("expected %d, got %v", n, rows)
		}
	}
	count(1, "--kind", "blocked")
	count(1, "--kind", "mentions", "--sprint", "week", "--mark-read")
	count(1, "--unread", "--mark-read")
	count(0, "--unread")
	invoke(t, 0, "done", "T1")
	count(1, "--unread")
	count(0, "--kind", "blocked")
	count(0, "--sprint", "next")
	invoke(t, 3, "-p", "missing", "inbox", "ada")
}

func TestPortfolioRunCaps(t *testing.T) {
	workspaceFixture(t)
	exe, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	t.Setenv("SILTPM_CUSTOM_AGENT", exe)
	t.Setenv("SILTPM_CUSTOM_AGENT_ARGS", `["-test.run=TestDispatchWorker","dispatch-fixture"]`)
	invoke(t, 0, "project", "create", "second")
	for _, p := range []string{"portable", "second"} {
		invoke(t, 0, "-p", p, "policy", "--agent", "custom", "--mode", "checked", "--jobs", "2")
		invoke(t, 0, "-p", p, "add", "one", "--check", "ok")
		invoke(t, 0, "-p", p, "add", "two", "--check", "ok")
	}
	invoke(t, 2, "orchestrate", "--per-project", "1")
	invoke(t, 2, "orchestrate", "--portfolio", "--per-project", "0")
	result := invoke(t, 0, "orchestrate", "--portfolio", "--apply", "--budget", "3", "--per-project", "1")["data"].(map[string]any)
	if result["remaining_budget"] != float64(1) {
		t.Fatal(result)
	}
	for _, name := range []string{"portable", "second"} {
		r := result["projects"].(map[string]any)[name].(map[string]any)
		if len(r["Runs"].([]any)) != 1 || len(r["Completed"].([]any)) != 1 {
			t.Fatal(r)
		}
	}
}

func BenchmarkDispatchAttempts(b *testing.B) {
	b.Setenv("SILTPM_HOME", b.TempDir())
	a := &App{}
	if e := a.open(); e != nil {
		b.Fatal(e)
	}
	defer a.db.Close()
	if _, e := a.db.Exec("INSERT INTO projects(id,name,rev,body) VALUES('p','bench',1,'{}')"); e != nil {
		b.Fatal(e)
	}
	if _, e := a.db.Exec("WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<500) INSERT INTO runs(id,project,task,body) SELECT i,'p','T'||i,'{}' FROM n"); e != nil {
		b.Fatal(e)
	}
	b.Run("individual", func(b *testing.B) {
		for b.Loop() {
			for i := 1; i <= 500; i++ {
				if n, e := a.countTaskAttempts("p", fmt.Sprintf("T%d", i)); e != nil || n != 1 {
					b.Fatal(e)
				}
			}
		}
	})
	b.Run("grouped", func(b *testing.B) {
		for b.Loop() {
			if counts, e := a.projectAttempts("p"); e != nil || len(counts) != 500 {
				b.Fatal(e)
			}
		}
	})
}

func TestScopedProjectSelection(t *testing.T) {
	workspaceFixture(t)
	invoke(t, 0, "project", "create", "Étude")
	invoke(t, 0, "-p", "étude", "add", "external")
	invoke(t, 0, "add", "draft")
	invoke(t, 0, "depends-on", "T1", "Étude", "T1")
	a := opened(t)
	p, e := a.resolve()
	if e != nil {
		t.Fatal(e)
	}
	if p.blocked(p.task("T1")) == "" {
		t.Fatal("external dependency ignored")
	}
	a.project = p.ID
	invoke(t, 0, "-p", "Étude", "done", "T1")
	p, e = a.resolve()
	if e != nil || p.blocked(p.task("T1")) != "" {
		t.Fatal("completed dependency still blocks", e)
	}
	a.project = ""
	if e = os.Mkdir("child", 0700); e != nil {
		t.Fatal(e)
	}
	t.Chdir("child")
	a.cwd, e = os.Getwd()
	if e != nil {
		t.Fatal(e)
	}
	if selected, err := a.resolve(); err != nil || selected.ID != p.ID {
		t.Fatal("ancestor lookup failed", err)
	}
	if e = os.Mkdir(".siltpm", 0700); e != nil {
		t.Fatal(e)
	}
	putTest(t, ".siltpm/project.json", "{}")
	if _, err := a.resolve(); err == nil {
		t.Fatal("crossed unlinked workspace boundary")
	}
}
