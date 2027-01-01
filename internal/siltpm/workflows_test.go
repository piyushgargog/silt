package siltpm

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDispatchWorker(t *testing.T) {
	if os.Args[len(os.Args)-1] != "dispatch-fixture" {
		return
	}
	_, _ = os.Stdout.WriteString(`{"result":"ok"}`)
	os.Exit(0)
}
func TestOrchestrationResume(t *testing.T) {
	workspaceFixture(t)
	exe, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	t.Setenv("SILTPM_CUSTOM_AGENT", exe)
	t.Setenv("SILTPM_CUSTOM_AGENT_ARGS", `["-test.run=TestDispatchWorker","dispatch-fixture"]`)
	invoke(t, 0, "add", "first", "--check", "ok")
	invoke(t, 0, "add", "second", "--check", "ok", "--after", "T1")
	invoke(t, 0, "add", "reject", "--check", "no")
	invoke(t, 0, "add", "needs review")
	invoke(t, 0, "policy", "--mode", "checked", "--agent", "custom", "--jobs", "2", "--attempts", "2", "--route", "T2=custom")
	invoke(t, 0, "orchestrate")
	invoke(t, 0, "orchestrate", "--apply", "--budget", "1")
	a := opened(t)
	p, e := a.resolve()
	if e != nil {
		t.Fatal(e)
	}
	if p.task("T1").State != "done" || p.task("T2").State != "ready" {
		t.Fatal(p.Tasks)
	}
	past := time.Now().Add(-time.Hour)
	r := &Run{ID: "stale", Started: past, Deadline: past, Managed: true, State: "running", Agent: "custom", Task: "T2"}
	p.task("T2").Run = r.ID
	p.task("T2").State = "running"
	if e = a.save(p, "interrupted", r); e != nil {
		t.Fatal(e)
	}
	invoke(t, 0, "orchestrate", "--apply")
	invoke(t, 0, "orchestrate", "--apply")
	p, e = a.resolve()
	if e != nil {
		t.Fatal(e)
	}
	for id, expected := range map[string]string{"T1": "done", "T2": "done", "T3": "ready", "T4": "review"} {
		if task := p.task(id); task.State != expected {
			t.Fatalf("%s expected %s got %s %s", id, expected, task.State, task.Reason)
		}
	}
	for id, want := range map[string]int{"T1": 1, "T2": 2, "T3": 2, "T4": 1} {
		n, e := a.countTaskAttempts(p.ID, id)
		if e != nil || n != want {
			t.Fatalf("%s attempts %d expected %d", id, n, want)
		}
	}
	invoke(t, 0, "policy", "--mode", "paused")
	invoke(t, 4, "orchestrate", "--apply")
}
func TestPortfolioCycleCapacity(t *testing.T) {
	workspaceFixture(t)
	invoke(t, 0, "add", "prepare", "--hours", "4", "--sprint", "June")
	invoke(t, 0, "assign", "T1", "ada")
	invoke(t, 0, "project", "create", "delivery")
	invoke(t, 0, "-p", "delivery", "add", "ship", "--hours", "6", "--sprint", "June")
	invoke(t, 0, "-p", "delivery", "assign", "T1", "ada")
	invoke(t, 0, "-p", "delivery", "depends-on", "T1", "portable", "T1")
	invoke(t, 4, "depends-on", "T1", "delivery", "T1")
	invoke(t, 4, "-p", "delivery", "start", "T1")
	res := invoke(t, 0, "portfolio", "--capacity", "8", "--sprint", "June")["data"].(map[string]any)
	if res["Critical"].(map[string]any)["Hours"] != float64(10) || res["Workload"].([]any)[0].(map[string]any)["Over"] != float64(2) {
		t.Fatal(res)
	}
	invoke(t, 0, "done", "T1")
	invoke(t, 0, "-p", "delivery", "done", "T1")
	invoke(t, 4, "undo", "T1")
}
func TestReleaseCycle(t *testing.T) {
	workspaceFixture(t)
	invoke(t, 0, "add", "ship")
	invoke(t, 0, "add", "later")
	putTest(t, "file", "1")
	invoke(t, 0, "snap", "save", "one", "--agent", "custom", "--task", "T1")
	invoke(t, 0, "done", "T1")
	putTest(t, "file", "2")
	id := invoke(t, 0, "snap", "save", "two", "--agent", "custom", "--task", "T1")["data"].(map[string]any)["id"]
	invoke(t, 2, "release", "create", "v1.01.0")
	res := invoke(t, 0, "release", "preview", "v1.0.0")["data"].(map[string]any)
	if res["Snapshot"] != id || len(res["Tasks"].([]any)) != 1 || len(res["Open"].([]any)) != 1 {
		t.Fatal(res)
	}
	invoke(t, 0, "release", "create", "v1.0.0")
	invoke(t, 4, "release", "publish", "v1.0.0")
	invoke(t, 0, "release", "approve", "v1.0.0")
	putTest(t, "file", "3")
	saveTest(t, "three")
	invoke(t, 0, "release", "publish", "v1.0.0")
	if invoke(t, 0, "version")["data"] != "v1.0.0" {
		t.Fatal("missing version")
	}
	if got := invokeText(t, 0, "changelog", "--since", "v1.0.0"); strings.Contains(got, "one (") || !strings.Contains(got, "three") {
		t.Fatal(got)
	}
	invoke(t, 0, "version", "bump", "minor", "--apply")
	invoke(t, 0, "release", "show", "v1.1.0")
	putTest(t, "file", "dirty")
	invoke(t, 4, "release", "rollback", "v1.0.0", "--yes")
	checkTest(t, "file", "dirty")
	putTest(t, "file", "3")
	invoke(t, 5, "release", "rollback", "v1.0.0")
	invoke(t, 0, "release", "rollback", "v1.0.0", "--yes")
	checkTest(t, "file", "2")
	invoke(t, 4, "release", "rollback", "v1.0.0", "--yes")
	invoke(t, 0, "snap", "fsck")
	invoke(t, 0, "release", "withdraw", "v1.1.0")
	invoke(t, 4, "release", "approve", "v1.1.0")
	invoke(t, 0, "release", "legacy entry")
}
func TestGitTagMirror(t *testing.T) {
	if _, e := exec.LookPath("git"); e != nil {
		t.Skip("Git unavailable")
	}
	workspaceFixture(t)
	for _, k := range []string{"GIT_AUTHOR", "GIT_COMMITTER"} {
		t.Setenv(k+"_NAME", "test")
		t.Setenv(k+"_EMAIL", "test@example.invalid")
	}
	git := func(args ...string) {
		if out, e := exec.Command("git", args...).CombinedOutput(); e != nil {
			t.Fatalf("%s %v", out, e)
		}
	}
	remote := filepath.Join(t.TempDir(), "remote.git")
	git("init", "--bare", remote)
	git("init", "-b", "main")
	git("remote", "add", "origin", remote)
	putTest(t, "work", "demo")
	putTest(t, ".gitignore", ".siltpm/\n")
	saveTest(t, "release candidate")
	invoke(t, 0, "release", "create", "v1.2.3")
	invoke(t, 0, "release", "approve", "v1.2.3")
	invoke(t, 0, "snap", "publish", "milestone")
	invoke(t, 0, "release", "publish", "v1.2.3")
	invoke(t, 0, "release", "git-tag", "v1.2.3")
	invoke(t, 5, "git", "tag-push", "v1.2.3")
	invoke(t, 0, "git", "tag-push", "v1.2.3", "--yes")
	git("-C", remote, "rev-parse", "--verify", "refs/tags/v1.2.3")
	invoke(t, 0, "snap", "tag", "-d", "v1.2.3")
	invoke(t, 0, "git", "tag-import", "v1.2.3")
}
func TestMixedConflictChoices(t *testing.T) {
	p := newLocalProject("test")
	p.add("original")
	b, _ := snapshot(p)
	copyOf := func() Snapshot { raw, _ := json.Marshal(b); var v Snapshot; _ = json.Unmarshal(raw, &v); return v }
	l, r := copyOf(), copyOf()
	l.Tasks[0].Title = "left"
	l.Tasks[0].Priority = "low"
	r.Tasks[0].Title = "right"
	r.Tasks[0].Priority = "high"
	plan := mergePlan{choices: map[string]string{"T1.Title": "local", "T1.Priority": "remote"}}
	v, e := plan.merge(b, l, r)
	if e != nil || len(plan.conflicts) != 2 || v.Tasks[0].Priority != "high" || v.Tasks[0].Title != "left" {
		t.Fatal(e, v)
	}
}
