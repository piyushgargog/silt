package team

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func gzipBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestVCSServerStreamingAndDiff(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pid := "5a47aee5-c014-4188-8d78-dd8df2a79848"
	srv := Server{
		DB:       db,
		Identity: func(ctx context.Context, raw string) (string, error) { return raw, nil },
		Roles:    Roles{pid: {"alice": "owner"}},
	}
	if err = srv.Init(); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	base := ts.URL + "/v1/projects/" + pid + "/vcs"
	doAuth := func(method, url string, body []byte) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, url, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer alice")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	// Upload valid gzipped blob -> 204.
	data := []byte("hello streaming sha256")
	sum := sha256.Sum256(data)
	h1 := hex.EncodeToString(sum[:])
	gz := gzipBytes(t, data)
	res := doAuth("PUT", base+"/blobs/"+h1, gz)
	res.Body.Close()
	if res.StatusCode != 204 {
		t.Fatalf("expected 204 for valid gzip blob, got %d", res.StatusCode)
	}

	// Upload tampered gzipped blob under same hash -> 400.
	badGZ := gzipBytes(t, []byte("tampered payload"))
	res = doAuth("PUT", base+"/blobs/"+h1, badGZ)
	res.Body.Close()
	if res.StatusCode != 400 {
		t.Fatalf("expected 400 for tampered gzip blob, got %d", res.StatusCode)
	}

	// Upload two snapshots for server-side diff + selective tree query.
	h2 := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	s1 := map[string]any{"id": "s1", "tree": map[string]string{"src/a.go": h1, "docs/old.md": h1}}
	s2 := map[string]any{"id": "s2", "tree": map[string]string{"src/a.go": h2, "src/b.go": h1, "docs/new.md": h1}}
	for _, s := range []map[string]any{s1, s2} {
		b, _ := json.Marshal(s)
		res = doAuth("PUT", base+"/snapshots/"+s["id"].(string), b)
		res.Body.Close()
		if res.StatusCode != 204 {
			t.Fatalf("expected 204 uploading %s, got %d", s["id"], res.StatusCode)
		}
	}

	for _, tc := range []struct {
		tip, expect string
		want        int
	}{
		{"s1", "s2", 412}, {"s1", "", 200}, {"s2", "", 412}, {"s2", "s1", 200}, {"s1", "s1", 412},
	} {
		body, _ := json.Marshal(map[string]string{"snap_id": tc.tip, "expect": tc.expect})
		res = doAuth("PUT", base+"/refs/main", body)
		res.Body.Close()
		if res.StatusCode != tc.want {
			t.Fatalf("ref update %+v got %d", tc, res.StatusCode)
		}
	}
	// Selective tree endpoint: prefix=src/ returns only src/* files.
	res = doAuth("GET", base+"/snapshots/s2/tree?prefix=src/", nil)
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("expected 200 from /tree, got %d", res.StatusCode)
	}
	var treeResp struct {
		Tree map[string]string `json:"tree"`
	}
	if err = json.NewDecoder(res.Body).Decode(&treeResp); err != nil {
		t.Fatal(err)
	}
	if len(treeResp.Tree) != 2 || treeResp.Tree["src/a.go"] != h2 || treeResp.Tree["src/b.go"] != h1 {
		t.Fatalf("unexpected selective tree response: %+v", treeResp.Tree)
	}

	// Server-side diff endpoint: prefix=src/ returns only src/ changes.
	res2 := doAuth("GET", base+"/diff?from=s1&to=s2&prefix=src/", nil)
	defer res2.Body.Close()
	if res2.StatusCode != 200 {
		t.Fatalf("expected 200 from /diff, got %d", res2.StatusCode)
	}
	var diffResp struct {
		Added    []string `json:"added"`
		Modified []string `json:"modified"`
		Deleted  []string `json:"deleted"`
	}
	if err = json.NewDecoder(res2.Body).Decode(&diffResp); err != nil {
		t.Fatal(err)
	}
	if len(diffResp.Added) != 1 || diffResp.Added[0] != "src/b.go" ||
		len(diffResp.Modified) != 1 || diffResp.Modified[0] != "src/a.go" ||
		len(diffResp.Deleted) != 0 {
		t.Fatalf("unexpected server-side diff response: %+v", diffResp)
	}
}

func TestAssetBackpressureAndIsolation(t *testing.T) {
	s := Server{AssetDir: t.TempDir(), assetSlots: make(chan struct{}, 1)}
	data := []byte("release")
	sum := sha256.Sum256(data)
	key := hex.EncodeToString(sum[:])
	request := func(method, project string, b []byte, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		s.largeFile(w, httptest.NewRequest(method, "/", bytes.NewReader(b)), project, key, "owner")
		if w.Code != want {
			t.Fatalf("%s got %d want %d", method, w.Code, want)
		}
		if want == 503 && w.Header().Get("Retry-After") == "" {
			t.Fatal("missing retry delay")
		}
	}
	s.assetSlots <- struct{}{}
	request("PUT", "one", data, 503)
	<-s.assetSlots
	request("PUT", "one", nil, 422)
	request("GET", "one", nil, 404)
	request("PUT", "one", data, 204)
	request("GET", "two", nil, 404)
	request("GET", "one", nil, 200)
}
