package siltpm

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func invokeText(t *testing.T, code int, args ...string) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	outCh := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(r); outCh <- b }()
	got := Main(args)
	os.Stdout = old
	w.Close()
	b := <-outCh
	r.Close()
	if got != code {
		t.Fatalf("%v exit %d want %d: %s", args, got, code, b)
	}
	return string(b)
}

func TestOpLogDiffAndRollback(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "TimeTravel")
	invoke(t, 0, "add", "Design schema", "--priority", "high")
	invoke(t, 0, "add", "Build API", "--after", "T1")
	invoke(t, 0, "done", "T1")

	opsEnv := invoke(t, 0, "ops")
	rawOps, _ := json.Marshal(opsEnv["data"])
	var records []OpRecord
	if err := json.Unmarshal(rawOps, &records); err != nil || len(records) < 4 {
		t.Fatalf("unexpected ops output: %s err=%v", rawOps, err)
	}

	// Diff between rev 2 (T1 added) and latest (T1 done, T2 added).
	diffOut := invokeText(t, 0, "diff", "2")
	if !strings.Contains(diffOut, "+ T2") || !strings.Contains(diffOut, "state: ready -> done") {
		t.Fatalf("unexpected diff output:\n%s", diffOut)
	}

	// Rollback to rev 3 (before T1 done) creates a new revision (undoable!).
	invoke(t, 0, "rollback", "3")
	a := opened(t)
	p, err := a.resolve()
	if err != nil {
		t.Fatal(err)
	}
	if p.task("T1").State != "ready" {
		t.Fatalf("expected T1 ready after rollback, got %s", p.task("T1").State)
	}
	// Rollback the rollback (back to previous rev where T1 was done).
	invoke(t, 0, "rollback")
	p, err = a.resolve()
	if err != nil {
		t.Fatal(err)
	}
	if p.task("T1").State != "done" {
		t.Fatalf("expected T1 done after rolling back rollback, got %s", p.task("T1").State)
	}
}

func TestUrgencyReadyBoardGraphChart(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "Views")
	invoke(t, 0, "add", "Critical overdue", "--priority", "high", "--due", "2020-01-01", "--milestone")
	invoke(t, 0, "add", "Downstream blocked", "--after", "T1")
	invoke(t, 0, "add", "Low backlog", "--priority", "low")

	readyEnv := invoke(t, 0, "ready")
	rawReady, _ := json.Marshal(readyEnv["data"])
	var items []UrgencyItem
	if err := json.Unmarshal(rawReady, &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].ID != "T1" || items[0].Score <= items[1].Score {
		t.Fatalf("expected T1 ranked highest and T2 excluded (blocked), got %+v", items)
	}

	boardOut := invokeText(t, 0, "board")
	for _, want := range []string{"READY (2)", "BLOCKED (1)", "T1 Critical overdue", "T2 Downstream blocked"} {
		if !strings.Contains(boardOut, want) {
			t.Fatalf("board missing %q:\n%s", want, boardOut)
		}
	}

	graphOut := invokeText(t, 0, "graph")
	if !strings.Contains(graphOut, "-> T2") || !strings.Contains(graphOut, "<- T1") {
		t.Fatalf("graph missing dependency arrows:\n%s", graphOut)
	}

	invoke(t, 0, "done", "T1")
	chartOut := invokeText(t, 0, "chart", "--days", "7")
	if !strings.Contains(chartOut, "1 completed") || !strings.Contains(chartOut, "2 remaining") {
		t.Fatalf("unexpected chart:\n%s", chartOut)
	}

	// Progress bar renders in dashboard output.
	dash := invokeText(t, 0)
	if !strings.Contains(dash, "█") || !strings.Contains(dash, "░") {
		t.Fatalf("expected progress bar in dashboard:\n%s", dash)
	}
}

func TestJSONLRoundTripAndPrivacy(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "GitLog")
	invoke(t, 0, "add", "Task one")
	invoke(t, 0, "add", "Task two", "--after", "T1")
	invoke(t, 0, "decide", "Use SQLite")
	invoke(t, 0, "journal", "SUPER_SECRET_PRIVATE_NOTE")

	out := filepath.Join(t.TempDir(), "tasks.jsonl")
	invoke(t, 0, "jsonl", "export", "--out", out)
	raw1, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw1, []byte("SUPER_SECRET_PRIVATE_NOTE")) {
		t.Fatal("private journal leaked into JSONL export")
	}
	if !bytes.Contains(raw1, []byte("Use SQLite")) {
		t.Fatal("non-private decision missing from JSONL export")
	}
	// Exporting twice must be byte-for-byte deterministic.
	invoke(t, 0, "jsonl", "export", "--out", out)
	raw2, _ := os.ReadFile(out)
	if !bytes.Equal(raw1, raw2) {
		t.Fatal("JSONL export is not deterministic")
	}

	// Re-importing into the same home detects already-up-to-date idempotently.
	dup := invokeText(t, 0, "jsonl", "import", out)
	if !strings.Contains(dup, "Already up to date") {
		t.Fatalf("expected idempotent message, got %q", dup)
	}

	// Importing into a fresh home succeeds cleanly.
	t.Setenv("SILTPM_HOME", t.TempDir())
	invoke(t, 0, "jsonl", "import", out) // preview
	invoke(t, 0, "jsonl", "import", out, "--yes")
	st := invokeText(t, 0, "-p", "GitLog", "status")
	if !strings.Contains(st, "Task two") {
		t.Fatalf("imported project missing tasks:\n%s", st)
	}
}

func TestTemplatesAndDoctor(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "Seed")
	invoke(t, 0, "add", "Step A", "--priority", "high")
	invoke(t, 0, "add", "Step B", "--after", "T1", "--milestone")
	invoke(t, 0, "template", "save", "release-flow")

	list := invokeText(t, 0, "template", "list")
	if !strings.Contains(list, "release-flow") {
		t.Fatalf("template missing from list:\n%s", list)
	}

	invoke(t, 0, "project", "create", "Target")
	invoke(t, 0, "-p", "Target", "add", "Existing item")
	invoke(t, 0, "-p", "Target", "template", "apply", "release-flow", "--dry-run")
	invoke(t, 0, "-p", "Target", "template", "apply", "release-flow")

	a := opened(t)
	a.project = "Target"
	p, err := a.resolve()
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Tasks) != 3 {
		t.Fatalf("expected 3 tasks after apply, got %d", len(p.Tasks))
	}
	// Step B (T3) must depend on remapped Step A (T2), NOT T1.
	if len(p.Tasks[2].After) != 1 || p.Tasks[2].After[0] != "T2" {
		t.Fatalf("expected remapped dep [T2], got %v", p.Tasks[2].After)
	}

	invoke(t, 0, "template", "remove", "release-flow")

	docEnv := invoke(t, 0, "doctor")
	data := docEnv["data"].(map[string]any)
	if data["integrity"] != "ok" {
		t.Fatalf("unexpected doctor output: %+v", docEnv)
	}
}
