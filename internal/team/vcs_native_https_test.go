package team

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

func TestVCSHTTPSProjectDiscoveryAndLSRemote(t *testing.T) {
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

	id := cli(0, "init", "SlugApp")["ID"].(string)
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

	// Publish project metadata revision so GET /v1/projects resolves "SlugApp" by name.
	cli(0, "sync", "--publish")

	if err := os.WriteFile("hello.txt", []byte("hi\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mainSnap := cli(0, "snap", "save", "main v1")["id"].(string)
	cli(0, "snap", "branch", "agent/T1")
	cli(0, "snap", "switch", "agent/T1")
	if err := os.WriteFile("hello.txt", []byte("hi agent\n"), 0644); err != nil {
		t.Fatal(err)
	}
	agentSnap := cli(0, "snap", "save", "agent v1")["id"].(string)

	cli(0, "snap", "remote", "add", "origin", ts.URL)
	cli(0, "snap", "push", "origin", "main")
	cli(0, "snap", "push", "origin", "agent/T1")

	// 1. ls-remote lists both remote lanes on HTTPS siltpmd (no Git needed).
	ls := cli(0, "snap", "ls-remote", "origin")
	refs := ls["refs"].([]any)
	if len(refs) != 2 {
		t.Fatalf("expected 2 remote refs, got %+v", refs)
	}
	if refs[0].(map[string]any)["branch"] != "agent/T1" || refs[0].(map[string]any)["snap_id"] != agentSnap {
		t.Fatalf("unexpected agent ref: %+v", refs[0])
	}
	if refs[1].(map[string]any)["branch"] != "main" || refs[1].(map[string]any)["snap_id"] != mainSnap {
		t.Fatalf("unexpected main ref: %+v", refs[1])
	}

	// 2. Clone by project NAME (no UUID required!).
	t.Setenv("SILTPM_HOME", t.TempDir())
	dst := filepath.Join(t.TempDir(), "by-slug")
	cli(0, "snap", "clone", ts.URL, dst, "--project", "slugapp", "--name", "by-slug")
	got, err := os.ReadFile(filepath.Join(dst, "hello.txt"))
	if err != nil || string(got) != "hi\n" {
		t.Fatalf("expected slug-cloned hello.txt, got %q (%v)", string(got), err)
	}

	// 3. Non-member cannot discover project existence (returns empty -> exit 3).
	t.Setenv("SILTPM_TOKEN", "outsider")
	dst2 := filepath.Join(t.TempDir(), "denied")
	cli(3, "snap", "clone", ts.URL, dst2, "--project", "SlugApp", "--name", "denied")
}

func TestVCSHTTPSBatchBundleWireProtocol(t *testing.T) {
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

	id := cli(0, "init", "BatchApp")["ID"].(string)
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
		Roles:    Roles{id: {"owner": "owner", "view": "viewer"}},
	}
	if err = s.Init(); err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	var mu sync.Mutex
	var counts map[string]int = map[string]int{}
	var hideBatch atomic.Bool
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if hideBatch.Load() && (strings.HasSuffix(p, "/blobs/missing") || strings.HasSuffix(p, "/blobs/bundle") || strings.HasSuffix(p, "/blobs/fetch")) {
			http.NotFound(w, r)
			return
		}
		key := r.Method
		switch {
		case strings.HasSuffix(p, "/blobs/missing"):
			key += " missing"
		case strings.HasSuffix(p, "/blobs/bundle"):
			key += " bundle"
		case strings.HasSuffix(p, "/blobs/fetch"):
			key += " fetch"
		case strings.Contains(p, "/blobs/"):
			key += " blob-single"
		default:
			key += " other"
		}
		mu.Lock()
		counts[key]++
		mu.Unlock()
		h.ServeHTTP(w, r)
	}))
	defer ts.Close()
	old := http.DefaultTransport
	http.DefaultTransport = ts.Client().Transport
	defer func() { http.DefaultTransport = old }()

	t.Setenv("SILTPM_SERVER", ts.URL)
	t.Setenv("SILTPM_TOKEN", "owner")

	for i := 0; i < 12; i++ {
		if err := os.WriteFile(fmt.Sprintf("f%02d.txt", i), []byte(fmt.Sprintf("file content %d\n", i)), 0644); err != nil {
			t.Fatal(err)
		}
	}
	cli(0, "snap", "save", "12 files")
	cli(0, "snap", "remote", "add", "origin", ts.URL)
	cli(0, "snap", "push", "origin", "main")

	mu.Lock()
	if counts["POST missing"] != 1 || counts["POST bundle"] != 1 || counts["PUT blob-single"] != 0 || counts["HEAD blob-single"] != 0 {
		t.Fatalf("expected 1 batch missing + 1 batch bundle push (0 single blob ops), got %+v", counts)
	}
	counts = map[string]int{}
	mu.Unlock()

	// Clone 12 files -> exactly 1 POST fetch (0 single GET blob ops).
	t.Setenv("SILTPM_HOME", t.TempDir())
	dst := filepath.Join(t.TempDir(), "batch-clone")
	cli(0, "snap", "clone", ts.URL, dst, "--project-id", id, "--name", "batch-clone")
	mu.Lock()
	if counts["POST fetch"] != 1 || counts["GET blob-single"] != 0 {
		t.Fatalf("expected 1 batch fetch (0 single GET blob ops), got %+v", counts)
	}
	counts = map[string]int{}
	mu.Unlock()

	// Fallback check: older server returning 404 on batch endpoints still succeeds via single-object GET.
	hideBatch.Store(true)
	t.Setenv("SILTPM_HOME", t.TempDir())
	dst2 := filepath.Join(t.TempDir(), "legacy-clone")
	cli(0, "snap", "clone", ts.URL, dst2, "--project-id", id, "--name", "legacy-clone")
	mu.Lock()
	if counts["GET blob-single"] != 12 {
		t.Fatalf("expected legacy fallback to fetch 12 single blobs, got %+v", counts)
	}
	mu.Unlock()
	if got, err := os.ReadFile(filepath.Join(dst2, "f11.txt")); err != nil || string(got) != "file content 11\n" {
		t.Fatalf("unexpected legacy clone file: %q (%v)", string(got), err)
	}

	// Viewer cannot upload via /blobs/bundle (403).
	hideBatch.Store(false)
	wire, _ := siltpm.EncodeVCSBlobBundle([]siltpm.VCSBundleEntry{{Hash: strings.Repeat("a", 64), Body: []byte("bad")}})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/projects/"+id+"/vcs/blobs/bundle", strings.NewReader(string(wire)))
	req.Header.Set("Authorization", "Bearer view")
	req.Header.Set("Content-Type", siltpm.VCSBlobBundleMIME)
	res, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 403 {
		t.Fatalf("expected viewer 403 on batch bundle upload, got %d", res.StatusCode)
	}

	// Owner uploading tampered blob in SLBLDL01 bundle gets 400.
	req2, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/projects/"+id+"/vcs/blobs/bundle", strings.NewReader(string(wire)))
	req2.Header.Set("Authorization", "Bearer owner")
	req2.Header.Set("Content-Type", siltpm.VCSBlobBundleMIME)
	res2, err := ts.Client().Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	res2.Body.Close()
	if res2.StatusCode != 400 {
		t.Fatalf("expected 400 for tampered blob inside bundle, got %d", res2.StatusCode)
	}
}
