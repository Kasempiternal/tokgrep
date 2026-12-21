package engine_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/kasempiternal/tokgrep/internal/budget"
	"github.com/kasempiternal/tokgrep/internal/engine"
	"github.com/kasempiternal/tokgrep/internal/lang"
)

func setupFixtureRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	write := func(rel, content string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	write("src/auth.go", `package auth

type TokenManager struct {
	Secret string
}

func (m *TokenManager) RefreshSession(userID string) (string, error) {
	if userID == "" {
		return "", nil
	}
	token := m.Secret + ":" + userID
	return token, nil
}
`)

	write("src/service.py", `class BillingEngine:
    def compute_invoice(self, amount, tax_rate):
        subtotal = amount * 1.0
        total = subtotal * (1 + tax_rate)
        return round(total, 2)

    def revoke_session(self, uid):
        return f"revoked:{uid}"
`)

	write("src/view.swift", `struct CapacityViewModel {
    func refreshTelemetry(cluster: String) -> Int {
        let activeNodes = 12
        return activeNodes
    }
}
`)

	write("docs/ARCHITECTURE.md", `# System Architecture

## Authentication Flow
Session tokens rotate every 15 minutes using RefreshSession.

## Billing Notes
Invoices are computed via compute_invoice.
`)

	write("tests/auth_test.go", `package auth

func TestRefreshSession() {
	_ = "RefreshSession"
}
`)

	// Noise files that must be skipped by default
	write("node_modules/pkg/index.js", `function RefreshSession() { return "noise"; }`)
	write("package-lock.json", `{"name": "RefreshSession", "lockfileVersion": 3}`)
	write("dist/bundle.min.js", strings.Repeat("var a=1;", 500)+"RefreshSession();"+strings.Repeat("var b=2;", 500))

	// Valid source file with a very long line (testing centered match windowing)
	write("src/longline.ts", `export function parsePayload() {
  const blob = "`+strings.Repeat("x", 1500)+`NEEDLE_AT_2000`+strings.Repeat("y", 1500)+`";
  return blob;
}
`)

	return dir
}

