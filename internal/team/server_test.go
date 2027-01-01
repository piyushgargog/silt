package team

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRevisionAPI(t *testing.T) {
	driver, dsn := "sqlite", ":memory:"
	if os.Getenv("SILTPM_TEST_POSTGRES") != "" {
		driver, dsn = "pgx", os.Getenv("SILTPM_TEST_POSTGRES")
	}
	db, e := sql.Open(driver, dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	id := uuid.NewString()
	server := Server{DB: db, Identity: func(ctx context.Context, raw string) (string, error) { return raw, nil }, Roles: Roles{id: {"alice": "owner", "bob": "viewer", "joe": "contributor"}}}
	if e = server.Init(); e != nil {
		t.Fatal(e)
	}
	handler := server.Handler()
	payload := fmt.Sprintf(`{"Schema":1,"ID":"%s","Name":"Project","Priority":"normal","State":"active","Mode":"tasks","Tasks":[],"Entries":[]}`, id)
	call := func(method, user, tag, body string, want int) {
		t.Helper()
		r := httptest.NewRequest(method, "https://example.org/v1/projects/"+id, strings.NewReader(body))
		if user != "" {
			r.Header.Set("Authorization", "Bearer "+user)
		}
		if tag != "" {
			r.Header.Set("If-Match", tag)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%d expected %d %s", w.Code, want, w.Body.String())
		}
	}
	call("GET", "", "", "", 401)
	call("GET", "mallory", "", "", 403)
	call("GET", "alice", "", "", 404)
	call("PUT", "joe", "\"0\"", payload, 403)
	call("PUT", "alice", "", "", 428)
	call("PUT", "alice", "\"0\"", "{}", 400)
	call("PUT", "alice", "\"0\"", payload, 204)
	call("GET", "bob", "", "", 200)
	call("PUT", "bob", "\"1\"", payload, 403)
	call("PUT", "joe", "\"1\"", payload, 204)
	call("PUT", "alice", "\"1\"", payload, 412)
	uid := uuid.NewString()
	payload = strings.Replace(payload, `"Tasks":[]`, fmt.Sprintf(`"Tasks":[{"ID":"T1","UID":"%s","State":"ready","Priority":"normal","Weight":1,"Title":"Work"}]`, uid), 1)
	call("PUT", "alice", "\"2\"", payload, 204)
	lease := func(user, action, secret string, want int) {
		t.Helper()
		body := fmt.Sprintf(`{"proof":"%s","action":"%s","revision":3,"seconds":60}`, strings.Repeat(secret, 64), action)
		req := httptest.NewRequest("POST", "https://example.org/v1/projects/"+id+"/claims/"+uid, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+user)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, expected %d", user, action, w.Code, want)
		}
	}
	lease("bob", "claim", "x", 403)
	lease("alice", "claim", "a", 200)
	lease("joe", "claim", "b", 409)
	lease("alice", "renew", "a", 200)
	lease("joe", "release", "a", 409)
	lease("alice", "release", "a", 200)
	lease("joe", "claim", "b", 200)
	lease("alice", "check", "a", 409)

	// Verify changes cursor API and RBAC.
	for _, tc := range []struct {
		user, query string
		want, count int
	}{
		{"", "", 401, 0},
		{"mallory", "", 403, 0},
		{"bob", "", 200, 3},
		{"bob", "?after=1", 200, 2},
		{"bob", "?after=3", 200, 0},
		{"bob", "?after=-1", 400, 0},
	} {
		req := httptest.NewRequest("GET", "https://example.org/v1/projects/"+id+"/changes"+tc.query, nil)
		if tc.user != "" {
			req.Header.Set("Authorization", "Bearer "+tc.user)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatalf("changes %s%s: got %d want %d", tc.user, tc.query, w.Code, tc.want)
		}
		if tc.want == 200 {
			var body struct {
				Changes []changeEntry `json:"changes"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Changes) != tc.count {
				t.Fatalf("changes count got %d want %d err=%v", len(body.Changes), tc.count, err)
			}
		}
	}

	// Verify SSE live event stream delivers new revision after PUT.
	ts := httptest.NewServer(handler)
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/v1/projects/"+id+"/events?after=3", nil)
	sseReq.Header.Set("Authorization", "Bearer bob")
	resp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("bad sse status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	scanner := bufio.NewScanner(resp.Body)
	if !scanner.Scan() || !strings.HasPrefix(scanner.Text(), ": connected") {
		t.Fatalf("expected connected comment, got %q", scanner.Text())
	}
	// Publish revision 4 while SSE is connected.
	putReq, _ := http.NewRequest("PUT", ts.URL+"/v1/projects/"+id, strings.NewReader(payload))
	putReq.Header.Set("Authorization", "Bearer alice")
	putReq.Header.Set("If-Match", `"3"`)
	putRes, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatal(err)
	}
	putRes.Body.Close()
	if putRes.StatusCode != 204 {
		t.Fatalf("put rev 4 got %d", putRes.StatusCode)
	}
	var gotData string
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data: ") {
			gotData = line
			break
		}
	}
	if !strings.Contains(gotData, `"rev":4`) {
		t.Fatalf("expected rev 4 SSE event, got %q (err=%v)", gotData, scanner.Err())
	}

	// Verify idempotent operations API + conflict creation + resolution RBAC.
	opID := uuid.NewString()
	opPayload := fmt.Sprintf(`{"op_id":"%s","base_rev":4,"snapshot":%s}`, opID, payload)
	postJSON := func(path, user, body string, want int) string {
		t.Helper()
		req := httptest.NewRequest("POST", "https://example.org/v1/projects/"+id+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+user)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("POST %s (%s): got %d want %d body=%s", path, user, w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	postJSON("/operations", "bob", opPayload, 403)
	res1 := postJSON("/operations", "joe", opPayload, 200)
	if !strings.Contains(res1, `"status":"accepted"`) || !strings.Contains(res1, `"deduplicated":false`) {
		t.Fatalf("unexpected op accept: %s", res1)
	}
	// Replay same op_id must deduplicate without advancing revision.
	res2 := postJSON("/operations", "joe", opPayload, 200)
	if !strings.Contains(res2, `"deduplicated":true`) || !strings.Contains(res2, `"result_rev":5`) {
		t.Fatalf("unexpected op dedup: %s", res2)
	}
	// Stale base_rev creates a persisted conflict record.
	staleOpID := uuid.NewString()
	stalePayload := fmt.Sprintf(`{"op_id":"%s","base_rev":4,"snapshot":%s}`, staleOpID, payload)
	resConflict := postJSON("/operations", "joe", stalePayload, 409)
	var cf struct {
		ConflictID string `json:"conflict_id"`
	}
	if err := json.Unmarshal([]byte(resConflict), &cf); err != nil || cf.ConflictID == "" {
		t.Fatalf("expected conflict_id, got %s err=%v", resConflict, err)
	}
	// Viewer can list open conflicts.
	listReq := httptest.NewRequest("GET", "https://example.org/v1/projects/"+id+"/conflicts?status=open", nil)
	listReq.Header.Set("Authorization", "Bearer bob")
	listW := httptest.NewRecorder()
	handler.ServeHTTP(listW, listReq)
	if listW.Code != 200 || !strings.Contains(listW.Body.String(), cf.ConflictID) {
		t.Fatalf("list conflicts failed: %d %s", listW.Code, listW.Body.String())
	}
	// Contributor cannot resolve; owner can resolve and advance revision to 6.
	resolveBody := `{"resolution":"local","expected_rev":5}`
	postJSON("/conflicts/"+cf.ConflictID+"/resolve", "joe", resolveBody, 403)
	resResolved := postJSON("/conflicts/"+cf.ConflictID+"/resolve", "alice", resolveBody, 200)
	if !strings.Contains(resResolved, `"result_rev":6`) {
		t.Fatalf("unexpected resolve result: %s", resResolved)
	}
	// Resolving again returns 409.
	postJSON("/conflicts/"+cf.ConflictID+"/resolve", "alice", resolveBody, 409)

	// Verify HTTPS VCS blob, snapshot, and ref sync APIs (incl. digest check & RBAC).
	blobData := "hello team vcs\n"
	sum := sha256.Sum256([]byte(blobData))
	blobHash := hex.EncodeToString(sum[:])
	putRaw := func(path, user, body string, want int) {
		t.Helper()
		req := httptest.NewRequest("PUT", "https://example.org/v1/projects/"+id+"/vcs/"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+user)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("PUT vcs/%s (%s): got %d want %d body=%s", path, user, w.Code, want, w.Body.String())
		}
	}
	putRaw("blobs/"+blobHash, "bob", blobData, 403)
	putRaw("blobs/"+blobHash, "joe", "wrong bytes", 400)
	putRaw("blobs/"+blobHash, "joe", blobData, 204)

	snapID := "s0123456789a"
	snapJSON := fmt.Sprintf(`{"id":"%s","branch":"main","message":"hi","tree":{"a.txt":"%s"}}`, snapID, blobHash)
	putRaw("refs/main", "joe", fmt.Sprintf(`{"snap_id":"%s"}`, snapID), 409) // missing snapshot
	putRaw("snapshots/"+snapID, "joe", snapJSON, 204)
	putRaw("refs/main", "joe", fmt.Sprintf(`{"snap_id":"%s"}`, snapID), 200)
	putRaw("refs/main", "joe", fmt.Sprintf(`{"snap_id":"%s","expect":"stale"}`, snapID), 412)
}
