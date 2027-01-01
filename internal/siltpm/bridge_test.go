package siltpm

import (
	"context"
	"encoding/json"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"strings"
	"sync"
	"testing"
	"time"
)

func opened(t *testing.T) *App {
	t.Helper()
	a := &App{}
	if e := a.open(); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { a.db.Close() })
	return a
}
func TestClaimRace(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init")
	invoke(t, 0, "add", "one")
	var wg sync.WaitGroup
	gate := make(chan struct{})
	wins := make(chan ClaimResult, 2)
	for _, who := range []string{"a", "b"} {
		a := opened(t)
		p, e := a.resolve()
		if e != nil {
			t.Fatal(e)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			if r, err := a.claim(p, "T1", who, "", time.Minute); err == nil {
				wins <- r
			}
		}()
	}
	close(gate)
	wg.Wait()
	close(wins)
	if len(wins) != 1 {
		t.Fatal("expected one winner", len(wins))
	}
	win := <-wins
	invoke(t, 4, "done", "T1")
	invoke(t, 4, "claim", "T1")
	invoke(t, 0, "unclaim", "T1", "--claim-token", win.Token)
	invoke(t, 0, "claim", "T1", "--worker", "c")
	invoke(t, 4, "done", "T1", "--claim-token", win.Token)
}
func TestMCPHandoff(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "Shop")
	invoke(t, 0, "add", "Check invoice", "--check", "42")
	invoke(t, 0, "journal", "never-share")
	a := opened(t)
	p, e := a.resolve()
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, write := range []bool{false, true} {
		s, c := mcp.NewInMemoryTransports()
		ss, e := a.bridge(p.ID, write).Connect(ctx, s, nil)
		if e != nil {
			t.Fatal(e)
		}
		defer ss.Close()
		cl, e := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, c, nil)
		if e != nil {
			t.Fatal(e)
		}
		defer cl.Close()
		tools, e := cl.ListTools(ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		if !write && len(tools.Tools) != 3 {
			t.Fatal("read-only tool set")
		}
		call := func(name string, args map[string]any, expectError bool) map[string]any {
			t.Helper()
			v, err := cl.CallTool(ctx, &mcp.CallToolParams{Name: "siltpm_" + name, Arguments: args})
			if err != nil || v.IsError != expectError {
				t.Fatalf("%s %v %+v", name, err, v)
			}
			b, _ := json.Marshal(v)
			if strings.Contains(string(b), "never-share") {
				t.Fatal("privacy error")
			}
			if expectError {
				return nil
			}
			raw, _ := json.Marshal(v.StructuredContent)
			var out map[string]any
			if e := json.Unmarshal(raw, &out); e != nil {
				t.Fatal(e)
			}
			return out
		}
		call("context", map[string]any{}, false)
		if !write {
			continue
		}
		r := call("claim", map[string]any{"task": "T1", "worker": "alice"}, false)
		args := map[string]any{"task": "T1", "token": r["Token"], "text": "42"}
		call("checkpoint", args, false)
		call("submit", args, false)
		call("submit", args, true)
		invoke(t, 0, "verify", "T1")
		invoke(t, 0, "approve", "T1")
		pct(t, 100)
	}
}
