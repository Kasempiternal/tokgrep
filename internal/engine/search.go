package engine

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/kasempiternal/tokgrep/internal/ignore"
	"github.com/kasempiternal/tokgrep/internal/lang"
)

type Mode string

const (
	ModeCompact Mode = "compact"
	ModeScope   Mode = "scope"
	ModeFiles   Mode = "files"
	ModeCount   Mode = "count"
	ModeJSON    Mode = "json"
)

type Options struct {
	Patterns      []string
	Paths         []string
	Mode          Mode
	FixedStrings  bool
	WordRegexp    bool
	CaseSensitive bool
	IgnoreCase    bool
	InvertMatch   bool
	IncludeNoise  bool
	IncludeHidden bool
	IncludeTests  bool
	AllowRoot     bool
	Globs         []string
	ExcludeGlobs  []string
	ExtFilter     []string
	BudgetTokens  int
	MaxLineLen    int
	MaxPerFile    int
	MaxScopeLines int
	ContextLines  int
	BeforeLines   int
	AfterLines    int
	NoFallback    bool
	SymbolsOnly   bool
}

type Match struct {
	LineNum    int          `json:"line"`
	Col        int          `json:"col"`
	MatchEnd   int          `json:"match_end"`
	Text       string       `json:"text"`
	IsDef      bool         `json:"is_def,omitempty"`
	WholeWord  bool         `json:"whole_word,omitempty"`
	Enclosing  *lang.Symbol `json:"enclosing,omitempty"`
	QueryIndex int          `json:"query_index,omitempty"`
}

type FileResult struct {
	Path      string        `json:"path"`
	RelPath   string        `json:"rel_path"`
	Lang      string        `json:"lang"`
	Score     int           `json:"score"`
	Dirty     bool          `json:"dirty,omitempty"`
	TotalHits int           `json:"total_hits"`
	Matches   []Match       `json:"matches"`
	Symbols   []lang.Symbol `json:"-"`
	Lines     []string      `json:"-"`
}

type FallbackHint struct {
	Stage   string       `json:"stage"`
	Query   string       `json:"query"`
	Files   []FileResult `json:"files,omitempty"`
	Paths   []string     `json:"paths,omitempty"`
	Message string       `json:"message"`
}

type Result struct {
	Patterns     []string      `json:"patterns"`
	Root         string        `json:"root"`
	ElapsedMs    float64       `json:"elapsed_ms"`
	FilesScanned int           `json:"files_scanned"`
	FilesMatched int           `json:"files_matched"`
	TotalMatches int           `json:"total_matches"`
	RawGrepBytes int           `json:"raw_grep_bytes"`
	Files        []FileResult  `json:"files"`
	Fallback     *FallbackHint `json:"fallback,omitempty"`
}

type compiledQuery struct {
	raw        string
	normalized string
	re         *regexp.Regexp
	literal    []byte
	literalCI  []byte   // lowercased ASCII bytes for zero-alloc SIMD prefilter
	requiredCI [][]byte // required lowercased ASCII substrings (all must match)
	asciiCI    bool
}

func NormalizeRegex(pat string) string {
	var b strings.Builder
	b.Grow(len(pat))
	for i := 0; i < len(pat); i++ {
		if pat[i] == '\\' && i+1 < len(pat) {
			next := pat[i+1]
			if next == '|' {
				b.WriteByte('|')
				i++
				continue
			}
			if next == '\\' {
				b.WriteString(`\\`)
				i++
				continue
			}
		}
		b.WriteByte(pat[i])
	}
	return b.String()
}

func hasUpper(s string) bool {
	for _, r := range s {
		if unicode.IsUpper(r) {
			return true
		}
	}
	return false
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func isPureLiteral(s string) bool {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '.', '+', '*', '?', '(', ')', '|', '[', ']', '{', '}', '^', '$', '\\':
			return false
		}
	}
	return len(s) > 0
}

func compileQuery(pat string, fixed, wordRegexp, caseSensitive, ignoreCase bool) (*compiledQuery, error) {
	cq := &compiledQuery{raw: pat}
	ci := ignoreCase || (!caseSensitive && !hasUpper(pat))

	if fixed {
		cq.normalized = regexp.QuoteMeta(pat)
		if !ci {
			cq.literal = []byte(pat)
		} else if isASCII(pat) {
			cq.literalCI = []byte(strings.ToLower(pat))
			cq.asciiCI = true
		}
	} else {
		cq.normalized = NormalizeRegex(pat)
		if isPureLiteral(cq.normalized) {
			if !ci {
				cq.literal = []byte(cq.normalized)
			} else if isASCII(cq.normalized) {
				cq.literalCI = []byte(strings.ToLower(cq.normalized))
				cq.asciiCI = true
			}
		}
	}

	expr := cq.normalized
	if wordRegexp {
		expr = `\b(?:` + expr + `)\b`
	}
	if ci {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		if fixed {
			return nil, err
		}
		escaped := regexp.QuoteMeta(pat)
		if wordRegexp {
			escaped = `\b(?:` + escaped + `)\b`
		}
		if ci {
			escaped = "(?i)" + escaped
		}
		re, err = regexp.Compile(escaped)
		if err != nil {
			return nil, fmt.Errorf("invalid pattern %q: %w", pat, err)
		}
	}
	cq.re = re
	return cq, nil
}

