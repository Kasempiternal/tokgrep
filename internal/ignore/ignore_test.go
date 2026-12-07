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

func TestAncestorGitignoreAndBundleSuffixes(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	gi := "build-archive/\nPackages/\n!apps/ios/*/Packages/\n**/generated/**\n"
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(gi), 0644); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(repo, "apps", "ios", "Yaybo")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}

	m := New(sub, false, false)

	// Inherited root .gitignore must skip build-archive/ and respect negated !apps/ios/*/Packages/
	if !m.ShouldSkipDir("build-archive", "build-archive") {
		t.Fatal("expected ancestor gitignore to skip build-archive/")
	}
	if m.ShouldSkipDir("Packages", "Packages") {
		t.Fatal("expected negated !apps/ios/*/Packages/ to keep Packages/")
	}
	if !m.ShouldSkipFileName("a/generated/foo.swift", "foo.swift") {
		t.Fatal("expected **/generated/** glob to skip nested generated file")
	}
	for _, bundle := range []string{"App.xcarchive", "Test-1.xcresult", "Kit.xcframework", "App.app.dSYM"} {
		if !m.ShouldSkipDir(bundle, bundle) {
			t.Fatalf("expected Apple bundle dir %s to be skipped", bundle)
		}
	}
	for _, extFile := range []string{"voice.m4a", "icon.heic", "release.ipa", "scene.usdz", "model.blend"} {
		if !m.ShouldSkipFileName(extFile, extFile) {
			t.Fatalf("expected media/binary asset %s to be skipped", extFile)
		}
	}
}
