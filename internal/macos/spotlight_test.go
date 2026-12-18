package macos

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSpotlightFallbackHonorsKindAndFailsClosed(t *testing.T) {
	// Nonexistent --in must fail closed
	if _, _, _, err := Search(SpotlightOptions{Query: "foo", InDir: "/nonexistent_tokgrep_test_dir_xyz"}); err == nil {
		t.Fatalf("expected error for nonexistent --in directory")
	}

	// Literal "~" must expand without error
	if dir, err := expandExistingDir("~"); err != nil || dir == "" || strings.HasSuffix(dir, "/~") {
		t.Fatalf("failed to expand literal ~: dir=%q err=%v", dir, err)
	}

	// fs_fallback must honor --kind pdf and exclude .go/.ts files
	tmp := t.TempDir()
	_ = os.WriteFile(filepath.Join(tmp, "code.go"), []byte("package main"), 0644)
	_ = os.WriteFile(filepath.Join(tmp, "report.pdf"), []byte("%PDF-1.4"), 0644)
	out, hits, _, err := Search(SpotlightOptions{Recent: "1h", Kind: "pdf", InDir: tmp})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || !strings.HasSuffix(hits[0].Path, "report.pdf") {
		t.Fatalf("expected only report.pdf under --kind pdf, got %+v\n%s", hits, out)
	}
}

func TestFilesystemFallbackWithoutMdfind(t *testing.T) {
	if _, _, _, err := searchWithBackend(SpotlightOptions{Query: "report"}, false); err == nil {
		t.Fatalf("expected error when non-darwin backend runs without --in")
	}

	tmp := t.TempDir()
	_ = os.WriteFile(filepath.Join(tmp, "handler.go"), []byte("package main"), 0644)
	_ = os.WriteFile(filepath.Join(tmp, "notes.txt"), []byte("hello"), 0644)
	out, hits, _, err := searchWithBackend(SpotlightOptions{Query: "handler", Kind: "code", InDir: tmp}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || !strings.HasSuffix(hits[0].Path, "handler.go") || !strings.Contains(out, "fs_walk") {
		t.Fatalf("expected fs_walk hit for handler.go, got hits=%+v out=%s", hits, out)
	}

	// fs_walk skips Library/.venv when walking parent dir, but honors explicit Library target
	_ = os.MkdirAll(filepath.Join(tmp, "Library", "Caches"), 0755)
	_ = os.MkdirAll(filepath.Join(tmp, ".venv"), 0755)
	_ = os.WriteFile(filepath.Join(tmp, "Library", "hidden_lib.go"), []byte("package lib"), 0644)
	_ = os.WriteFile(filepath.Join(tmp, ".venv", "venv_lib.go"), []byte("package venv"), 0644)
	_, parentHits, _, err := searchWithBackend(SpotlightOptions{Query: "lib", Kind: "code", InDir: tmp}, false)
	if err != nil || len(parentHits) != 0 {
		t.Fatalf("expected parent fs_walk to skip Library and .venv, got err=%v hits=%+v", err, parentHits)
	}
	_, explicitHits, _, err := searchWithBackend(SpotlightOptions{Query: "hidden_lib", Kind: "code", InDir: filepath.Join(tmp, "Library")}, false)
	if err != nil || len(explicitHits) != 1 {
		t.Fatalf("expected explicit Library --in to find hidden_lib.go, got err=%v hits=%+v", err, explicitHits)
	}
}