// containsASCIIFold performs zero-allocation case-insensitive ASCII substring search.
// Uses ARM64 NEON-accelerated bytes.IndexByte to jump directly to candidate bytes.
func containsASCIIFold(haystack, needleLower []byte) bool {
	nlen := len(needleLower)
	if nlen == 0 {
		return true
	}
	hlen := len(haystack)
	if hlen < nlen {
		return false
	}
	firstLo := needleLower[0]
	firstHi := firstLo
	if firstLo >= 'a' && firstLo <= 'z' {
		firstHi = firstLo - 32
	}

	limit := hlen - nlen + 1
	if firstLo == firstHi {
		// Non-letter first byte (e.g. '_', '/', '.'): pure bytes.IndexByte jump!
		for i := 0; i < limit; {
			idx := bytes.IndexByte(haystack[i:limit], firstLo)
			if idx < 0 {
				return false
			}
			pos := i + idx
			if matchFoldAt(haystack[pos:pos+nlen], needleLower) {
				return true
			}
			i = pos + 1
		}
		return false
	}

	// Letter first byte: jump to nearest lowercase or uppercase hit via SIMD IndexByte
	nextLo := bytes.IndexByte(haystack[:limit], firstLo)
	nextHi := bytes.IndexByte(haystack[:limit], firstHi)
	for {
		var pos int
		if nextLo < 0 && nextHi < 0 {
			return false
		} else if nextLo < 0 {
			pos = nextHi
		} else if nextHi < 0 {
			pos = nextLo
		} else if nextLo < nextHi {
			pos = nextLo
		} else {
			pos = nextHi
		}
		if matchFoldAt(haystack[pos:pos+nlen], needleLower) {
			return true
		}
		after := pos + 1
		if after >= limit {
			return false
		}
		if pos == nextLo {
			if idx := bytes.IndexByte(haystack[after:limit], firstLo); idx >= 0 {
				nextLo = after + idx
			} else {
				nextLo = -1
			}
		}
		if pos == nextHi {
			if idx := bytes.IndexByte(haystack[after:limit], firstHi); idx >= 0 {
				nextHi = after + idx
			} else {
				nextHi = -1
			}
		}
	}
}

func matchFoldAt(slice, needleLower []byte) bool {
	for i := 1; i < len(needleLower); i++ {
		c := slice[i]
		if c >= 'A' && c <= 'Z' {
			c += 32
		}
		if c != needleLower[i] {
			return false
		}
	}
	return true
}

func fastPrefilter(data []byte, queries []*compiledQuery) bool {
	for _, q := range queries {
		if len(q.requiredCI) > 0 {
			allPresent := true
			for _, req := range q.requiredCI {
				if !containsASCIIFold(data, req) {
					allPresent = false
					break
				}
			}
			if allPresent {
				return true
			}
			continue
		}
		if q.literal != nil {
			if bytes.Contains(data, q.literal) {
				return true
			}
		} else if q.asciiCI {
			if containsASCIIFold(data, q.literalCI) {
				return true
			}
		} else {
			return true
		}
	}
	return false
}

func matchGlobs(relPath, base string, globs []string) bool {
	if len(globs) == 0 {
		return true
	}
	relSlash := filepath.ToSlash(relPath)
	for _, g := range globs {
		if ok, _ := filepath.Match(g, base); ok {
			return true
		}
		if ok, _ := filepath.Match(g, relSlash); ok {
			return true
		}
		if strings.HasPrefix(g, "**/") {
			if ok, _ := filepath.Match(g[3:], base); ok {
				return true
			}
		}
	}
	return false
}

func matchExts(base string, exts []string) bool {
	if len(exts) == 0 {
		return true
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(base)), ".")
	for _, e := range exts {
		if ext == strings.TrimPrefix(strings.ToLower(e), ".") {
			return true
		}
	}
	return false
}

type fileCandidate struct {
	absPath string
	relPath string
}

// ValidateWalkRoots refuses accidental full-filesystem ("/") or bare "$HOME" directory walks unless allowRoot is true.
func ValidateWalkRoots(roots []string, allowRoot bool) error {
	if allowRoot {
		return nil
	}
	if len(roots) == 0 {
		roots = []string{"."}
	}
	home, _ := os.UserHomeDir()
	cleanHome := ""
	if home != "" {
		cleanHome = filepath.Clean(home)
	}
	for _, r := range roots {
		target := r
		if target == "" {
			target = "."
		}
		abs, err := filepath.Abs(target)
		if err != nil {
			continue
		}
		clean := filepath.Clean(abs)
		if fi, serr := os.Stat(clean); serr == nil && !fi.IsDir() {
			continue
		}
		if clean == "/" {
			return fmt.Errorf("refusing to walk filesystem root \"/\" (pass an explicit project directory in \"path\", or use tokgrep_mac for whole-disk Spotlight search)")
		}
		if cleanHome != "" && clean == cleanHome {
			return fmt.Errorf("refusing to walk bare home directory %q (pass a project subdirectory, set allow_root/--allow-root, or use tokgrep_mac)", clean)
		}
	}
	return nil
}

