package macos

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSpotlightFallbackHonorsKindAndFailsClosed(t *testing.T) {
	// Nonexistent --in must fail closed
	if _, _, _, err := Search(SpotlightOptions{Query: "foo", InDir: "/nonexistent_agrep_test_dir_xyz"}); err == nil {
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