func TestBSDRegexNormalizationAndRanking(t *testing.T) {
	dir := setupFixtureRepo(t)
	// BRE alternation \| and \b word boundary — silently fails on macOS BSD grep!
	res, err := engine.Search(engine.Options{
		Patterns: []string{`\bRefreshSession\b\|compute_invoice`},
		Paths:    []string{dir},
		Mode:     engine.ModeCompact,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.FilesMatched < 3 {
		t.Fatalf("expected >=3 matched files, got %d", res.FilesMatched)
	}
	// Implementation files with definitions must rank above tests and docs
	if res.Files[0].RelPath != "src/auth.go" && res.Files[0].RelPath != "src/service.py" {
		t.Fatalf("expected definition source file ranked first, got %s (score=%d)", res.Files[0].RelPath, res.Files[0].Score)
	}
	// Noise files must NOT appear
	for _, f := range res.Files {
		if strings.Contains(f.RelPath, "node_modules") || strings.Contains(f.RelPath, "package-lock") || strings.Contains(f.RelPath, ".min.js") {
			t.Fatalf("noise file leaked into default search: %s", f.RelPath)
		}
	}
}

func TestZeroHitIdentifierStyleFallback(t *testing.T) {
	dir := setupFixtureRepo(t)
	// Agent searches snake_case when codebase uses camelCase RefreshSession
	res, err := engine.Search(engine.Options{
		Patterns: []string{"refresh_session"},
		Paths:    []string{dir},
		Mode:     engine.ModeCompact,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.FilesMatched != 0 {
		t.Fatalf("expected 0 exact matches, got %d", res.FilesMatched)
	}
	if res.Fallback == nil || res.Fallback.Stage != "identifier_case_style" || len(res.Fallback.Files) == 0 {
		t.Fatalf("expected identifier_case_style fallback to recover RefreshSession, got %+v", res.Fallback)
	}
	out := budget.FormatResult(res, engine.Options{Mode: engine.ModeCompact, BudgetTokens: 1200})
	if !strings.Contains(out, "RefreshSession") {
		t.Fatalf("fallback output missing RefreshSession:\n%s", out)
	}
}

func TestCenteredLongLineWindow(t *testing.T) {
	dir := setupFixtureRepo(t)
	res, err := engine.Search(engine.Options{
		Patterns: []string{"NEEDLE_AT_2000"},
		Paths:    []string{dir},
		Mode:     engine.ModeCompact,
	})
	if err != nil {
		t.Fatal(err)
	}
	out := budget.FormatResult(res, engine.Options{Mode: engine.ModeCompact, BudgetTokens: 1200, MaxLineLen: 140})
	if !strings.Contains(out, "NEEDLE_AT_2000") {
		t.Fatalf("centered match window lost the needle:\n%s", out)
	}
	if !strings.Contains(out, "[len=") {
		t.Fatalf("expected original length annotation:\n%s", out)
	}
	if len(out) > 600 {
		t.Fatalf("output bloated on 3000-char line: %d bytes", len(out))
	}
}

func TestScopeModeEnclosingBlocks(t *testing.T) {
	dir := setupFixtureRepo(t)
	res, err := engine.Search(engine.Options{
		Patterns: []string{"tax_rate"},
		Paths:    []string{dir},
		Mode:     engine.ModeScope,
	})
	if err != nil {
		t.Fatal(err)
	}
	out := budget.FormatResult(res, engine.Options{Mode: engine.ModeScope, BudgetTokens: 1500})
	if !strings.Contains(out, "[func compute_invoice]") || !strings.Contains(out, "return round(total, 2)") {
		t.Fatalf("scope mode failed to extract full Python function:\n%s", out)
	}
}

func TestOutlineAllLanguages(t *testing.T) {
	dir := setupFixtureRepo(t)
	for _, tc := range []struct {
		file string
		want string
	}{
		{"src/auth.go", "RefreshSession"},
		{"src/service.py", "compute_invoice"},
		{"src/view.swift", "refreshTelemetry"},
		{"docs/ARCHITECTURE.md", "Authentication Flow"},
	} {
		data, err := os.ReadFile(filepath.Join(dir, tc.file))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(data), "\n")
		syms := lang.ExtractSymbols(tc.file, lines)
		found := false
		for _, s := range syms {
			if s.Name == tc.want && s.EndLine >= s.StartLine {
				found = true
			}
		}
		if !found {
			t.Errorf("outline for %s missed symbol %q (got %+v)", tc.file, tc.want, syms)
		}
	}
}

func TestBudgetOverflowHasZeroBlindSpots(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 20; i++ {
		name := filepath.Join(dir, "src", "mod_"+string(rune('a'+i))+".go")
		_ = os.MkdirAll(filepath.Dir(name), 0755)
		content := "package p\nfunc TargetHandler() {\n\t// TargetHandler call line 1\n\t// TargetHandler call line 2\n}\n"
		_ = os.WriteFile(name, []byte(content), 0644)
	}
	res, err := engine.Search(engine.Options{
		Patterns: []string{"TargetHandler"},
		Paths:    []string{dir},
		Mode:     engine.ModeCompact,
	})
	if err != nil {
		t.Fatal(err)
	}
	out := budget.FormatResult(res, engine.Options{Mode: engine.ModeCompact, BudgetTokens: 280})
	if !strings.Contains(out, "overflow:") {
		t.Fatalf("expected explicit overflow tail summary under tight budget:\n%s", out)
	}
	if budget.EstimateTokens(out) > 420 {
		t.Fatalf("budget exceeded badly: %d tokens", budget.EstimateTokens(out))
	}
}

func TestUTF8BoundarySafety(t *testing.T) {
	// Multi-byte Spanish & em-dash line truncated at every byte length must stay 100% valid UTF-8
	line := strings.Repeat("áéíóúñ—", 60) + "NEEDLE" + strings.Repeat("cámara—señal✅", 40)
	col := strings.Index(line, "NEEDLE")
	for maxLen := 40; maxLen < 220; maxLen += 7 {
		got := budget.SnippetWindow(line, col, col+6, maxLen)
		if !utf8.ValidString(got) {
			t.Fatalf("invalid UTF-8 emitted for maxLen=%d: %q", maxLen, got)
		}
		if !strings.Contains(got, "NEEDLE") {
			t.Fatalf("needle lost for maxLen=%d: %q", maxLen, got)
		}
	}
}

func TestScopeModePreservesLongLineMatch(t *testing.T) {
	dir := setupFixtureRepo(t)
	res, err := engine.Search(engine.Options{
		Patterns: []string{"NEEDLE_AT_2000"},
		Paths:    []string{dir},
		Mode:     engine.ModeScope,
	})
	if err != nil {
		t.Fatal(err)
	}
	out := budget.FormatResult(res, engine.Options{Mode: engine.ModeScope, BudgetTokens: 1500, MaxLineLen: 140})
	if !strings.Contains(out, "NEEDLE_AT_2000") {
		t.Fatalf("scope mode dropped long-line match at col 1500:\n%s", out)
	}
}

func TestWordRegexpContextLinesAndNestedGitignore(t *testing.T) {
	dir := setupFixtureRepo(t)
	// Nested .gitignore inside subpkg/ ignoring generated/
	_ = os.MkdirAll(filepath.Join(dir, "subpkg", "generated"), 0755)
	_ = os.WriteFile(filepath.Join(dir, "subpkg", ".gitignore"), []byte("generated/\n"), 0644)
	_ = os.WriteFile(filepath.Join(dir, "subpkg", "generated", "skip.go"), []byte("package g\nfunc subtotal() {}\n"), 0644)
	_ = os.WriteFile(filepath.Join(dir, "subpkg", "keep.go"), []byte("package g\nfunc subtotalHelper() {}\n"), 0644)

	// Whole-word "subtotal" should match service.py ("subtotal = ...") and NOT keep.go ("subtotalHelper") or skip.go (nested gitignore)
	res, err := engine.Search(engine.Options{
		Patterns:    []string{"subtotal"},
		Paths:       []string{dir},
		Mode:        engine.ModeCompact,
		WordRegexp:  true,
		BeforeLines: 1,
		AfterLines:  1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.FilesMatched != 1 || res.Files[0].RelPath != "src/service.py" {
		t.Fatalf("expected only src/service.py for whole-word 'subtotal' with nested .gitignore, got %+v", res.Files)
	}
	out := budget.FormatResult(res, engine.Options{
		Mode:         engine.ModeCompact,
		BudgetTokens: 1200,
		BeforeLines:  1,
		AfterLines:   1,
	})
	if !strings.Contains(out, "def compute_invoice") || !strings.Contains(out, "total = subtotal * (1 + tax_rate)") {
		t.Fatalf("expected -B1 -A1 context lines around match:\n%s", out)
	}
}

func TestMultiRootDisambiguatesRelPath(t *testing.T) {
	base := t.TempDir()
	d1 := filepath.Join(base, "pkgA")
	d2 := filepath.Join(base, "pkgB")
	_ = os.MkdirAll(d1, 0755)
	_ = os.MkdirAll(d2, 0755)
	_ = os.WriteFile(filepath.Join(d1, "handler.go"), []byte("package a\nfunc SharedNeedle() {}\n"), 0644)
	_ = os.WriteFile(filepath.Join(d2, "handler.go"), []byte("package b\nfunc SharedNeedle() {}\n"), 0644)

	res, err := engine.Search(engine.Options{
		Patterns: []string{"SharedNeedle"},
		Paths:    []string{d1, d2},
		Mode:     engine.ModeCompact,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.FilesMatched != 2 || res.Files[0].RelPath == res.Files[1].RelPath {
		t.Fatalf("expected distinct RelPaths across multiple roots, got %+v", res.Files)
	}
}

func TestV12LeanMicroInvertHiddenJsonlAndSymbolHints(t *testing.T) {
	dir := setupFixtureRepo(t)
	_ = os.MkdirAll(filepath.Join(dir, ".logs"), 0755)
	_ = os.WriteFile(filepath.Join(dir, ".logs", "trace.jsonl"), []byte("{\"ev\":\"HiddenTraceHit\"}\n"), 0644)
	_ = os.WriteFile(filepath.Join(dir, "src", "events.jsonl"), []byte("{\"ev\":\"ExplicitExtHit\"}\n"), 0644)

	microRes, err := engine.Search(engine.Options{Patterns: []string{"revoke_session"}, Paths: []string{dir}, Mode: engine.ModeCompact})
	if err != nil {
		t.Fatal(err)
	}
	microOut := budget.FormatResult(microRes, engine.Options{Mode: engine.ModeCompact})
	if strings.HasPrefix(microOut, "# tokgrep") || strings.Contains(microOut, "[func revoke_session]") || !strings.HasPrefix(microOut, "src/service.py:L7-8★: def revoke_session") {
		t.Fatalf("expected lean single-line micro output with Lstart-Lend★ span and without duplicate symbol tag, got:\n%s", microOut)
	}

	defJsonl, _ := engine.Search(engine.Options{Patterns: []string{"HiddenTraceHit|ExplicitExtHit"}, Paths: []string{dir}})
	if defJsonl.FilesMatched != 0 {
		t.Fatalf("expected .jsonl skipped by default, got %d", defJsonl.FilesMatched)
	}
	hidRes, err := engine.Search(engine.Options{Patterns: []string{"HiddenTraceHit"}, Paths: []string{dir}, IncludeHidden: true})
	if err != nil || hidRes.FilesMatched != 1 {
		t.Fatalf("expected IncludeHidden to find .logs/trace.jsonl, got err=%v matched=%d", err, hidRes.FilesMatched)
	}
	extRes, err := engine.Search(engine.Options{Patterns: []string{"ExplicitExtHit"}, Paths: []string{dir}, ExtFilter: []string{"jsonl"}})
	if err != nil || extRes.FilesMatched != 1 {
		t.Fatalf("expected explicit ExtFilter jsonl to find src/events.jsonl, got err=%v matched=%d", err, extRes.FilesMatched)
	}

	invDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(invDir, "mixed.txt"), []byte("keep_one\ndrop_me\nkeep_two\n"), 0644)
	_ = os.WriteFile(filepath.Join(invDir, "clean.txt"), []byte("only_keep\n"), 0644)
	invRes, err := engine.Search(engine.Options{Patterns: []string{"drop_me"}, Paths: []string{invDir}, InvertMatch: true})
	if err != nil || invRes.FilesMatched != 2 || invRes.TotalMatches != 3 {
		t.Fatalf("expected 3 inverted matches across 2 files, got err=%v files=%d hits=%d", err, invRes.FilesMatched, invRes.TotalMatches)
	}

	typoRes, err := engine.Search(engine.Options{Patterns: []string{"RefreshSesion"}, Paths: []string{dir}})
	if err != nil {
		t.Fatal(err)
	}
	if typoRes.Fallback == nil || typoRes.Fallback.Stage != "symbol_suggestion" || !strings.Contains(strings.Join(typoRes.Fallback.Paths, "\n"), "RefreshSession") {
		t.Fatalf("expected symbol_suggestion fallback for RefreshSesion, got %+v", typoRes.Fallback)
	}
}

func TestASTPrefilterAndJumpScanBitExactParity(t *testing.T) {
	dir := setupFixtureRepo(t)
	_ = os.WriteFile(filepath.Join(dir, "src", "unicode.txt"), []byte("café_token = 42\nALPHA_123 beta_456\nfunc   makeWidget()\nBAR\nbar\nFOO\n"), 0644)
	_ = os.WriteFile(filepath.Join(dir, "src", "emptyline.txt"), []byte("\n"), 0644)

	cases := []struct {
		patterns      []string
		ignoreCase    bool
		caseSensitive bool
		wordRegexp    bool
		fixed         bool
	}{
		{patterns: []string{"RefreshSession|compute_invoice|refreshTelemetry"}},
		{patterns: []string{`RefreshSession\|compute_invoice`}},
		{patterns: []string{`func\s+make\w*`}},
		{patterns: []string{`(Refresh|revoke)_?(Session|session)`}},
		{patterns: []string{"refreshsession|COMPUTE_INVOICE"}, ignoreCase: true},
		{patterns: []string{"refreshsession"}, caseSensitive: true},
		{patterns: []string{"token|subtotal"}, wordRegexp: true},
		{patterns: []string{`[A-Z]+_[0-9]+`}},
		{patterns: []string{`foo?|ALPHA_123`}},
		{patterns: []string{`café_token`}},
		{patterns: []string{`(?i)tokenManager`}},
		{patterns: []string{"RefreshSession", "compute_invoice", "makeWidget"}},
		{patterns: []string{"Refresh|RefreshSession"}},
		{patterns: []string{"RefreshSession|Refresh"}},
		{patterns: []string{"alpha.123|compute.invoice"}},
		{patterns: []string{"capacity-data-export|config.handler|metrics-worker-export"}},
		{patterns: []string{"foo|(?-i)bar"}},
		{patterns: []string{"^$"}},
		{patterns: []string{"[unclosed_bracket"}},
		{patterns: []string{"amount * 1.0"}, fixed: true},
	}

	// Collect searchable files once using an unconstrained match-all baseline
	allFiles := []string{"src/auth.go", "src/service.py", "src/view.swift", "docs/ARCHITECTURE.md", "tests/auth_test.go", "src/longline.ts", "src/unicode.txt", "src/emptyline.txt"}
	fileLines := make(map[string][]string, len(allFiles))
	for _, rel := range allFiles {
		raw, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(raw), "\n")
		if len(lines) > 0 && lines[len(lines)-1] == "" && len(raw) > 0 && raw[len(raw)-1] == '\n' {
			lines = lines[:len(lines)-1]
		}
		fileLines[rel] = lines
	}

	for _, tc := range cases {
		res, err := engine.Search(engine.Options{
			Patterns:      tc.patterns,
			Paths:         []string{dir},
			Mode:          engine.ModeCompact,
			IgnoreCase:    tc.ignoreCase,
			CaseSensitive: tc.caseSensitive,
			WordRegexp:    tc.wordRegexp,
			FixedStrings:  tc.fixed,
			NoFallback:    true,
		})
		if err != nil {
			t.Fatalf("Search(%v) failed: %v", tc.patterns, err)
		}

		// Independent brute-force regexp oracle
		var resList []*regexp.Regexp
		for _, p := range tc.patterns {
			ci := tc.ignoreCase || (!tc.caseSensitive && p == strings.ToLower(p))
			expr := engine.NormalizeRegex(p)
			if tc.fixed {
				expr = regexp.QuoteMeta(p)
			}
			if tc.wordRegexp {
				expr = `\b(?:` + expr + `)\b`
			}
			if ci {
				expr = "(?i)" + expr
			}
			re, rerr := regexp.Compile(expr)
			if rerr != nil {
				esc := regexp.QuoteMeta(p)
				if tc.wordRegexp {
					esc = `\b(?:` + esc + `)\b`
				}
				if ci {
					esc = "(?i)" + esc
				}
				re = regexp.MustCompile(esc)
			}
			resList = append(resList, re)
		}
		var expected []string
		for _, rel := range allFiles {
			for idx, line := range fileLines[rel] {
				for qi, re := range resList {
					if loc := re.FindStringIndex(line); loc != nil {
						expected = append(expected, fmt.Sprintf("%s:%d:%d:%d:%d", rel, idx+1, loc[0], loc[1], qi))
						break
					}
				}
			}
		}
		var got []string
		for _, f := range res.Files {
			for _, m := range f.Matches {
				got = append(got, fmt.Sprintf("%s:%d:%d:%d:%d", f.RelPath, m.LineNum, m.Col, m.MatchEnd, m.QueryIndex))
			}
		}
		sort.Strings(expected)
		sort.Strings(got)
		if strings.Join(expected, "\n") != strings.Join(got, "\n") {
			t.Fatalf("parity mismatch for %v (ci=%v cs=%v w=%v fixed=%v):\nexpected:\n%s\ngot:\n%s",
				tc.patterns, tc.ignoreCase, tc.caseSensitive, tc.wordRegexp, tc.fixed, strings.Join(expected, "\n"), strings.Join(got, "\n"))
		}
	}
}

func TestMultiPathSkipsMissingAndCapsMaxMatches(t *testing.T) {
	dir := setupFixtureRepo(t)
	missing := filepath.Join(dir, "does_not_exist_dir")

	res, err := engine.Search(engine.Options{
		Patterns:   []string{"RefreshSession|compute_invoice"},
		Paths:      []string{filepath.Join(dir, "src"), missing},
		MaxMatches: 2,
	})
	if err != nil {
		t.Fatalf("expected valid path to succeed despite missing sibling, got err=%v", err)
	}
	if len(res.Warnings) != 1 || res.TotalMatches != 2 {
		t.Fatalf("expected 1 warning and 2 capped matches, got warnings=%v total=%d", res.Warnings, res.TotalMatches)
	}

	if _, err := engine.Search(engine.Options{Patterns: []string{"x"}, Paths: []string{missing}}); err == nil {
		t.Fatal("expected error when zero supplied paths exist")
	}
	if err := engine.ValidateWalkRoots([]string{"/"}, false); err == nil {
		t.Fatal("expected ValidateWalkRoots to reject filesystem root")
	}
	if gRes, gErr := engine.Search(engine.Options{Patterns: []string{"RefreshSession"}, Paths: []string{filepath.Join(dir, "src", "*.go")}}); gErr != nil || gRes.FilesMatched != 1 {
		t.Fatalf("expected wildcard path glob expansion to match auth.go, got err=%v matched=%d", gErr, func() int { if gRes == nil { return 0 }; return gRes.FilesMatched }())
	}
}

func TestMaxDepthAndGroupedMicroCompactFormatting(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0755)
		_ = os.WriteFile(p, []byte(body), 0644)
	}
	write("root.go", "package p\nfunc RootNeedle() {\n\ta := 1\n\t_ = a\n}\n")
	write("a/depth2.go", "package a\nfunc Depth2Needle() {\n\tx := RootNeedle\n\ty := RootNeedle\n\t_, _ = x, y\n}\n")
	write("a/b/depth3.go", "package b\nfunc Depth3Needle() { _ = RootNeedle }\n")

	d1, _, err := engine.BuildRepoMap(dir, engine.Options{MaxDepth: 1})
	if err != nil || len(d1) != 1 || d1[0].RelPath != "root.go" {
		t.Fatalf("MaxDepth=1 expected only root.go, got err=%v entries=%+v", err, d1)
	}
	d2, _, err := engine.BuildRepoMap(dir, engine.Options{MaxDepth: 2})
	if err != nil || len(d2) != 2 {
		t.Fatalf("MaxDepth=2 expected 2 files, got err=%v entries=%+v", err, d2)
	}

	res, err := engine.Search(engine.Options{Patterns: []string{"RootNeedle"}, Paths: []string{filepath.Join(dir, "a/depth2.go")}, Mode: engine.ModeCompact})
	if err != nil {
		t.Fatal(err)
	}
	out := budget.FormatResult(res, engine.Options{Mode: engine.ModeCompact})
	// Multi-hit micro output groups under one path header and deduplicates consecutive enclosing symbol tags
	if strings.Count(out, "depth2.go") != 1 || strings.Count(out, "[Depth2Needle]") != 1 {
		t.Fatalf("expected grouped header and deduped enclosing tag, got:\n%s", out)
	}

	// Substring collision (enclosing func "run" vs "running") must not suppress [run] on hits
	subRes := &engine.Result{
		Patterns: []string{"x"}, FilesScanned: 1, FilesMatched: 1, TotalMatches: 2, RawGrepBytes: 100,
		Files: []engine.FileResult{{
			RelPath: "app.go", TotalHits: 2,
			Matches: []engine.Match{
				{LineNum: 10, Col: 0, MatchEnd: 1, Text: "x := running", Enclosing: &lang.Symbol{Kind: "func", Name: "run"}},
				{LineNum: 15, Col: 0, MatchEnd: 1, Text: "x = 42", Enclosing: &lang.Symbol{Kind: "func", Name: "run"}},
			},
		}},
	}
	if subOut := budget.FormatResult(subRes, engine.Options{Mode: engine.ModeCompact}); strings.Count(subOut, "[run]") != 1 {
		t.Fatalf("expected [run] once despite 'running' substring, got:\n%s", subOut)
	}

	// 2-phase enrichment must globally re-rank past >96 block-comment decoys and enrich all displayed ModeFiles rows
	decoyDir := t.TempDir()
	for i := 0; i < 110; i++ {
		body := fmt.Sprintf("package p\n/*\nfunc TargetReal() {}\n*/\nfunc Fn%03d() {\n\t_ = TargetReal\n}\n", i)
		_ = os.WriteFile(filepath.Join(decoyDir, fmt.Sprintf("a_%03d.go", i)), []byte(body), 0644)
	}
	_ = os.WriteFile(filepath.Join(decoyDir, "z_real.go"), []byte("package p\nfunc TargetReal() { return }\n"), 0644)

	dRes, err := engine.Search(engine.Options{Patterns: []string{"TargetReal"}, Paths: []string{decoyDir}, Mode: engine.ModeCompact, NoFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	if dRes.Files[0].RelPath != "z_real.go" || !dRes.Files[0].Matches[0].IsDef || dRes.Files[0].Matches[0].Enclosing == nil {
		t.Fatalf("expected z_real.go ranked #0 with exact def+enclosing, got %+v", dRes.Files[0])
	}
	for i := 1; i < len(dRes.Files); i++ {
		if dRes.Files[i].Score > dRes.Files[i-1].Score {
			t.Fatalf("files unsorted after 2-phase enrichment at idx %d: %d > %d", i, dRes.Files[i].Score, dRes.Files[i-1].Score)
		}
	}
	fRes, _ := engine.Search(engine.Options{Patterns: []string{"TargetReal"}, Paths: []string{decoyDir}, Mode: engine.ModeFiles, BudgetTokens: 1200})
	fOut := budget.FormatResult(fRes, engine.Options{Mode: engine.ModeFiles, BudgetTokens: 1200})
	for _, ln := range strings.Split(strings.TrimSpace(fOut), "\n")[1:] {
		if !strings.HasPrefix(ln, "...") && !strings.Contains(ln, "{") {
			t.Fatalf("ModeFiles row missing enclosing symbol: %q", ln)
		}
	}
}