// walkParallel walks directory trees across multiple goroutines WITHOUT per-file lstat syscalls.
func walkParallel(roots []string, opts Options, out chan<- fileCandidate, scanned *atomic.Int64) (string, error) {
	if len(roots) == 0 {
		roots = []string{"."}
	}
	primaryRoot, _ := filepath.Abs(roots[0])

	type dirTask struct {
		rootAbs    string
		displayPfx string
		dirAbs     string
		dirRel     string
		ign        *ignore.Matcher
	}

	var dirWG sync.WaitGroup
	dirCh := make(chan dirTask, 4096)
	var overflowMu sync.Mutex
	var overflow []dirTask

	pushDir := func(t dirTask) {
		dirWG.Add(1)
		select {
		case dirCh <- t:
		default:
			overflowMu.Lock()
			overflow = append(overflow, t)
			overflowMu.Unlock()
		}
	}

	// Drain overflow in a lightweight pump if channel gets full
	stopPump := make(chan struct{})
	go func() {
		for {
			select {
			case <-stopPump:
				return
			default:
				overflowMu.Lock()
				if len(overflow) == 0 {
					overflowMu.Unlock()
					time.Sleep(50 * time.Microsecond)
					continue
				}
				t := overflow[len(overflow)-1]
				overflow = overflow[:len(overflow)-1]
				overflowMu.Unlock()
				dirCh <- t
			}
		}
	}()

	cwd, _ := os.Getwd()
	multiRoot := len(roots) > 1

	for _, r := range roots {
		absRoot, err := filepath.Abs(r)
		if err != nil {
			close(stopPump)
			return primaryRoot, err
		}
		info, err := os.Stat(absRoot)
		if err != nil {
			close(stopPump)
			return primaryRoot, err
		}
		if !info.IsDir() {
			rel := filepath.Base(absRoot)
			if multiRoot && cwd != "" {
				if relCwd, rerr := filepath.Rel(cwd, absRoot); rerr == nil && !strings.HasPrefix(relCwd, "..") {
					rel = relCwd
				} else {
					rel = r
				}
			} else if rel2, err := filepath.Rel(filepath.Dir(primaryRoot), absRoot); err == nil && !strings.HasPrefix(rel2, "..") {
				rel = rel2
			}
			scanned.Add(1)
			out <- fileCandidate{absPath: absRoot, relPath: filepath.ToSlash(rel)}
			continue
		}
		pfx := ""
		if multiRoot {
			if cwd != "" {
				if relCwd, rerr := filepath.Rel(cwd, absRoot); rerr == nil && relCwd != "." && !strings.HasPrefix(relCwd, "..") {
					pfx = filepath.ToSlash(relCwd)
				}
			}
			if pfx == "" {
				pfx = filepath.ToSlash(filepath.Clean(r))
			}
		}
		ign := ignore.New(absRoot, opts.IncludeNoise, opts.IncludeHidden)
		pushDir(dirTask{rootAbs: absRoot, displayPfx: pfx, dirAbs: absRoot, dirRel: "", ign: ign})
	}

	walkWorkers := min(runtime.NumCPU(), 8)
	var wWG sync.WaitGroup
	for w := 0; w < walkWorkers; w++ {
		wWG.Add(1)
		go func() {
			defer wWG.Done()
			for dt := range dirCh {
				entries, err := os.ReadDir(dt.dirAbs)
				if err == nil {
					activeIgn := dt.ign
					if dt.dirRel != "" && !activeIgn.IncludeNoise {
						hasGI, hasTI := false, false
						for _, e := range entries {
							if !e.IsDir() {
								switch e.Name() {
								case ".gitignore":
									hasGI = true
								case ".tokgrepignore":
									hasTI = true
								}
							}
						}
						if hasGI || hasTI {
							activeIgn = activeIgn.ExtendWithDir(dt.dirAbs, dt.dirRel, hasGI, hasTI)
						}
					}

					for _, e := range entries {
						base := e.Name()
						rel := base
						if dt.dirRel != "" {
							rel = dt.dirRel + "/" + base
						}
						dispRel := rel
						if dt.displayPfx != "" {
							dispRel = dt.displayPfx + "/" + rel
						}
						full := filepath.Join(dt.dirAbs, base)
						if e.IsDir() {
							if activeIgn.ShouldSkipDir(rel, base) {
								continue
							}
							if len(opts.ExcludeGlobs) > 0 && matchGlobs(rel, base, opts.ExcludeGlobs) {
								continue
							}
							pushDir(dirTask{rootAbs: dt.rootAbs, displayPfx: dt.displayPfx, dirAbs: full, dirRel: rel, ign: activeIgn})
							continue
						}
						if !e.Type().IsRegular() {
							continue
						}
						if !matchExts(base, opts.ExtFilter) {
							continue
						}
						if len(opts.Globs) > 0 && !matchGlobs(rel, base, opts.Globs) {
							continue
						}
						explicitMatch := len(opts.ExtFilter) > 0 || len(opts.Globs) > 0
						if activeIgn.ShouldSkipFileNameWithExplicit(rel, base, explicitMatch) {
							continue
						}
						if len(opts.ExcludeGlobs) > 0 && matchGlobs(rel, base, opts.ExcludeGlobs) {
							continue
						}
						scanned.Add(1)
						out <- fileCandidate{absPath: full, relPath: dispRel}
					}
				}
				dirWG.Done()
			}
		}()
	}

	dirWG.Wait()
	close(stopPump)
	close(dirCh)
	wWG.Wait()
	return primaryRoot, nil
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func isWholeWord(line string, start, end int) bool {
	if start > 0 && isWordByte(line[start-1]) {
		return false
	}
	if end < len(line) && isWordByte(line[end]) {
		return false
	}
	return true
}

func scoreFile(relPath string, dirty bool, matches []Match, includeTests bool) int {
	score := 50
	lower := strings.ToLower(relPath)

	defWordCount := 0
	wholeWordCount := 0
	for _, m := range matches {
		if m.WholeWord {
			wholeWordCount++
		}
		if m.IsDef && m.WholeWord {
			defWordCount++
		}
	}
	if defWordCount > 0 {
		score += 100 + min(defWordCount*15, 60)
	}
	if wholeWordCount > 0 {
		score += 45 + min(wholeWordCount*4, 20)
	}

	if strings.HasPrefix(lower, "src/") || strings.HasPrefix(lower, "sources/") ||
		strings.HasPrefix(lower, "internal/") || strings.HasPrefix(lower, "pkg/") ||
		strings.HasPrefix(lower, "cmd/") || strings.HasPrefix(lower, "lib/") ||
		strings.HasPrefix(lower, "app/") || strings.Contains(lower, "/src/") {
		score += 30
	}

	if dirty {
		score += 15
	}

	isTest := strings.Contains(lower, "_test.") || strings.Contains(lower, ".test.") ||
		strings.Contains(lower, ".spec.") || strings.HasPrefix(lower, "tests/") ||
		strings.HasPrefix(lower, "test/") || strings.Contains(lower, "/tests/") ||
		strings.Contains(lower, "/__tests__/") || strings.HasSuffix(lower, "tests.swift")
	if isTest && !includeTests {
		score -= 20
	}

	ext := strings.ToLower(filepath.Ext(lower))
	if ext == ".md" || ext == ".txt" || ext == ".rst" || ext == ".json" || ext == ".yaml" || ext == ".yml" || ext == ".toml" {
		score -= 25
	}
	if strings.Contains(lower, "fixture") || strings.Contains(lower, "mock") || strings.Contains(lower, "snapshot") || strings.Contains(lower, "example") {
		score -= 20
	}

	score += min(len(matches)*3, 24)
	return score
}

func readFileBounded(path string, maxBytes int64, buf []byte) ([]byte, []byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, buf, false
	}
	defer f.Close()

	// Read first 512 bytes for fast binary sniff before allocating more
	if cap(buf) < 64*1024 {
		buf = make([]byte, 0, 64*1024)
	}
	head := buf[:512]
	n, err := f.Read(head)
	if n == 0 || (err != nil && err != io.EOF) {
		return nil, buf, false
	}
	if ignore.IsBinary(head[:n]) {
		return nil, buf, false
	}
	if err == io.EOF {
		return head[:n], buf, true
	}

	// File > 512 bytes: stat to check size cap and read rest into reusable buffer
	fi, serr := f.Stat()
	if serr != nil {
		return nil, buf, false
	}
	sz := fi.Size()
	if sz <= int64(n) {
		return head[:n], buf, true
	}
	if maxBytes > 0 && sz > maxBytes {
		return nil, buf, false
	}
	if int64(cap(buf)) < sz {
		buf = make([]byte, sz)
		copy(buf, head[:n])
	} else {
		buf = buf[:sz]
	}
	rem, rerr := io.ReadFull(f, buf[n:])
	if rerr != nil && rerr != io.EOF && rerr != io.ErrUnexpectedEOF {
		return nil, buf, false
	}
	return buf[:n+rem], buf, true
}

