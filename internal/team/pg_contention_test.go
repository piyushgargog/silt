package team

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

// TestMultiWriterAndLeaseContention verifies optimistic PUT fencing and shared
// lease exclusivity under parallel writers on SQLite and live PostgreSQL 17.
func TestMultiWriterAndLeaseContention(t *testing.T) {
	driver, dsn := "sqlite", ":memory:"
	if pg := os.Getenv("SILTPM_TEST_POSTGRES"); pg != "" {
		driver, dsn = "pgx", pg
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if driver == "sqlite" {
		db.SetMaxOpenConns(1)
	}

	pid := uuid.NewString()
	roles := map[string]string{"agent-0": "owner"}
	for i := 1; i < 12; i++ {
		roles[fmt.Sprintf("agent-%d", i)] = "contributor"
	}
	srv := Server{
		DB:       db,
		Identity: func(ctx context.Context, raw string) (string, error) { return raw, nil },
		Roles:    Roles{pid: roles},
	}
	if err = srv.Init(); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	base := ts.URL + "/v1/projects/" + pid
	do := func(method, url, user, ifMatch, body string) int {
		req, err := http.NewRequest(method, url, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+user)
		if ifMatch != "" {
			req.Header.Set("If-Match", ifMatch)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}

	// Seed project at rev 1 with task T1 (UID u1).
	seed := fmt.Sprintf(`{"Schema":1,"ID":"%s","Name":"Contention","Priority":"normal","State":"active","Mode":"tasks","Tasks":[{"ID":"T1","UID":"11111111-1111-4111-8111-111111111111","Title":"Hot","State":"ready","Priority":"normal","Weight":1}],"Entries":[]}`, pid)
	if code := do("PUT", base, "agent-0", `"0"`, seed); code != 204 {
		t.Fatalf("seed PUT failed: %d", code)
	}

	// 1. 12 concurrent writers racing on If-Match: "1" -> EXACTLY 1 wins (204), 11 get 412!
	var wins, conflicts atomic.Int32
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			body := fmt.Sprintf(`{"Schema":1,"ID":"%s","Name":"Contention-%d","Priority":"normal","State":"active","Mode":"tasks","Tasks":[{"ID":"T1","UID":"11111111-1111-4111-8111-111111111111","Title":"Hot","State":"ready","Priority":"normal","Weight":1}],"Entries":[]}`, pid, n)
			code := do("PUT", base, fmt.Sprintf("agent-%d", n), `"1"`, body)
			switch code {
			case 204:
				wins.Add(1)
			case 412:
				conflicts.Add(1)
			default:
				t.Errorf("unexpected PUT status %d from agent-%d", code, n)
			}
		}(i)
	}
	wg.Wait()
	if wins.Load() != 1 || conflicts.Load() != 11 {
		t.Fatalf("optimistic PUT race broken: wins=%d conflicts=%d (want 1/11)", wins.Load(), conflicts.Load())
	}

	// 2. 12 concurrent lease claims on the same task -> EXACTLY 1 wins (200), 11 get 409!
	var leaseWins, leaseConflicts atomic.Int32
	for i := range 12 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			proof := strings.Repeat(fmt.Sprintf("%x", n%16), 64)
			body := fmt.Sprintf(`{"proof":"%s","action":"claim","revision":2,"seconds":60}`, proof)
			code := do("POST", base+"/claims/11111111-1111-4111-8111-111111111111", fmt.Sprintf("agent-%d", n), "", body)
			switch code {
			case 200:
				leaseWins.Add(1)
			case 409:
				leaseConflicts.Add(1)
			default:
				t.Errorf("unexpected claim status %d from agent-%d", code, n)
			}
		}(i)
	}
	wg.Wait()
	if leaseWins.Load() != 1 || leaseConflicts.Load() != 11 {
		t.Fatalf("lease contention race broken: wins=%d conflicts=%d (want 1/11)", leaseWins.Load(), leaseConflicts.Load())
	}
}
