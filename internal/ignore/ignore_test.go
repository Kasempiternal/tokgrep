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
	for _, bundle := range []string{"App.xcarchive", "Test-1.xcresult", "Kit.xcframework", "App.app.dSYM", "DerivedDataCache", "Intermediate"} {
		if !m.ShouldSkipDir(bundle, bundle) {
			t.Fatalf("expected build/cache/bundle dir %s to be skipped", bundle)
		}
	}
	for _, extFile := range []string{"voice.m4a", "icon.heic", "release.ipa", "scene.usdz", "model.blend", "cache.udd", "mesh.uasset", "level.umap", "tex.dds", "arr.npy", "sym.pdb", "weights.sha256", "sum.md5"} {
		if !m.ShouldSkipFileName(extFile, extFile) {
			t.Fatalf("expected media/binary/checksum asset %s to be skipped", extFile)
		}
	}
	if m.ShouldSkipFileNameWithExplicit("weights.sha256", "weights.sha256", true) {
		t.Fatal("expected explicit --ext/-g match to override default checksum exclusion")
	}
}

func TestIndexedGitignoreRulesNegationsAndSubpaths(t *testing.T) {
	root := t.TempDir()
	gi := "cache/\n*.log\n!important.log\nfoo/bar/\n*secret*\npre*suf\nvendor_gen/**\n**/snap_out\n"
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(gi), 0644); err != nil {
		t.Fatal(err)
	}
	m := New(root, false, false)

	cases := []struct {
		rel   string
		base  string
		isDir bool
		want  bool
	}{
		{"a/cache", "cache", true, true},
		{"a/cache", "cache", false, false}, // dirOnly rule must not match files
		{"a/debug.log", "debug.log", false, true},
		{"a/important.log", "important.log", false, false}, // negation overrides O(1) ext map
		{"x/foo/bar", "bar", true, true},                   // ruleExactSubpath
		{"a/my_secret_key.txt", "my_secret_key.txt", false, true},
		{"a/pre_mid_suf", "pre_mid_suf", false, true},
		{"vendor_gen/a/b.go", "b.go", false, true},
		{"deep/snap_out", "snap_out", true, true},
	}
	for _, tc := range cases {
		var got bool
		if tc.isDir {
			got = m.ShouldSkipDir(tc.rel, tc.base)
		} else {
			got = m.ShouldSkipFileName(tc.rel, tc.base)
		}
		if got != tc.want {
			t.Errorf("skip(%q, isDir=%v) = %v, want %v", tc.rel, tc.isDir, got, tc.want)
		}
	}

	// Child ExtendWithDir with empty/"." dirRel must never mutate parent's frozen O(1) index maps.
	sub := filepath.Join(root, "sub")
	_ = os.MkdirAll(sub, 0755)
	_ = os.WriteFile(filepath.Join(sub, ".gitignore"), []byte("only_child.txt\n"), 0644)
	_ = m.ExtendWithDir(sub, "", true, false)
	_ = m.ExtendWithDir(sub, ".", true, false)
	if m.ShouldSkipFileName("only_child.txt", "only_child.txt") {
		t.Fatal("ExtendWithDir mutated parent matcher maps")
	}
	if !New(root, false, true).ShouldSkipFileName(".png", ".png") {
		t.Fatal("expected hidden .png noise ext to be skipped under IncludeHidden=true")
	}
}