// Search executes a pipelined, parallel, relevance-ranked, symbol-aware search.
func Search(opts Options) (*Result, error) {
	start := time.Now()
	if len(opts.Patterns) == 0 {
		return nil, fmt.Errorf("at least one search pattern is required")
	}
	var queries []*compiledQuery
	for _, p := range opts.Patterns {
		cq, err := compileQuery(p, opts.FixedStrings, opts.WordRegexp, opts.CaseSensitive, opts.IgnoreCase)
		if err != nil {
			return nil, err
		}
		queries = append(queries, cq)
	}

	if len(opts.Paths) == 0 {
		opts.Paths = []string{"."}
	}
	if err := ValidateWalkRoots(opts.Paths, opts.AllowRoot); err != nil {
		return nil, err
	}
	primaryRoot, _ := filepath.Abs(opts.Paths[0])

	// Launch git dirty lookup IN PARALLEL so it adds 0ms to critical path
	var dirtyFiles map[string]bool
	var dirtyWG sync.WaitGroup
	dirtyWG.Add(1)
	go func() {
		defer dirtyWG.Done()
		dirtyFiles = ignore.GitDirtyFiles(primaryRoot)
	}()

	candCh := make(chan fileCandidate, 1024)
	var scanned atomic.Int64
	var walkErr error
	var allCandidates []fileCandidate // kept only if needed for fallback (capped)
	var candMu sync.Mutex

	// Start scanner workers IMMEDIATELY while directory walk streams candidates
	workers := min(runtime.NumCPU(), 16)
	type scanOut struct {
		fr       FileResult
		rawBytes int
	}
	outCh := make(chan scanOut, 256)
	maxBytes := int64(4 * 1024 * 1024)
	if opts.IncludeNoise || opts.IncludeHidden || len(opts.ExtFilter) > 0 || len(opts.Globs) > 0 {
		maxBytes = 32 * 1024 * 1024
	} else if len(opts.Paths) == 1 {
		if fi, serr := os.Stat(primaryRoot); serr == nil && !fi.IsDir() {
			maxBytes = 32 * 1024 * 1024
		}
	}

	var scanWG sync.WaitGroup
	for w := 0; w < workers; w++ {
		scanWG.Add(1)
		go func() {
			defer scanWG.Done()
			buf := make([]byte, 0, 64*1024)
			for fc := range candCh {
				if !opts.NoFallback && !opts.InvertMatch && len(opts.Patterns) == 1 {
					candMu.Lock()
					if len(allCandidates) < 25000 {
						allCandidates = append(allCandidates, fc)
					}
					candMu.Unlock()
				}
				var data []byte
				var ok bool
				data, buf, ok = readFileBounded(fc.absPath, maxBytes, buf)
				if !ok || len(data) == 0 {
					continue
				}
				if !opts.InvertMatch && !fastPrefilter(data, queries) {
					continue
				}

				lines := strings.Split(string(data), "\n")
				scanLines := lines
				if len(scanLines) > 0 && scanLines[len(scanLines)-1] == "" && data[len(data)-1] == '\n' {
					scanLines = scanLines[:len(scanLines)-1]
				}
				var matches []Match
				rawBytes := 0
				if opts.InvertMatch {
					for idx, line := range scanLines {
						hitAny := false
						for _, q := range queries {
							if q.re.FindStringIndex(line) != nil {
								hitAny = true
								break
							}
						}
						if !hitAny {
							matches = append(matches, Match{
								LineNum:  idx + 1,
								Col:      0,
								MatchEnd: min(len(line), 16),
								Text:     line,
							})
							rawBytes += len(fc.relPath) + 7 + len(line)
						}
					}
				} else {
					for idx, line := range scanLines {
						for qi, q := range queries {
							loc := q.re.FindStringIndex(line)
							if loc != nil {
								matches = append(matches, Match{
									LineNum:    idx + 1,
									Col:        loc[0],
									MatchEnd:   loc[1],
									Text:       line,
									WholeWord:  isWholeWord(line, loc[0], loc[1]),
									QueryIndex: qi,
								})
								rawBytes += len(fc.relPath) + 7 + len(line)
								break
							}
						}
					}
				}
				if len(matches) == 0 {
					continue
				}

				syms := lang.ExtractSymbols(fc.relPath, lines)
				var filtered []Match
				for i := range matches {
					m := &matches[i]
					if def := lang.IsDefinitionLine(syms, m.LineNum); def != nil {
						m.IsDef = true
						m.Enclosing = def
					} else if enc := lang.EnclosingSymbol(syms, m.LineNum); enc != nil {
						m.Enclosing = enc
					}
					if !opts.SymbolsOnly || m.IsDef {
						filtered = append(filtered, *m)
					}
				}
				if len(filtered) == 0 {
					continue
				}

				fr := FileResult{
					Path:      fc.absPath,
					RelPath:   fc.relPath,
					Lang:      lang.Detect(fc.relPath).Name,
					TotalHits: len(filtered),
					Matches:   filtered,
					Symbols:   syms,
				}
				if opts.Mode == ModeScope || opts.ContextLines > 0 || opts.BeforeLines > 0 || opts.AfterLines > 0 {
					fr.Lines = lines
				}
				outCh <- scanOut{fr: fr, rawBytes: rawBytes}
			}
		}()
	}

	go func() {
		_, walkErr = walkParallel(opts.Paths, opts, candCh, &scanned)
		close(candCh)
		scanWG.Wait()
		close(outCh)
	}()

	var files []FileResult
	totalRaw := 0
	totalHits := 0
	for item := range outCh {
		files = append(files, item.fr)
		totalRaw += item.rawBytes
		totalHits += item.fr.TotalHits
	}

	if walkErr != nil {
		return nil, walkErr
	}

	dirtyWG.Wait()
	for i := range files {
		files[i].Dirty = dirtyFiles != nil && dirtyFiles[files[i].RelPath]
		files[i].Score = scoreFile(files[i].RelPath, files[i].Dirty, files[i].Matches, opts.IncludeTests)
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].Score != files[j].Score {
			return files[i].Score > files[j].Score
		}
		if files[i].TotalHits != files[j].TotalHits {
			return files[i].TotalHits > files[j].TotalHits
		}
		return files[i].RelPath < files[j].RelPath
	})

	res := &Result{
		Patterns:     opts.Patterns,
		Root:         primaryRoot,
		FilesScanned: int(scanned.Load()),
		FilesMatched: len(files),
		TotalMatches: totalHits,
		RawGrepBytes: totalRaw,
		Files:        files,
	}

	if len(files) == 0 && !opts.NoFallback && !opts.InvertMatch && len(opts.Patterns) == 1 && len(allCandidates) > 0 {
		res.Fallback = runZeroHitFallback(opts.Patterns[0], allCandidates, dirtyFiles, opts)
	}

	res.ElapsedMs = float64(time.Since(start).Microseconds()) / 1000.0
	return res, nil
}

