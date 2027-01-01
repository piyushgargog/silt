package siltpm

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

type pair struct{ both chan bool }

func (pair pair) Propose(ctx context.Context, text string, data []byte) (string, error) {
	pair.both <- true
	for len(pair.both) < 2 {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
	if strings.Contains(text, "hidden") {
		return "", fmt.Errorf("private content visible")
	}
	if strings.HasPrefix(text, "fail") {
		return "", fmt.Errorf("simulated adapter failure")
	}
	return "answer", nil
}
func TestParallel(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "P")
	invoke(t, 0, "add", "ok")
	invoke(t, 0, "add", "fail")
	invoke(t, 0, "add", "blocked", "--after", "T1")
	invoke(t, 0, "note", "hidden", "--private")
	a := opened(t)
	p, e := a.resolve()
	if e != nil {
		t.Fatal(e)
	}
	worker := pair{make(chan bool, 2)}
	if _, e = a.batch(t.Context(), p, []string{"T1", "T3"}, worker, "fake", 2, time.Second, true); e == nil {
		t.Fatal("started blocked task")
	}
	p, e = a.resolve()
	if e != nil {
		t.Fatal(e)
	}
	results, e := a.batch(t.Context(), p, []string{"T1", "T2"}, worker, "fake", 2, time.Second, true)
	if e != nil || results[0].State != "review" || results[1].State != "failed" {
		t.Fatal(results, e)
	}
	invoke(t, 0, "agents")
	invoke(t, 0, "verify", "T1")
	invoke(t, 0, "approve", "T1")
	invoke(t, 0, "start", "T3")
}
