package team

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/piyushgargog/silt/internal/siltpm"
)

// Run the public command parser, transport, storage and checkout together.
// This test is serial because the CLI uses the process cwd and stdout.
func TestVCSHTTPSRoundTrip(t *testing.T) {
	t.Setenv("SILTPM_HOME", t.TempDir())
	t.Chdir(t.TempDir())
	cli := func(want int, args ...string) map[string]any {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		out := make(chan []byte, 1)
		go func() { data, _ := io.ReadAll(r); out <- data }()
		code := func() int {
			prev := os.Stdout
			os.Stdout = w
			defer func() { os.Stdout = prev; w.Close() }()
			return siltpm.Main(append([]string{"--json"}, args...))
		}()
		data := <-out
		r.Close()
		var result struct {
			OK   bool
			Data any
		}
		if err := json.Unmarshal(data, &result); err != nil || code != want || result.OK != (want == 0) {
			t.Fatalf("%v exit %d want %d: %s (%v)", args, code, want, data, err)
		}
		m, _ := result.Data.(map[string]any)
		return m
	}
	id := cli(0, "init", "RoundTrip")["ID"].(string)
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	s := Server{DB: db, AssetDir: t.TempDir(), Identity: func(_ context.Context, token string) (string, error) { return token, nil }, Roles: Roles{id: {"owner": "owner", "view": "viewer"}}}
	if err = s.Init(); err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	var mu sync.Mutex
	var requests []string
	var corruptPath string
	var editDuringFetch bool
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+filepath.Base(r.URL.Path))
		corrupt := r.URL.Path == corruptPath
		edit := editDuringFetch
		editDuringFetch = false
		mu.Unlock()
		if edit {
			if err := os.WriteFile("docs/a.md", []byte("agent edit"), 0644); err != nil {
				t.Error(err)
			}
		}
		if corrupt {
			_, _ = w.Write([]byte("bad blob"))
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer ts.Close()
	take := func() []string { mu.Lock(); defer mu.Unlock(); r := requests; requests = nil; return r }
	// Use only this test server's CA. Keep HTTPS verification enabled.
	old := http.DefaultTransport
	http.DefaultTransport = ts.Client().Transport
	defer func() { http.DefaultTransport = old }()
	t.Setenv("SILTPM_SERVER", ts.URL)
	t.Setenv("SILTPM_TOKEN", "owner")
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	assetBase := ts.URL + "/v1/projects/" + id + "/vcs/lfs"
	write("one.bin", "hello")
	write("two.bin", "hello")
	write("hidden.bin", "ignored")
	write(".siltpmignore", "hidden.bin\n")
	cli(0, "snap", "lfs", "track", "*.bin")
	t.Setenv("ASSET_USER", "view")
	cli(5, "snap", "lfs", "push", "--remote", assetBase, "--token-env", "ASSET_USER")
	put := cli(0, "snap", "lfs", "push", "--remote", assetBase, "--token-env", "SILTPM_TOKEN")
	if put["pushed"] != float64(1) || len(put["files"].([]any)) != 2 {
		t.Fatal(put)
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte("hello")))
	dst := filepath.Join(t.TempDir(), "out")
	pull := []string{"snap", "lfs", "pull", hash, "--remote", assetBase, "--token-env", "ASSET_USER", "--out", dst}
	cli(0, pull...)
	cli(4, pull...)
	if b, e := os.ReadFile(dst); e != nil || string(b) != "hello" {
		t.Fatal("asset transfer failed")
	}
	write(filepath.Join(s.AssetDir, id, hash), "corrupt")
	cli(7, pull...)
	cli(2, "snap", "lfs", "pull", hash, "--remote", "http://example.invalid")
	cli(2, "snap", "lfs", "pull", "../"+hash[:61], "--remote", assetBase)
	cli(6, "snap", "lfs", "push", "--remote", "one.bin")
	for _, f := range []string{"one.bin", "two.bin", "hidden.bin", ".siltpmignore"} {
		if e := os.Remove(f); e != nil {
			t.Fatal(e)
		}
	}
	take()
	const doc = "guide\n"
	const src = "package app\n"
	write("docs/a.md", "first\n")
	write("src/app.go", src)
	first := cli(0, "snap", "save", "first")["id"].(string)
	write("docs/a.md", doc)
	write("src/new.go", "package extra\n")
	second := cli(0, "snap", "save", "second")["id"].(string)
	cli(0, "snap", "remote", "add", "origin", ts.URL)
	cli(0, "snap", "tag", "v1.0.0", first, "-m", "docs")
	cli(0, "snap", "push", "origin", "--tags")
	cli(0, "snap", "push", "origin", "main")
	take()
	t.Chdir(t.TempDir())
	cli(0, "link", "--project", id)
	cli(0, "snap", "remote", "add", "origin", ts.URL)
	d := cli(0, "snap", "remote", "diff", "origin", first, second, "--prefix", "docs/")
	if d["from"] != first || d["to"] != second || fmt.Sprint(d["modified"]) != "[docs/a.md]" || fmt.Sprint(d["added"]) != "[]" || fmt.Sprint(d["deleted"]) != "[]" {
		t.Fatal(d)
	}
	if got := take(); !slices.Equal(got, []string{"GET diff"}) {
		t.Fatalf("remote diff fetched extra data: %v", got)
	}
	result := cli(0, "snap", "pull", "origin", "main", "--sparse", "docs/")
	if result["tip"] != second || result["blobs"] != float64(2) {
		t.Fatalf("unexpected sparse pull %v", result)
	}
	check := func(path, expected string) {
		t.Helper()
		data, e := os.ReadFile(path)
		if e != nil || string(data) != expected {
			t.Fatalf("%s: %q (%v)", path, data, e)
		}
	}
	check("docs/a.md", doc)
	if _, e := os.Stat("src/app.go"); !os.IsNotExist(e) {
		t.Fatalf("unexpected src file: %v", e)
	}
	srcHash := fmt.Sprintf("%x", sha256.Sum256([]byte(src)))
	if slices.Contains(take(), "GET "+srcHash) {
		t.Fatal("sparse pull downloaded excluded content")
	}
	// All manifests are cached now, but the excluded blobs are still missing.
	mu.Lock()
	corruptPath = "/v1/projects/" + id + "/vcs/blobs/" + srcHash
	mu.Unlock()
	cli(7, "snap", "pull", "origin", "main", "--sparse", "src/app.go")
	mu.Lock()
	corruptPath = ""
	mu.Unlock()
	if got := cli(0, "snap", "sparse"); fmt.Sprint(got["prefixes"]) != "[docs]" {
		t.Fatalf("failed pull changed sparse filter: %v", got)
	}
	check("docs/a.md", doc)
	if _, e := os.Stat("src/app.go"); !os.IsNotExist(e) {
		t.Fatalf("failed pull materialized bad file: %v", e)
	}
	take()
	full := cli(0, "snap", "pull", "origin", "main", "--full")
	if full["snapshots"] != float64(0) || full["blobs"] != float64(2) {
		t.Fatalf("unexpected full pull %v", full)
	}
	check("src/app.go", src)
	check("src/new.go", "package extra\n")
	requestsFull := take()
	slices.Sort(requestsFull)
	want := []string{"GET main", "GET " + srcHash, fmt.Sprintf("GET %x", sha256.Sum256([]byte("package extra\n")))}
	slices.Sort(want)
	if !slices.Equal(requestsFull, want) {
		t.Fatalf("full pull fetched %v, want only %v", requestsFull, want)
	}
	if got := cli(0, "snap", "pull", "origin", "main"); got["blobs"] != float64(0) {
		t.Fatal(got)
	}
	if got := take(); !slices.Equal(got, []string{"GET main"}) {
		t.Fatalf("unexpected repeated transfer: %v", got)
	}
	mu.Lock()
	editDuringFetch = true
	mu.Unlock()
	cli(4, "snap", "pull", "origin", "main", "--sparse", "src/")
	check("docs/a.md", "agent edit")
	check("src/app.go", src)
	if got := cli(0, "snap", "pull", "origin", "--tags"); got["tags"] != float64(1) {
		t.Fatal(got)
	}
	check("docs/a.md", "agent edit")
	if got := cli(0, "snap", "tag", "local", "v1.0.0"); got["snapshot"] != first {
		t.Fatal(got)
	}
	cli(0, "snap", "tag", "--force", "v1.0.0", second)
	cli(4, "snap", "push", "origin", "--tags")
}
