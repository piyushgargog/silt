package siltpm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("SILTPM_HOME", filepath.Join(root, "local"))
	t.Chdir(root)
}
func invoke(t *testing.T, code int, args ...string) map[string]any {
	t.Helper()
	old := os.Stdout
	r, w, e := os.Pipe()
	if e != nil {
		t.Fatal(e)
	}
	os.Stdout = w
	output := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(r); output <- b }()
	got := Main(append([]string{"--json"}, args...))
	os.Stdout = old
	w.Close()
	b := <-output
	r.Close()
	var msg map[string]any
	if got != code || json.Unmarshal(b, &msg) != nil || msg["ok"] != (code == 0) {
		t.Fatalf("%v exit %d want %d: %s", args, got, code, b)
	}
	return msg
}
func pct(t *testing.T, want float64) {
	t.Helper()
	d := invoke(t, 0, "progress")["data"].(map[string]any)
	if fmt.Sprint(d["Displayed"]) != fmt.Sprint(want) {
		t.Fatalf("wanted %v, got %v", want, d)
	}
}
func TestWeighted(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "Site")
	for _, name := range []string{"Design", "Build", "Ship"} {
		w := "20"
		if name == "Build" {
			w = "60"
		}
		invoke(t, 0, "add", name, "--weight", w, "--milestone")
	}
	invoke(t, 0, "add", "Frontend", "--parent", "T2")
	invoke(t, 0, "add", "Backend", "--parent", "T2")
	invoke(t, 0, "done", "T1")
	invoke(t, 0, "done", "T4")
	pct(t, 50)
	invoke(t, 0, "progress", "--set", "75")
	invoke(t, 0, "done", "T5")
	pct(t, 75)
	invoke(t, 0, "progress", "reset")
	pct(t, 80)
	invoke(t, 0, "progress", "--mode", "milestones")
	invoke(t, 0, "done", "T3")
	pct(t, 100)
	invoke(t, 0, "progress", "--mode", "numeric", "--current", "5", "--target", "10")
	pct(t, 50)
	invoke(t, 0, "progress", "--mode", "manual", "--manual", "39")
	pct(t, 39)
	invoke(t, 2, "progress", "--set", "NaN")
	pct(t, 39)
}
func TestGraphs(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init")
	invoke(t, 0, "add", "A")
	invoke(t, 0, "add", "B", "--after", "T1")
	invoke(t, 4, "done", "T2")
	invoke(t, 2, "depend", "T1", "T2")
	invoke(t, 2, "edit", "T1", "--parent", "T2")
	invoke(t, 0, "block", "T1", "waiting")
	invoke(t, 4, "start", "T1")
	invoke(t, 0, "unblock", "T1")
	invoke(t, 0, "done", "T1")
	invoke(t, 0, "done", "T2")
	invoke(t, 4, "undo", "T1")
	pct(t, 100)
	invoke(t, 0, "undo", "T2")
	invoke(t, 0, "undo", "T1")
	pct(t, 0)
	invoke(t, 2, "add", "invalid", "--due", "2027-02-30")
	invoke(t, 0, "add", "Group")
	invoke(t, 0, "add", "Leaf", "--parent", "T3")
	invoke(t, 2, "edit", "T3", "--parent", "T4")
}
func TestOfflineAndRestore(t *testing.T) {
	fixture(t)
	t.Setenv("PATH", "")
	invoke(t, 0, "project", "create", "Learn Go")
	invoke(t, 0, "-p", "Learn Go", "add", "Read", "--due", "2000-01-01", "--tag", "study")
	invoke(t, 0, "-p", "Learn Go", "search", "read", "--tag", "study")
	d := invoke(t, 0)["data"].(map[string]any)
	if len(d["Today"].([]any)) != 1 {
		t.Fatal(d)
	}
	invoke(t, 0, "init", "Portfolio")
	invoke(t, 0, "add", "First", "--check", "ok")
	invoke(t, 0, "backup", "copy.db")
	invoke(t, 2, "backup", "copy.db")
	invoke(t, 5, "done", "T1")
	invoke(t, 7, "verify", "T1", "--answer", "wrong")
	pct(t, 0)
	invoke(t, 0, "verify", "T1", "--answer", "ok")
	pct(t, 100)
	invoke(t, 5, "restore", "copy.db")
	invoke(t, 0, "restore", "copy.db", "--yes")
	if err := os.Mkdir("sub dir", 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir("sub dir")
	pct(t, 0)
	invoke(t, 0, "resume")
	invoke(t, 0, "log", "decision")
	invoke(t, 0, "archive")
	invoke(t, 0, "reopen")
}

type fake string

func (f fake) Propose(ctx context.Context, task string, b []byte) (string, error) {
	if string(b) != "old" {
		return "", fmt.Errorf("unexpected input")
	}
	return string(f), nil
}
func submit(t *testing.T, value string) {
	t.Helper()
	a := &App{}
	if e := a.open(); e != nil {
		t.Fatal(e)
	}
	defer a.db.Close()
	p, e := a.resolve()
	if e != nil {
		t.Fatal(e)
	}
	c, _, _ := a.commands().Find([]string{"delegate"})
	c.SetContext(context.Background())
	c.Flags().Set("file", "hello.txt")
	c.Flags().Set("timeout", time.Minute.String())
	if e = a.delegate(p, p.task("T1"), c, fake(value)); e != nil {
		t.Fatal(e)
	}
}
func TestAgentApproval(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "test")
	invoke(t, 0, "add", "Replace old", "--check", "new")
	invoke(t, 0, "add", "Ship", "--after", "T1")
	write := func(v string) {
		if e := os.WriteFile("hello.txt", []byte(v), 0600); e != nil {
			t.Fatal(e)
		}
	}
	expect := func(v string) {
		b, e := os.ReadFile("hello.txt")
		if e != nil || string(b) != v {
			t.Fatal(string(b), e)
		}
	}
	write("old")
	submit(t, "wrong")
	invoke(t, 7, "verify", "T1", "--answer", "new")
	invoke(t, 5, "approve", "T1")
	expect("old")
	pct(t, 0)
	invoke(t, 0, "reject", "T1")
	submit(t, "new")
	invoke(t, 5, "approve", "T1")
	invoke(t, 0, "verify", "T1")
	expect("old")
	write("mine")
	invoke(t, 4, "approve", "T1")
	expect("mine")
	pct(t, 0)
	write("old")
	invoke(t, 0, "approve", "T1")
	expect("new")
	pct(t, 50)
	invoke(t, 4, "approve", "T1")
	invoke(t, 0, "start", "T2")
}
func TestStaleWriteAndPaths(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "A")
	a := &App{}
	if e := a.open(); e != nil {
		t.Fatal(e)
	}
	defer a.db.Close()
	p, e := a.resolve()
	if e != nil {
		t.Fatal(e)
	}
	invoke(t, 0, "add", "New")
	if e = a.save(p, "stale", nil); e == nil || !strings.Contains(e.Error(), "changed") {
		t.Fatal(e)
	}
	for _, name := range []string{"../outside", ".siltpm/project.json", ".env"} {
		if _, e = source(p, name); e == nil {
			t.Fatal(name)
		}
	}
}
func TestLiveCodex(t *testing.T) {
	if os.Getenv("SILTPM_LIVE_TEST") != "1" {
		t.Skip("explicit opt-in required")
	}
	fixture(t)
	invoke(t, 0, "init", "Demo")
	invoke(t, 0, "add", "Uppercase the supplied file. Return only the resulting text.", "--check", "HELLO SILT")
	invoke(t, 0, "add", "Publish", "--after", "T1")
	if e := os.WriteFile("hello.txt", []byte("hello siltpm"), 0600); e != nil {
		t.Fatal(e)
	}
	invoke(t, 0, "delegate", "T1", "--file", "hello.txt", "--timeout", "90s")
	invoke(t, 0, "review", "T1")
	invoke(t, 0, "verify", "T1")
	pct(t, 0)
	invoke(t, 0, "approve", "T1")
	pct(t, 50)
	b, _ := os.ReadFile("hello.txt")
	if strings.TrimSpace(string(b)) != "HELLO SILT" {
		t.Fatal(string(b))
	}
}
