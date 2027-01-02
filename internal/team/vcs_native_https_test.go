package team

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/piyushgargog/silt/internal/siltpm"
)

func TestVCSNativeHTTPSPublishRetryAndClone(t *testing.T) {
	t.Setenv("SILTPM_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir()) // Guarantee zero git binary available.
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

	id := cli(0, "init", "NativeHTTPS")["ID"].(string)
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	s := Server{
		DB:       db,
		AssetDir: t.TempDir(),
		Identity: func(_ context.Context, token string) (string, error) { return token, nil },
		Roles:    Roles{id: {"owner": "owner"}},
	}
	if err = s.Init(); err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	var failOnce atomic.Bool
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == http.MethodPost || r.Method == http.MethodPut) && failOnce.CompareAndSwap(true, false) {
			http.Error(w, "temporary outage", http.StatusInternalServerError)
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer ts.Close()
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
	write(".siltpmattributes", "*.txt text eol=lf\n*.bin binary\n")
	write("docs/readme.txt", "hello\r\n")
	write("src/code.txt", "package main\r\n")
	write("assets/raw.bin", "RAWBIN")
	cli(0, "snap", "remote", "add", "origin", ts.URL)

	// 1. Transient failure exits non-zero; retry succeeds cleanly without duplicating milestone.
	failOnce.Store(true)
	cli(6, "snap", "publish", "first https", "--native")
	pub := cli(0, "snap", "publish", "first https", "--native")
	firstID := pub["snapshot"].(string)
	if firstID == "" {
		t.Fatalf("expected snapshot id, got %+v", pub)
	}
	again := cli(0, "snap", "publish", "noop", "--native")
	if again["snapshot"] != firstID {
		t.Fatalf("expected unchanged snapshot %s on clean retry, got %+v", firstID, again)
	}

	// 2. Native HTTPS clone into a fresh home + directory (with --sparse).
	t.Setenv("SILTPM_HOME", t.TempDir())
	cloneDst := filepath.Join(t.TempDir(), "https-clone")
	cli(0, "snap", "clone", ts.URL, cloneDst, "--project-id", id, "--name", "https-clone", "--sparse", "docs/")
	b, err := os.ReadFile(filepath.Join(cloneDst, "docs", "readme.txt"))
	if err != nil || string(b) != "hello\n" {
		t.Fatalf("expected LF-normalized docs/readme.txt in HTTPS clone, got %q (%v)", string(b), err)
	}
	if _, err := os.Stat(filepath.Join(cloneDst, "src", "code.txt")); !os.IsNotExist(err) {
		t.Fatalf("unexpected src/code.txt in sparse HTTPS clone: %v", err)
	}
	t.Chdir(cloneDst)
	fsck := cli(0, "snap", "fsck")
	if fsck["blobs_checked"] != float64(1) {
		t.Fatalf("expected sparse fsck to check only docs/readme.txt (1 blob), got %+v", fsck)
	}
	// Expanding sparse checkout to --full fetches remaining blobs and fsck verifies all 4.
	cli(0, "snap", "pull", "origin", "main", "--full")
	if _, err := os.Stat(filepath.Join(cloneDst, "src", "code.txt")); err != nil {
		t.Fatalf("expected src/code.txt after --full pull: %v", err)
	}
	fsckFull := cli(0, "snap", "fsck")
	if fsckFull["blobs_checked"] != float64(4) {
		t.Fatalf("expected full fsck to check 4 blobs, got %+v", fsckFull)
	}
}

func TestVCSHTTPSPushAfterPackPrune(t *testing.T) {
	t.Setenv("SILTPM_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir()) // Zero git binary available.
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

	id := cli(0, "init", "PackedHTTPS")["ID"].(string)
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	s := Server{
		DB:       db,
		AssetDir: t.TempDir(),
		Identity: func(_ context.Context, token string) (string, error) { return token, nil },
		Roles:    Roles{id: {"owner": "owner"}},
	}
	if err = s.Init(); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(s.Handler())
	defer ts.Close()
	old := http.DefaultTransport
	http.DefaultTransport = ts.Client().Transport
	defer func() { http.DefaultTransport = old }()

	t.Setenv("SILTPM_SERVER", ts.URL)
	t.Setenv("SILTPM_TOKEN", "owner")

	payload := "package main\nfunc main() {}\n"
	if err := os.WriteFile("main.go", []byte(payload), 0644); err != nil {
		t.Fatal(err)
	}
	cli(0, "snap", "save", "packed v1")
	cli(0, "snap", "pack", "--verify", "--prune", "--force")
	cli(0, "snap", "remote", "add", "origin", ts.URL)
	cli(0, "snap", "push", "origin", "main")

	// Clone into a fresh directory and verify packed blob transferred cleanly.
	t.Setenv("SILTPM_HOME", t.TempDir())
	dst := filepath.Join(t.TempDir(), "from-packed")
	cli(0, "snap", "clone", ts.URL, dst, "--project-id", id, "--name", "from-packed")
	got, err := os.ReadFile(filepath.Join(dst, "main.go"))
	if err != nil || string(got) != payload {
		t.Fatalf("expected cloned main.go %q, got %q (%v)", payload, string(got), err)
	}
}