func splitIdentifier(s string) []string {
	var tokens []string
	var cur strings.Builder
	runes := []rune(s)
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			if cur.Len() > 0 {
				tokens = append(tokens, strings.ToLower(cur.String()))
				cur.Reset()
			}
			continue
		}
		if i > 0 && unicode.IsUpper(r) && (unicode.IsLower(runes[i-1]) || (i+1 < len(runes) && unicode.IsLower(runes[i+1]) && unicode.IsUpper(runes[i-1]))) {
			if cur.Len() > 0 {
				tokens = append(tokens, strings.ToLower(cur.String()))
				cur.Reset()
			}
		}
		cur.WriteRune(unicode.ToLower(r))
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

func matchLinesForQuery(fc fileCandidate, lines []string, q *compiledQuery, dirtyFiles map[string]bool, includeTests bool) (FileResult, bool) {
	var matches []Match
	for idx, line := range lines {
		if loc := q.re.FindStringIndex(line); loc != nil {
			matches = append(matches, Match{
				LineNum:   idx + 1,
				Col:       loc[0],
				MatchEnd:  loc[1],
				Text:      line,
				WholeWord: isWholeWord(line, loc[0], loc[1]),
			})
		}
	}
	if len(matches) == 0 {
		return FileResult{}, false
	}
	dirty := dirtyFiles != nil && dirtyFiles[fc.relPath]
	return FileResult{
		Path:      fc.absPath,
		RelPath:   fc.relPath,
		Lang:      lang.Detect(fc.relPath).Name,
		Dirty:     dirty,
		Score:     scoreFile(fc.relPath, dirty, matches, includeTests),
		TotalHits: len(matches),
		Matches:   matches,
	}, true
}

