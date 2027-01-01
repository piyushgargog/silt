package siltpm

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVCSShowUndoArchiveGrep(t *testing.T) {
	workspaceFixture(t)
	putTest(t, "hello.go", "package main\nfunc Greet() string { return \"needle-v1\" }\n")
	putTest(t, "bin.dat", string([]byte{0x00, 0x01, 0x02, 0xff}))
	s1 := invoke(t, 0, "snap", "save", "first snapshot", "--agent", "claude")["data"].(map[string]any)["id"].(string)

	putTest(t, "hello.go", "package main\nfunc Greet() string { return \"updated-v2\" }\n")
	putTest(t, "extra.txt", "second file\n")
	s2 := invoke(t, 0, "snap", "save", "second snapshot", "--agent", "codex")["data"].(map[string]any)["id"].(string)

	// 1. snap show (with short prefix + --patch)
	shown := invoke(t, 0, "snap", "show", s2[:10], "--patch")["data"].(map[string]any)
	if shown["id"].(string) != s2 || shown["agent"].(string) != "codex" {
		t.Fatalf("unexpected show metadata: %v", shown)
	}
	if !strings.Contains(shown["patch"].(string), "updated-v2") {
		t.Fatalf("expected patch diff in snap show --patch, got %q", shown["patch"])
	}

	// 2. snap grep searches historical s1 WITHOUT touching working tree!
	hits := invoke(t, 0, "snap", "grep", "NEEDLE-v1", s1[:10], "-i")["data"].([]any)
	if len(hits) != 1 {
		t.Fatalf("expected 1 grep hit in s1, got %v", hits)
	}
	checkTest(t, "hello.go", "package main\nfunc Greet() string { return \"updated-v2\" }\n")

	// 3. snap archive (.zip and .tar.gz)
	zipOut := filepath.Join(t.TempDir(), "rel.zip")
	invoke(t, 0, "snap", "archive", s1[:10], "--out", zipOut)
	zr, err := zip.OpenReader(zipOut)
	if err != nil {
		t.Fatal(err)
	}
	var zipNames []string
	for _, f := range zr.File {
		zipNames = append(zipNames, f.Name)
	}
	zr.Close()
	if len(zipNames) != 2 {
		t.Fatalf("expected 2 files in zip archive of s1, got %v", zipNames)
	}

	tarOut := filepath.Join(t.TempDir(), "rel.tar.gz")
	invoke(t, 0, "snap", "archive", s2[:10], "--out", tarOut)
	tf, err := os.Open(tarOut)
	if err != nil {
		t.Fatal(err)
	}
	gr, err := gzip.NewReader(tf)
	if err != nil {
		tf.Close()
		t.Fatal(err)
	}
	tr := tar.NewReader(gr)
	var tarNames []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		tarNames = append(tarNames, hdr.Name)
	}
	gr.Close()
	tf.Close()
	if len(tarNames) != 3 {
		t.Fatalf("expected 3 files in tar.gz archive of s2, got %v", tarNames)
	}

	// 4. snap undo (soft keeps working edits; --hard restores working tree!)
	invoke(t, 0, "snap", "undo")
	if got := vcsBranchTip(".", "main"); got != s1 {
		t.Fatalf("soft undo expected tip %s, got %s", s1, got)
	}
	checkTest(t, "hello.go", "package main\nfunc Greet() string { return \"updated-v2\" }\n")
	// Re-save s2b, then hard undo -> restores s1 content on disk!
	invoke(t, 0, "snap", "save", "re-save")
	invoke(t, 0, "snap", "undo", "--hard")
	checkTest(t, "hello.go", "package main\nfunc Greet() string { return \"needle-v1\" }\n")
	invoke(t, 0, "snap", "fsck")
}
