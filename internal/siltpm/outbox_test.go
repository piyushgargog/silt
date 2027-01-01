package siltpm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestOutboxQueueAndReplay(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "OutboxDemo")
	invoke(t, 0, "add", "Task A")
	a := opened(t)
	p, err := a.resolve()
	if err != nil {
		t.Fatal(err)
	}
	snap, err := snapshot(p)
	if err != nil {
		t.Fatal(err)
	}
	opID, err := a.queueOutbox(p.ID, 1, snap)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := a.pendingOutbox(p.ID)
	if err != nil || len(pending) != 1 || pending[0].OpID != opID {
		t.Fatalf("unexpected pending outbox: %+v err=%v", pending, err)
	}
	var mu sync.Mutex
	seen := map[string]int{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if !strings.HasSuffix(r.URL.Path, "/operations") {
			w.WriteHeader(404)
			return
		}
		var req struct {
			OpID    string `json:"op_id"`
			BaseRev int64  `json:"base_rev"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		seen[req.OpID]++
		_ = json.NewEncoder(w).Encode(map[string]any{
			"op_id":        req.OpID,
			"status":       "accepted",
			"result_rev":   req.BaseRev + 1,
			"deduplicated": seen[req.OpID] > 1,
		})
	}))
	defer srv.Close()
	h := endpoint{srv.URL, "tok", srv.Client()}
	res, err := h.submitOp(p.ID, opID, pending[0].BaseRev, pending[0].Body)
	if err != nil || res.Status != "accepted" || res.Deduplicated {
		t.Fatalf("first submitOp: %+v err=%v", res, err)
	}
	res2, err := h.submitOp(p.ID, opID, pending[0].BaseRev, pending[0].Body)
	if err != nil || !res2.Deduplicated || res2.ResultRev != 2 {
		t.Fatalf("replay submitOp: %+v err=%v", res2, err)
	}
	if err := a.markOutbox(opID, res.Status); err != nil {
		t.Fatal(err)
	}
	after, err := a.pendingOutbox(p.ID)
	if err != nil || len(after) != 0 {
		t.Fatalf("expected empty pending outbox, got %+v err=%v", after, err)
	}
}

func TestSandboxArgsAndFailClosed(t *testing.T) {
	dir := t.TempDir()
	args, err := sandboxArgs(dir, "golang:1.24", []string{"go", "test", "./..."})
	if err != nil {
		t.Fatal(err)
	}
	for _, must := range []string{"--rm", "--network=none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=256", "--memory=512m", "--cpus=1"} {
		if !slices.Contains(args, must) {
			t.Fatalf("missing hardening flag %q in %v", must, args)
		}
	}
	absDir, _ := filepath.Abs(dir)
	mount := fmt.Sprintf("%s:/work:rw", absDir)
	if !slices.Contains(args, mount) {
		t.Fatalf("missing isolated workspace mount %q in %v", mount, args)
	}
	if slices.ContainsFunc(args, func(s string) bool { return strings.Contains(s, "docker.sock") }) {
		t.Fatal("sandbox must never mount docker socket")
	}
	if _, err := sandboxArgs(dir, "", []string{"echo"}); err == nil {
		t.Fatal("expected error for empty image")
	}
	if _, err := sandboxArgs(dir, "bad image;rm -rf /", []string{"echo"}); err == nil {
		t.Fatal("expected error for invalid image")
	}
	if _, err := sandboxArgs(dir, "alpine:3.20", nil); err == nil {
		t.Fatal("expected error for empty command")
	}
	// Calling checkDocker with a missing PATH binary must fail closed with exit code 6.
	t.Setenv("PATH", t.TempDir())
	_, err = checkDocker(context.Background())
	if prob, ok := err.(problem); !ok || prob.Code != 6 {
		t.Fatalf("expected fail-closed code 6, got %v", err)
	}
	_ = time.Second
}