func sortFallbackFiles(results []FileResult, capN int) []FileResult {
	sort.Slice(results, func(i, j int) bool {
		if results[i].Score != results[j].Score {
			return results[i].Score > results[j].Score
		}
		return results[i].RelPath < results[j].RelPath
	})
	if len(results) > capN {
		results = results[:capN]
	}
	return results
}

func prioritizeFallbackPool(candidates []fileCandidate, dirtyFiles map[string]bool, maxFiles int) []fileCandidate {
	if len(candidates) <= maxFiles {
		return candidates
	}
	code := make([]fileCandidate, 0, maxFiles)
	other := make([]fileCandidate, 0, 512)
	for _, c := range candidates {
		spec := lang.Detect(c.relPath)
		if (dirtyFiles != nil && dirtyFiles[c.relPath]) || (spec.Name != "markdown" && spec.Name != "text" && spec.Name != "config") {
			code = append(code, c)
		} else if len(other) < maxFiles {
			other = append(other, c)
		}
	}
	if len(code) >= maxFiles {
		return code[:maxFiles]
	}
	need := maxFiles - len(code)
	if need > len(other) {
		need = len(other)
	}
	return append(code, other[:need]...)
}

func runZeroHitFallback(pattern string, candidates []fileCandidate, dirtyFiles map[string]bool, opts Options) *FallbackHint {
	tokens := splitIdentifier(pattern)

	var cqFlex, cqCI, cqLongest *compiledQuery
	var flexPat string
	var tokBytes [][]byte
	for _, t := range tokens {
		if len(t) >= 2 && isASCII(t) {
			tokBytes = append(tokBytes, []byte(strings.ToLower(t)))
		}
	}

	if len(tokens) >= 2 {
		var escaped []string
		for _, t := range tokens {
			if len(t) > 0 {
				escaped = append(escaped, regexp.QuoteMeta(t))
			}
		}
		if len(escaped) >= 2 {
			flexPat = strings.Join(escaped, `[_.\-\s]?`)
			if cq, err := compileQuery(flexPat, false, false, false, true); err == nil {
				var reqs [][]byte
				for _, t := range tokens {
					if len(t) > 0 && isASCII(t) {
						reqs = append(reqs, []byte(strings.ToLower(t)))
					}
				}
				sort.Slice(reqs, func(i, j int) bool { return len(reqs[i]) > len(reqs[j]) })
				cq.requiredCI = reqs
				cqFlex = cq
			}
		}
	}

	if hasUpper(pattern) && !opts.IgnoreCase {
		if cq, err := compileQuery(pattern, opts.FixedStrings, opts.WordRegexp, false, true); err == nil {
			cqCI = cq
		}
	}

	longest := ""
	if len(tokens) >= 2 {
		for _, t := range tokens {
			if len(t) > len(longest) {
				longest = t
			}
		}
		if len(longest) >= 4 {
			if cq, err := compileQuery(longest, true, false, false, true); err == nil {
				cqLongest = cq
			}
		}
	}

	var stage1Files, stage2Files, stage4Files []FileResult
	if cqFlex != nil || cqCI != nil || cqLongest != nil {
		pool := prioritizeFallbackPool(candidates, dirtyFiles, 4000)
		workers := min(runtime.NumCPU(), max(1, min(12, len(pool))))
		jobs := make(chan fileCandidate, workers*4)
		var mu sync.Mutex
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				buf := make([]byte, 0, 64*1024)
				var loc1, loc2, loc4 []FileResult
				for fc := range jobs {
					var data []byte
					var ok bool
					data, buf, ok = readFileBounded(fc.absPath, 2*1024*1024, buf)
					if !ok || len(data) == 0 {
						continue
					}
					hit1 := cqFlex != nil && fastPrefilter(data, []*compiledQuery{cqFlex})
					hit2 := cqCI != nil && fastPrefilter(data, []*compiledQuery{cqCI})
					hit4 := false
					if cqLongest != nil && fastPrefilter(data, []*compiledQuery{cqLongest}) {
						if len(tokBytes) >= 2 {
							found := 0
							for _, tb := range tokBytes {
								if containsASCIIFold(data, tb) {
									found++
									if found >= 2 {
										hit4 = true
										break
									}
								}
							}
						} else {
							low := strings.ToLower(string(data))
							found := 0
							for _, t := range tokens {
								if len(t) >= 2 && strings.Contains(low, t) {
									found++
								}
							}
							hit4 = found >= 2
						}
					}
					if !hit1 && !hit2 && !hit4 {
						continue
					}
					lines := strings.Split(string(data), "\n")
					if hit1 {
						if fr, ok := matchLinesForQuery(fc, lines, cqFlex, dirtyFiles, opts.IncludeTests); ok {
							loc1 = append(loc1, fr)
						}
					}
					if hit2 {
						if fr, ok := matchLinesForQuery(fc, lines, cqCI, dirtyFiles, opts.IncludeTests); ok {
							loc2 = append(loc2, fr)
						}
					}
					if hit4 {
						if fr, ok := matchLinesForQuery(fc, lines, cqLongest, dirtyFiles, opts.IncludeTests); ok {
							loc4 = append(loc4, fr)
						}
					}
				}
				if len(loc1) > 0 || len(loc2) > 0 || len(loc4) > 0 {
					mu.Lock()
					stage1Files = append(stage1Files, loc1...)
					stage2Files = append(stage2Files, loc2...)
					stage4Files = append(stage4Files, loc4...)
					mu.Unlock()
				}
			}()
		}
		for _, c := range pool {
			jobs <- c
		}
		close(jobs)
		wg.Wait()
	}

	if len(stage1Files) > 0 {
		return &FallbackHint{
			Stage:   "identifier_case_style",
			Query:   flexPat,
			Files:   sortFallbackFiles(stage1Files, 6),
			Message: fmt.Sprintf("0 exact hits for %q; matched alternate identifier casing/separator (%s)", pattern, flexPat),
		}
	}

	if len(stage2Files) > 0 {
		return &FallbackHint{
			Stage:   "case_insensitive",
			Query:   pattern,
			Files:   sortFallbackFiles(stage2Files, 6),
			Message: fmt.Sprintf("0 exact-case hits for %q; found case-insensitive matches", pattern),
		}
	}

	lowerPat := strings.ToLower(pattern)
	var pathHits []string
	for _, c := range candidates {
		lp := strings.ToLower(c.relPath)
		if strings.Contains(lp, lowerPat) {
			pathHits = append(pathHits, c.relPath)
			continue
		}
		if len(tokens) >= 2 {
			allIn := true
			for _, t := range tokens {
				if len(t) >= 2 && !strings.Contains(lp, t) {
					allIn = false
					break
				}
			}
			if allIn {
				pathHits = append(pathHits, c.relPath)
			}
		}
	}
	if len(pathHits) > 0 {
		sort.Strings(pathHits)
		if len(pathHits) > 12 {
			pathHits = pathHits[:12]
		}
		return &FallbackHint{
			Stage:   "filename_match",
			Query:   pattern,
			Paths:   pathHits,
			Message: fmt.Sprintf("0 content hits for %q; matching file paths found", pattern),
		}
	}

	if len(stage4Files) > 0 {
		return &FallbackHint{
			Stage:   "token_cooccurrence",
			Query:   strings.Join(tokens, " + "),
			Files:   sortFallbackFiles(stage4Files, 5),
			Message: fmt.Sprintf("0 exact hits for %q; files containing multiple sub-tokens (%s)", pattern, strings.Join(tokens, ", ")),
		}
	}

	if suggestions := fuzzySymbolSuggestions(pattern, candidates, dirtyFiles); len(suggestions) > 0 {
		return &FallbackHint{
			Stage:   "symbol_suggestion",
			Query:   pattern,
			Paths:   suggestions,
			Message: fmt.Sprintf("0 hits for %q; closest symbol definitions", pattern),
		}
	}

	return nil
}

