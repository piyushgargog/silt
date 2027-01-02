package siltpm

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"
)

// TestDashboardWarmP95 checks the blueprint's warm dashboard target:
// 100 projects, 10,000 tasks, 100 runs, p95 < 300 ms.
// Opt in via SILTPM_BENCH_TEST=1 to keep default unit tests fast.
func TestDashboardWarmP95(t *testing.T) {
	if os.Getenv("SILTPM_BENCH_TEST") != "1" {
		t.Skip("set SILTPM_BENCH_TEST=1 to run the 100x10k dashboard latency benchmark")
	}
	fixture(t)
	a := opened(t)
	for i := range 100 {
		p := &Project{
			ID:       fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1),
			Name:     fmt.Sprintf("Project %03d", i+1),
			State:    "active",
			Priority: "normal",
			Mode:     "tasks",
		}
		for range 100 {
			p.add("Task item")
		}
		if err := a.save(p, "seed", nil); err != nil {
			t.Fatal(err)
		}
	}
	// Suppress stdout during timing runs.
	orig := os.Stdout
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	os.Stdout = devNull
	defer func() { os.Stdout = orig }()

	// Cold run
	t0 := time.Now()
	if err := a.dashboard(false); err != nil {
		t.Fatal(err)
	}
	cold := time.Since(t0)

	durations := make([]time.Duration, 100)
	for i := range durations {
		start := time.Now()
		if err := a.dashboard(false); err != nil {
			t.Fatal(err)
		}
		durations[i] = time.Since(start)
	}
	os.Stdout = orig
	slices.Sort(durations)
	p50 := durations[49]
	p95 := durations[94]
	t.Logf("100 projects / 10,000 tasks: cold=%s warm p50=%s warm p95=%s (target <300ms)", cold, p50, p95)
	if p95 >= 300*time.Millisecond {
		t.Fatalf("warm p95 %s exceeded 300ms target", p95)
	}
}

func TestMillionTaskSelection(t *testing.T) {
	if os.Getenv("SILTPM_SCALE_TEST") != "1" {
		t.Skip("set SILTPM_SCALE_TEST=1 for a million-task local fixture")
	}
	fixture(t)
	a := opened(t)
	tx, e := a.db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	for i := range 1000 {
		p := newLocalProject(fmt.Sprintf("Project-%04d", i))
		for range 1000 {
			p.add("Review the draft")
		}
		body, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec("INSERT INTO projects(id,name,root,rev,body) VALUES(?,?,?,1,?)", p.ID, p.Name, "", string(body)); err != nil {
			t.Fatal(err)
		}
	}
	if e = tx.Commit(); e != nil {
		t.Fatal(e)
	}
	var samples []time.Duration
	for i := range 100 {
		a.project = fmt.Sprintf("Project-%04d", i*997%1000)
		start := time.Now()
		p, err := a.resolve()
		if err != nil || p.Name != a.project || len(p.Tasks) != 1000 {
			t.Fatal("invalid project selection", err)
		}
		samples = append(samples, time.Since(start))
	}
	slices.Sort(samples)
	t.Logf("1,000 projects x 1,000 tasks, 100 named reads: p50=%s p95=%s", samples[49], samples[94])
	if samples[94] > 100*time.Millisecond {
		t.Fatal("project selection exceeded 100ms p95")
	}
}
