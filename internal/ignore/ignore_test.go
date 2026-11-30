package ignore

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGitignoreLeadingSlashAnchorsToRootOnly(t *testing.T) {
	root := t.TempDir()
	gi := "/tokgrep\n/artifacts/\nbuild_output\nsub/only_here.txt\n*.tmp\n!keep.tmp\n"
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(gi), 0644); err != nil {
		t.Fatal(err)
	}

	m := New(root, false, false)

	// Root-anchored "/tokgrep" must skip root "./tokgrep", NOT "cmd/tokgrep"
	if !m.ShouldSkipFileName("tokgrep", "tokgrep") {
		t.Fatal("expected root /tokgrep binary to be skipped")
	}
	if m.ShouldSkipDir("cmd/tokgrep", "tokgrep") {
		t.Fatal("root-anchored /tokgrep must NOT skip nested cmd/tokgrep directory")
	}
	if m.ShouldSkipFileName("cmd/tokgrep/main.go", "main.go") {
		t.Fatal("cmd/tokgrep/main.go must not be skipped")
	}

	// Root-anchored dir "/artifacts/" must skip root "artifacts", NOT "pkg/artifacts"
	if !m.ShouldSkipDir("artifacts", "artifacts") {
		t.Fatal("expected root /artifacts/ directory to be skipped")
	}
	if m.ShouldSkipDir("pkg/artifacts", "artifacts") {
		t.Fatal("root-anchored /artifacts/ must NOT skip nested pkg/artifacts")
	}

	// Unanchored "build_output" skips at any depth
	if !m.ShouldSkipDir("nested/build_output", "build_output") {
		t.Fatal("expected unanchored build_output to skip at any depth")
	}

	// Negation "!keep.tmp" overrides "*.tmp"
	if !m.ShouldSkipFileName("a/scratch.tmp", "scratch.tmp") {
		t.Fatal("expected scratch.tmp to be skipped")
	}
	if m.ShouldSkipFileName("a/keep.tmp", "keep.tmp") {
		t.Fatal("expected negated keep.tmp NOT to be skipped")
	}
}