func normalizeSymToken(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

func boundedEditDistance(a, b string, maxDist int) int {
	la, lb := len(a), len(b)
	diff := la - lb
	if diff < 0 {
		diff = -diff
	}
	if diff > maxDist {
		return maxDist + 1
	}
	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		rowMin := curr[0]
		for j := 1; j <= lb; j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			curr[j] = min(prev[j]+1, min(curr[j-1]+1, prev[j-1]+cost))
			if curr[j] < rowMin {
				rowMin = curr[j]
			}
		}
		if rowMin > maxDist {
			return maxDist + 1
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}

func fuzzySymbolSuggestions(pattern string, candidates []fileCandidate, dirtyFiles map[string]bool) []string {
	if strings.ContainsAny(pattern, `|*+?[](){}^$\`) {
		return nil
	}
	qNorm := normalizeSymToken(pattern)
	if len(qNorm) < 4 || len(qNorm) > 64 {
		return nil
	}
	ordered := make([]fileCandidate, 0, min(len(candidates), 240))
	for _, c := range candidates {
		spec := lang.Detect(c.relPath)
		if spec.Name == "text" || spec.Name == "config" || spec.Name == "markdown" || spec.Name == "yaml" {
			continue
		}
		ordered = append(ordered, c)
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		di := dirtyFiles != nil && dirtyFiles[ordered[i].relPath]
		dj := dirtyFiles != nil && dirtyFiles[ordered[j].relPath]
		if di != dj {
			return di
		}
		return ordered[i].relPath < ordered[j].relPath
	})
	if len(ordered) > 240 {
		ordered = ordered[:240]
	}
	if len(ordered) == 0 {
		return nil
	}

	maxDist := min(3, max(2, len(qNorm)/4))
	type symCand struct {
		dist  int
		entry string
	}
	workers := min(runtime.NumCPU(), min(8, len(ordered)))
	jobs := make(chan fileCandidate, len(ordered))
	for _, fc := range ordered {
		jobs <- fc
	}
	close(jobs)

	var mu sync.Mutex
	var hits []symCand
	seen := make(map[string]bool)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 0, 64*1024)
			var local []symCand
			for fc := range jobs {
				var data []byte
				var ok bool
				data, buf, ok = readFileBounded(fc.absPath, 192*1024, buf)
				if !ok || len(data) == 0 {
					continue
				}
				syms := lang.ExtractSymbols(fc.relPath, strings.Split(string(data), "\n"))
				for _, s := range syms {
					sNorm := normalizeSymToken(s.Name)
					if len(sNorm) < 3 {
						continue
					}
					dist := maxDist + 1
					if strings.Contains(sNorm, qNorm) || (len(sNorm) >= 5 && strings.Contains(qNorm, sNorm)) {
						dist = 1
					} else {
						d := boundedEditDistance(qNorm, sNorm, maxDist)
						if d <= maxDist && float64(d)/float64(max(len(qNorm), len(sNorm))) <= 0.34 {
							dist = d
						}
					}
					if dist <= maxDist {
						local = append(local, symCand{
							dist:  dist,
							entry: fmt.Sprintf("%s:L%d %s %s", fc.relPath, s.StartLine, s.Kind, s.Name),
						})
					}
				}
			}
			if len(local) > 0 {
				mu.Lock()
				for _, h := range local {
					if !seen[h.entry] {
						seen[h.entry] = true
						hits = append(hits, h)
					}
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].dist != hits[j].dist {
			return hits[i].dist < hits[j].dist
		}
		return hits[i].entry < hits[j].entry
	})
	if len(hits) > 5 {
		hits = hits[:5]
	}
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.entry
	}
	return out
}

type RepoMapEntry struct {
	RelPath string
	Lang    string
	Lines   int
	TopSyms []string
	Dirty   bool
}

func BuildRepoMap(root string, opts Options) ([]RepoMapEntry, float64, error) {
	start := time.Now()
	if err := ValidateWalkRoots([]string{root}, opts.AllowRoot); err != nil {
		return nil, 0, err
	}
	absRoot, _ := filepath.Abs(root)

	var dirty map[string]bool
	var dWG sync.WaitGroup
	dWG.Add(1)
	go func() {
		defer dWG.Done()
		dirty = ignore.GitDirtyFiles(absRoot)
	}()

	candCh := make(chan fileCandidate, 1024)
	var scanned atomic.Int64
	out := make(chan RepoMapEntry, 256)

	workers := min(runtime.NumCPU(), 12)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 0, 64*1024)
			for fc := range candCh {
				var data []byte
				var ok bool
				data, buf, ok = readFileBounded(fc.absPath, 2*1024*1024, buf)
				if !ok {
					continue
				}
				lines := strings.Split(string(data), "\n")
				syms := lang.ExtractSymbols(fc.relPath, lines)
				var top []string
				for _, s := range syms {
					if s.Depth <= 4 || s.Kind == "class" || s.Kind == "type" || s.Kind == "func" || s.Kind == "h1" || s.Kind == "h2" {
						top = append(top, s.Name)
						if len(top) >= 6 {
							break
						}
					}
				}
				out <- RepoMapEntry{
					RelPath: fc.relPath,
					Lang:    lang.Detect(fc.relPath).Name,
					Lines:   len(lines),
					TopSyms: top,
				}
			}
		}()
	}

	var walkErr error
	go func() {
		_, walkErr = walkParallel([]string{root}, opts, candCh, &scanned)
		close(candCh)
		wg.Wait()
		close(out)
	}()

	var entries []RepoMapEntry
	for e := range out {
		entries = append(entries, e)
	}
	if walkErr != nil {
		return nil, 0, walkErr
	}
	dWG.Wait()
	for i := range entries {
		entries[i].Dirty = dirty != nil && dirty[entries[i].RelPath]
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Dirty != entries[j].Dirty {
			return entries[i].Dirty
		}
		return entries[i].RelPath < entries[j].RelPath
	})
	return entries, float64(time.Since(start).Microseconds()) / 1000.0, nil
}
