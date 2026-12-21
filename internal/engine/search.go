package engine

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"regexp/syntax"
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
	MaxMatches    int
	MaxScopeLines int
	ContextLines  int
	BeforeLines   int
	AfterLines    int
	MaxDepth      int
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
	enriched  bool
	explicit  bool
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
	Warnings     []string      `json:"warnings,omitempty"`
}

type foldNeedle struct {
	needle  []byte
	rareIdx int
	rareLo  byte
	rareHi  byte
}

func makeFoldNeedle(needleLower []byte) foldNeedle {
	if len(needleLower) == 0 {
		return foldNeedle{needle: needleLower}
	}
	idx := rarestByteOffset(needleLower)
	lo := needleLower[idx]
	hi := lo
	if lo >= 'a' && lo <= 'z' {
		hi = lo - 32
	}
	return foldNeedle{needle: needleLower, rareIdx: idx, rareLo: lo, rareHi: hi}
}

func makeFoldNeedles(list [][]byte) []foldNeedle {
	if len(list) == 0 {
		return nil
	}
	out := make([]foldNeedle, len(list))
	for i, b := range list {
		out[i] = makeFoldNeedle(b)
	}
	return out
}

type compiledQuery struct {
	raw         string
	normalized  string
	re          *regexp.Regexp
	literal     []byte
	literalCI   foldNeedle     // lowercased ASCII bytes + precomputed rare anchor
	hasLitCI    bool
	required    [][]byte       // case-sensitive required substrings (all must match)
	requiredCI  []foldNeedle   // case-insensitive lowercased ASCII required substrings (all must match)
	anyOfConj   [][][]byte     // case-sensitive DNF alternation witnesses: at least one branch must match ALL its literals
	anyOfConjCI [][]foldNeedle // case-insensitive DNF alternation witnesses
	exactAlt    [][]byte       // non-nil when query is a pure literal alternation (a|b|c) with !wordRegexp -> bypasses Go regexp completely!
	exactAltCI  []foldNeedle
	wordRegexp  bool
	asciiCI     bool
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

type astPrefilter struct {
	required  [][]byte
	anyOfConj [][][]byte
	exactAlt  [][]byte // populated ONLY when the entire node is a pure literal alternation (no regex ops)
	isExact   bool     // true when node is a pure literal
}

func runesToLiteralBytes(runes []rune, foldASCII bool) ([]byte, bool) {
	if len(runes) == 0 {
		return nil, false
	}
	if !foldASCII {
		return []byte(string(runes)), true
	}
	out := make([]byte, len(runes))
	for i, r := range runes {
		if r >= 0x80 {
			return nil, false
		}
		if r >= 'A' && r <= 'Z' {
			r += 32
		}
		out[i] = byte(r)
	}
	return out, true
}

func dedupeSortByLenDesc(list [][]byte) [][]byte {
	if len(list) <= 1 {
		return list
	}
	seen := make(map[string]bool, len(list))
	out := make([][]byte, 0, len(list))
	for _, b := range list {
		if len(b) == 0 {
			continue
		}
		k := string(b)
		if !seen[k] {
			seen[k] = true
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return bytes.Compare(out[i], out[j]) < 0
	})
	return out
}

// unfactorLiterals reverses regexp/syntax's prefix/suffix factoring (e.g. `c(?:apacity|ristina)` -> `capacity|cristina`)
// so extractASTPrefilter preserves full multi-byte branch witnesses instead of single-byte prefixes like "c".
func unfactorLiterals(node *syntax.Regexp) *syntax.Regexp {
	if node == nil {
		return nil
	}
	if len(node.Sub) > 0 {
		cp := *node
		cp.Sub = make([]*syntax.Regexp, len(node.Sub))
		for i, s := range node.Sub {
			cp.Sub[i] = unfactorLiterals(s)
		}
		node = &cp
	}
	if node.Op != syntax.OpConcat || len(node.Sub) < 2 {
		return node
	}

	// Merge adjacent OpLiterals with matching FoldCase flags first.
	merged := make([]*syntax.Regexp, 0, len(node.Sub))
	for _, s := range node.Sub {
		if s.Op == syntax.OpLiteral && len(merged) > 0 && merged[len(merged)-1].Op == syntax.OpLiteral &&
			(merged[len(merged)-1].Flags&syntax.FoldCase) == (s.Flags&syntax.FoldCase) {
			prev := *merged[len(merged)-1]
			prev.Rune = append(append([]rune(nil), prev.Rune...), s.Rune...)
			merged[len(merged)-1] = &prev
			continue
		}
		merged = append(merged, s)
	}
	node.Sub = merged

	// Distribute OpLiteral prefix/suffix across an adjacent OpAlternate when branch count stays bounded.
	const maxDist = 24
	for i := 0; i+1 < len(node.Sub); i++ {
		if node.Sub[i].Op == syntax.OpLiteral && node.Sub[i+1].Op == syntax.OpAlternate && len(node.Sub[i+1].Sub) <= maxDist {
			lit := node.Sub[i]
			alt := node.Sub[i+1]
			newSubs := make([]*syntax.Regexp, len(alt.Sub))
			for j, b := range alt.Sub {
				c := &syntax.Regexp{Op: syntax.OpConcat, Flags: node.Flags, Sub: []*syntax.Regexp{lit, b}}
				newSubs[j] = unfactorLiterals(c)
			}
			distAlt := &syntax.Regexp{Op: syntax.OpAlternate, Flags: alt.Flags, Sub: newSubs}
			next := make([]*syntax.Regexp, 0, len(node.Sub)-1)
			next = append(next, node.Sub[:i]...)
			next = append(next, distAlt)
			next = append(next, node.Sub[i+2:]...)
			if len(next) == 1 {
				return next[0]
			}
			return unfactorLiterals(&syntax.Regexp{Op: syntax.OpConcat, Flags: node.Flags, Sub: next})
		}
		if node.Sub[i].Op == syntax.OpAlternate && node.Sub[i+1].Op == syntax.OpLiteral && len(node.Sub[i].Sub) <= maxDist {
			alt := node.Sub[i]
			lit := node.Sub[i+1]
			newSubs := make([]*syntax.Regexp, len(alt.Sub))
			for j, b := range alt.Sub {
				c := &syntax.Regexp{Op: syntax.OpConcat, Flags: node.Flags, Sub: []*syntax.Regexp{b, lit}}
				newSubs[j] = unfactorLiterals(c)
			}
			distAlt := &syntax.Regexp{Op: syntax.OpAlternate, Flags: alt.Flags, Sub: newSubs}
			next := make([]*syntax.Regexp, 0, len(node.Sub)-1)
			next = append(next, node.Sub[:i]...)
			next = append(next, distAlt)
			next = append(next, node.Sub[i+2:]...)
			if len(next) == 1 {
				return next[0]
			}
			return unfactorLiterals(&syntax.Regexp{Op: syntax.OpConcat, Flags: node.Flags, Sub: next})
		}
	}
	return node
}

// extractASTPrefilter extracts sound required (AND) and DNF alternation (OR of ANDs) literal witnesses from a parsed regex AST.
// Soundness invariant: every byte slice matching node must satisfy all `required` and (if non-empty) at least one branch of `anyOfConj`.
func extractASTPrefilter(node *syntax.Regexp, globalCI bool) astPrefilter {
	if node == nil {
		return astPrefilter{}
	}
	switch node.Op {
	case syntax.OpLiteral:
		nodeFold := node.Flags&syntax.FoldCase != 0
		if !globalCI && nodeFold {
			return astPrefilter{}
		}
		if b, ok := runesToLiteralBytes(node.Rune, globalCI); ok && len(b) > 0 {
			// When inline (?-i) disables folding inside a globalCI query, lowercased b is still a sound prefilter
			// superset, but isExact must stay false so exactAlt never bypasses q.re's case-sensitive check.
			return astPrefilter{required: [][]byte{b}, isExact: nodeFold == globalCI}
		}
		return astPrefilter{}
	case syntax.OpCapture:
		if len(node.Sub) == 1 {
			return extractASTPrefilter(node.Sub[0], globalCI)
		}
	case syntax.OpPlus:
		if len(node.Sub) == 1 {
			sp := extractASTPrefilter(node.Sub[0], globalCI)
			sp.isExact = false
			sp.exactAlt = nil
			return sp
		}
	case syntax.OpRepeat:
		if node.Min >= 1 && len(node.Sub) == 1 {
			sp := extractASTPrefilter(node.Sub[0], globalCI)
			sp.isExact = false
			sp.exactAlt = nil
			return sp
		}
	case syntax.OpConcat:
		var reqs [][]byte
		var bestAny [][][]byte
		for _, sub := range node.Sub {
			sp := extractASTPrefilter(sub, globalCI)
			if len(sp.required) > 0 {
				reqs = append(reqs, sp.required...)
			}
			if len(sp.anyOfConj) > 0 && (len(bestAny) == 0 || len(sp.anyOfConj) < len(bestAny)) {
				bestAny = sp.anyOfConj
			}
		}
		return astPrefilter{
			required:  dedupeSortByLenDesc(reqs),
			anyOfConj: bestAny,
		}
	case syntax.OpAlternate:
		const maxBranches = 24
		var branches [][][]byte
		var exactBranches [][]byte
		allExact := true
		for _, sub := range node.Sub {
			sp := extractASTPrefilter(sub, globalCI)
			if len(sp.anyOfConj) > 0 {
				// Preserve full DNF conjunctions (combining any sibling required literals onto each branch).
				for _, b := range sp.anyOfConj {
					merged := make([][]byte, 0, len(b)+len(sp.required))
					merged = append(merged, b...)
					merged = append(merged, sp.required...)
					branches = append(branches, dedupeSortByLenDesc(merged))
				}
				if len(sp.required) == 0 && len(sp.exactAlt) > 0 {
					exactBranches = append(exactBranches, sp.exactAlt...)
				} else {
					allExact = false
				}
			} else if len(sp.required) > 0 {
				branches = append(branches, dedupeSortByLenDesc(sp.required))
				if sp.isExact && len(sp.required) == 1 {
					exactBranches = append(exactBranches, sp.required[0])
				} else {
					allExact = false
				}
			} else {
				return astPrefilter{}
			}
			if len(branches) > maxBranches {
				return astPrefilter{}
			}
		}
		var outExact [][]byte
		if allExact && len(exactBranches) > 0 {
			outExact = exactBranches
		}
		return astPrefilter{anyOfConj: branches, exactAlt: outExact}
	}
	return astPrefilter{}
}

func compileQuery(pat string, fixed, wordRegexp, caseSensitive, ignoreCase bool) (*compiledQuery, error) {
	cq := &compiledQuery{raw: pat, wordRegexp: wordRegexp}
	ci := ignoreCase || (!caseSensitive && !hasUpper(pat))

	if fixed {
		cq.normalized = regexp.QuoteMeta(pat)
		if !ci {
			cq.literal = []byte(pat)
		} else if isASCII(pat) {
			cq.literalCI = makeFoldNeedle([]byte(strings.ToLower(pat)))
			cq.hasLitCI = true
			cq.asciiCI = true
		}
	} else {
		cq.normalized = NormalizeRegex(pat)
		if isPureLiteral(cq.normalized) {
			if !ci {
				cq.literal = []byte(cq.normalized)
			} else if isASCII(cq.normalized) {
				cq.literalCI = makeFoldNeedle([]byte(strings.ToLower(cq.normalized)))
				cq.hasLitCI = true
				cq.asciiCI = true
			}
		} else {
			astExpr := cq.normalized
			if ci {
				astExpr = "(?i)" + astExpr
			}
			if parsed, perr := syntax.Parse(astExpr, syntax.Perl); perr == nil {
				plan := extractASTPrefilter(unfactorLiterals(parsed.Simplify()), ci)
				if ci {
					if len(plan.required) > 0 || len(plan.anyOfConj) > 0 {
						cq.requiredCI = makeFoldNeedles(plan.required)
						if len(plan.anyOfConj) > 0 {
							cq.anyOfConjCI = make([][]foldNeedle, len(plan.anyOfConj))
							for i, br := range plan.anyOfConj {
								cq.anyOfConjCI[i] = makeFoldNeedles(br)
							}
						}
						cq.asciiCI = true
					}
				} else {
					cq.required = plan.required
					cq.anyOfConj = plan.anyOfConj
				}
				if !wordRegexp && len(plan.exactAlt) > 0 {
					cq.exactAlt = plan.exactAlt
					if ci {
						cq.exactAltCI = makeFoldNeedles(plan.exactAlt)
					}
				}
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
		cq.required = nil
		cq.requiredCI = nil
		cq.anyOfConj = nil
		cq.anyOfConjCI = nil
		cq.exactAlt = nil
		cq.exactAltCI = nil
		if !ci {
			cq.literal = []byte(pat)
		} else if isASCII(pat) {
			cq.literalCI = makeFoldNeedle([]byte(strings.ToLower(pat)))
			cq.hasLitCI = true
			cq.asciiCI = true
		}
	}
	cq.re = re
	return cq, nil
}

// asciiByteRank ranks ASCII bytes from rarest (low) to most frequent (high) in code & JSON.
// Non-letter symbols like '-', '_', '.' skip uppercase folding too (single SIMD bytes.IndexByte!).
var asciiByteRank = func() [256]uint8 {
	var t [256]uint8
	for i := range t {
		t[i] = 40
	}
	rare := map[byte]uint8{
		'z': 4, 'q': 5, 'x': 6, 'j': 7, '~': 3, '`': 3, '^': 3, '|': 8,
		'@': 9, '#': 10, '$': 11, '%': 12, '&': 13, '!': 14, '?': 15,
		'k': 16, 'v': 17, 'w': 18, 'y': 19, 'b': 20, 'f': 22, 'g': 23,
		'-': 12, '_': 18, '.': 21, '/': 25,
		'p': 28, 'm': 29, 'u': 31, 'h': 32, 'd': 35, 'c': 38, 'l': 42,
		'r': 48, 's': 52, 'n': 54, 'i': 56, 'o': 58, 'a': 60, 't': 64, 'e': 70,
		' ': 90, '"': 85, ':': 80, ',': 78,
	}
	for b, r := range rare {
		t[b] = r
		if b >= 'a' && b <= 'z' {
			t[b-32] = r
		}
	}
	return t
}()

func rarestByteOffset(needleLower []byte) int {
	bestIdx := 0
	bestRank := uint16(asciiByteRank[needleLower[0]])
	if needleLower[0] >= 'a' && needleLower[0] <= 'z' {
		bestRank += 12 // letters need 2 IndexByte scans (lo+hi); non-letters need only 1!
	}
	for i := 1; i < len(needleLower); i++ {
		c := needleLower[i]
		r := uint16(asciiByteRank[c])
		if c >= 'a' && c <= 'z' {
			r += 12
		}
		if r < bestRank {
			bestRank = r
			bestIdx = i
		}
	}
	return bestIdx
}

func matchFoldFull(slice, needleLower []byte, skipIdx int) bool {
	for i := 0; i < len(needleLower); i++ {
		if i == skipIdx {
			continue
		}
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

// indexFoldNeedle returns the byte offset of the first case-insensitive ASCII occurrence using a precomputed rare byte anchor.
func indexFoldNeedle(haystack []byte, fn foldNeedle) int {
	needleLower := fn.needle
	nlen := len(needleLower)
	if nlen == 0 {
		return 0
	}
	hlen := len(haystack)
	if hlen < nlen {
		return -1
	}
	rareIdx := fn.rareIdx
	rareLo := fn.rareLo
	rareHi := fn.rareHi

	// Valid anchor positions in haystack are [rareIdx, hlen - nlen + rareIdx + 1)
	startOff := rareIdx
	endOff := hlen - nlen + rareIdx + 1

	if rareLo == rareHi {
		for i := startOff; i < endOff; {
			idx := bytes.IndexByte(haystack[i:endOff], rareLo)
			if idx < 0 {
				return -1
			}
			pos := i + idx
			cand := pos - rareIdx
			if matchFoldFull(haystack[cand:cand+nlen], needleLower, rareIdx) {
				return cand
			}
			i = pos + 1
		}
		return -1
	}

	nextLo := bytes.IndexByte(haystack[startOff:endOff], rareLo)
	if nextLo >= 0 {
		nextLo += startOff
	}
	nextHi := bytes.IndexByte(haystack[startOff:endOff], rareHi)
	if nextHi >= 0 {
		nextHi += startOff
	}
	for {
		var pos int
		if nextLo < 0 && nextHi < 0 {
			return -1
		} else if nextLo < 0 {
			pos = nextHi
		} else if nextHi < 0 {
			pos = nextLo
		} else if nextLo < nextHi {
			pos = nextLo
		} else {
			pos = nextHi
		}
		cand := pos - rareIdx
		if matchFoldFull(haystack[cand:cand+nlen], needleLower, rareIdx) {
			return cand
		}
		after := pos + 1
		if after >= endOff {
			return -1
		}
		if pos == nextLo {
			if idx := bytes.IndexByte(haystack[after:endOff], rareLo); idx >= 0 {
				nextLo = after + idx
			} else {
				nextLo = -1
			}
		}
		if pos == nextHi {
			if idx := bytes.IndexByte(haystack[after:endOff], rareHi); idx >= 0 {
				nextHi = after + idx
			} else {
				nextHi = -1
			}
		}
	}
}

func indexASCIIFold(haystack, needleLower []byte) int {
	return indexFoldNeedle(haystack, makeFoldNeedle(needleLower))
}

func containsASCIIFold(haystack, needleLower []byte) bool {
	return indexASCIIFold(haystack, needleLower) >= 0
}

func queryPrefilterMatch(data []byte, q *compiledQuery) bool {
	if q.literal != nil {
		return bytes.Contains(data, q.literal)
	}
	if q.hasLitCI {
		return indexFoldNeedle(data, q.literalCI) >= 0
	}
	if len(q.required) > 0 {
		for _, req := range q.required {
			if !bytes.Contains(data, req) {
				return false
			}
		}
	}
	if len(q.requiredCI) > 0 {
		for _, req := range q.requiredCI {
			if indexFoldNeedle(data, req) < 0 {
				return false
			}
		}
	}
	if len(q.anyOfConj) > 0 {
		matchedBranch := false
		for _, branch := range q.anyOfConj {
			allHit := true
			for _, lit := range branch {
				if !bytes.Contains(data, lit) {
					allHit = false
					break
				}
			}
			if allHit {
				matchedBranch = true
				break
			}
		}
		if !matchedBranch {
			return false
		}
	}
	if len(q.anyOfConjCI) > 0 {
		matchedBranch := false
		for _, branch := range q.anyOfConjCI {
			allHit := true
			for _, lit := range branch {
				if indexFoldNeedle(data, lit) < 0 {
					allHit = false
					break
				}
			}
			if allHit {
				matchedBranch = true
				break
			}
		}
		if !matchedBranch {
			return false
		}
	}
	return true
}

// findQueryMatchInLine returns [start, end] matching Go leftmost-first regexp semantics,
// bypassing Go's NFA regexp engine completely for pure literals and pure-literal alternations.
func findQueryMatchInLine(lineBytes []byte, q *compiledQuery) []int {
	if !q.wordRegexp {
		if q.literal != nil {
			if idx := bytes.Index(lineBytes, q.literal); idx >= 0 {
				return []int{idx, idx + len(q.literal)}
			}
			return nil
		}
		if q.hasLitCI {
			if idx := indexFoldNeedle(lineBytes, q.literalCI); idx >= 0 {
				return []int{idx, idx + len(q.literalCI.needle)}
			}
			return nil
		}
		if len(q.exactAlt) > 0 {
			bestStart, bestEnd := -1, -1
			if q.asciiCI && len(q.exactAltCI) > 0 {
				for _, alt := range q.exactAltCI {
					idx := indexFoldNeedle(lineBytes, alt)
					if idx >= 0 && (bestStart < 0 || idx < bestStart) {
						bestStart = idx
						bestEnd = idx + len(alt.needle)
					}
				}
			} else {
				for _, alt := range q.exactAlt {
					idx := bytes.Index(lineBytes, alt)
					if idx >= 0 && (bestStart < 0 || idx < bestStart) {
						bestStart = idx
						bestEnd = idx + len(alt)
					}
				}
			}
			if bestStart >= 0 {
				return []int{bestStart, bestEnd}
			}
			return nil
		}
	}
	return q.re.FindIndex(lineBytes)
}

func fastPrefilter(data []byte, queries []*compiledQuery) bool {
	for _, q := range queries {
		if queryPrefilterMatch(data, q) {
			return true
		}
	}
	return false
}

type jumpWitness struct {
	needle []byte
	fold   foldNeedle
	ci     bool
}

// buildJumpWitnesses returns a complete covering set of literal witnesses across all queries.
// Returns (witnesses, true) iff every line matching ANY query is guaranteed to contain at least one witness.
func buildJumpWitnesses(queries []*compiledQuery) ([]jumpWitness, bool) {
	var out []jumpWitness
	seen := make(map[string]bool)
	addCS := func(b []byte) {
		if len(b) == 0 {
			return
		}
		key := "0:" + string(b)
		if !seen[key] {
			seen[key] = true
			out = append(out, jumpWitness{needle: b})
		}
	}
	addCI := func(fn foldNeedle) {
		if len(fn.needle) == 0 {
			return
		}
		key := "1:" + string(fn.needle)
		if !seen[key] {
			seen[key] = true
			out = append(out, jumpWitness{needle: fn.needle, fold: fn, ci: true})
		}
	}
	for _, q := range queries {
		switch {
		case q.literal != nil:
			addCS(q.literal)
		case q.hasLitCI:
			addCI(q.literalCI)
		case len(q.required) > 0:
			addCS(q.required[0])
		case len(q.requiredCI) > 0:
			addCI(q.requiredCI[0])
		case len(q.anyOfConj) > 0:
			for _, branch := range q.anyOfConj {
				// branch is sorted longest-first, so branch[0] is the rarest/longest witness
				addCS(branch[0])
			}
		case len(q.anyOfConjCI) > 0:
			for _, branch := range q.anyOfConjCI {
				addCI(branch[0])
			}
		default:
			return nil, false
		}
	}
	if len(out) == 0 || len(out) > 32 {
		return nil, false
	}
	return out, true
}

// scanMatchingLinesBytes scans data []byte with zero whole-file string copy or split.
// When witnesses cover all queries, jumps directly between SIMD witness hits across the file.
func scanMatchingLinesBytes(data []byte, relPath string, queries []*compiledQuery, witnesses []jumpWitness, canJump bool) ([]Match, int) {
	if len(data) == 0 {
		return nil, 0
	}
	effectiveLen := len(data)
	if data[effectiveLen-1] == '\n' {
		effectiveLen--
	}
	body := data[:effectiveLen]

	var matches []Match
	rawBytes := 0

	evalLine := func(lineBytes []byte, lineNum int) {
		for qi, q := range queries {
			if !queryPrefilterMatch(lineBytes, q) {
				continue
			}
			loc := findQueryMatchInLine(lineBytes, q)
			if loc != nil {
				lineStr := string(lineBytes)
				matches = append(matches, Match{
					LineNum:    lineNum,
					Col:        loc[0],
					MatchEnd:   loc[1],
					Text:       lineStr,
					WholeWord:  isWholeWord(lineStr, loc[0], loc[1]),
					QueryIndex: qi,
				})
				rawBytes += len(relPath) + 7 + len(lineBytes)
				break
			}
		}
	}

	if canJump && len(witnesses) > 0 {
		nextPos := make([]int, len(witnesses))
		for i, w := range witnesses {
			if w.ci {
				nextPos[i] = indexFoldNeedle(body, w.fold)
			} else {
				nextPos[i] = bytes.Index(body, w.needle)
			}
		}
		curOff := 0
		countedUpTo := 0
		lineNum := 1
		for curOff < effectiveLen {
			best := -1
			for i, w := range witnesses {
				p := nextPos[i]
				if p >= 0 && p < curOff {
					var rel int
					if w.ci {
						rel = indexFoldNeedle(body[curOff:], w.fold)
					} else {
						rel = bytes.Index(body[curOff:], w.needle)
					}
					if rel < 0 {
						p = -1
					} else {
						p = curOff + rel
					}
					nextPos[i] = p
				}
				if p >= 0 && (best < 0 || p < best) {
					best = p
				}
			}
			if best < 0 {
				break
			}
			lineStart := bytes.LastIndexByte(body[:best], '\n') + 1
			nlRel := bytes.IndexByte(body[best:], '\n')
			lineEnd := effectiveLen
			if nlRel >= 0 {
				lineEnd = best + nlRel
			}
			if lineStart > countedUpTo {
				lineNum += bytes.Count(body[countedUpTo:lineStart], []byte{'\n'})
				countedUpTo = lineStart
			}
			evalLine(body[lineStart:lineEnd], lineNum)
			curOff = lineEnd + 1
		}
		return matches, rawBytes
	}

	// Non-jump fallback (e.g. regex with no literal witness): still scan []byte directly without string(data) copy.
	lineNum := 1
	off := 0
	for off <= effectiveLen {
		nlRel := bytes.IndexByte(body[off:], '\n')
		lineEnd := effectiveLen
		if nlRel >= 0 {
			lineEnd = off + nlRel
		}
		evalLine(body[off:lineEnd], lineNum)
		if nlRel < 0 {
			break
		}
		off = lineEnd + 1
		lineNum++
	}
	return matches, rawBytes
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
	absPath  string
	relPath  string
	regular  bool
	explicit bool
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
		if target == "/" || clean == "/" || filepath.Dir(clean) == clean {
			return fmt.Errorf("refusing to walk filesystem root %q (pass an explicit project directory in \"path\", or use tokgrep_mac for whole-disk Spotlight search)", clean)
		}
		if cleanHome != "" && clean == cleanHome {
			return fmt.Errorf("refusing to walk bare home directory %q (pass a project subdirectory, set allow_root/--allow-root, or use tokgrep_mac)", clean)
		}
	}
	return nil
}

// walkParallel walks directory trees across multiple goroutines WITHOUT per-file lstat syscalls.
// When multiple roots are passed and some are missing, missing roots are returned as warnings while valid roots still run.
func walkParallel(roots []string, opts Options, out chan<- []fileCandidate, scanned *atomic.Int64) (string, []string, error) {
	if len(roots) == 0 {
		roots = []string{"."}
	}
	primaryRoot, _ := filepath.Abs(roots[0])

	type dirTask struct {
		rootAbs    string
		displayPfx string
		dirAbs     string
		dirRel     string
		depth      int
		ign        *ignore.Matcher
	}

	var stackMu sync.Mutex
	stackCond := sync.NewCond(&stackMu)
	var dirStack []dirTask
	activeWorkers := 0

	expandedRoots := make([]string, 0, len(roots))
	for _, r := range roots {
		if strings.ContainsAny(r, "*?[") {
			if _, serr := os.Stat(r); serr != nil {
				if matches, gerr := filepath.Glob(r); gerr == nil && len(matches) > 0 {
					sort.Strings(matches)
					expandedRoots = append(expandedRoots, matches...)
					continue
				}
			}
		}
		expandedRoots = append(expandedRoots, r)
	}
	roots = expandedRoots

	cwd, _ := os.Getwd()
	multiRoot := len(roots) > 1
	var warnings []string
	var firstErr error
	validRoots := 0
	var rootFiles []fileCandidate

	for _, r := range roots {
		absRoot, err := filepath.Abs(r)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			warnings = append(warnings, fmt.Sprintf("skipped invalid path %s: %v", r, err))
			continue
		}
		info, err := os.Stat(absRoot)
		if err != nil {
			if strings.ContainsAny(r, "*?[") {
				err = fmt.Errorf("glob pattern %q matched no files", r)
			}
			if firstErr == nil {
				firstErr = err
			}
			warnings = append(warnings, fmt.Sprintf("skipped missing path %s: %v", r, err))
			continue
		}
		if validRoots == 0 {
			primaryRoot = absRoot
		}
		validRoots++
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
			rootFiles = append(rootFiles, fileCandidate{absPath: absRoot, relPath: filepath.ToSlash(rel), regular: info.Mode().IsRegular(), explicit: true})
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
		dirStack = append(dirStack, dirTask{rootAbs: absRoot, displayPfx: pfx, dirAbs: absRoot, dirRel: "", depth: 0, ign: ign})
	}

	if len(rootFiles) > 0 {
		var regRootFiles []fileCandidate
		for _, fc := range rootFiles {
			if !fc.regular || len(rootFiles) <= 16 {
				out <- []fileCandidate{fc}
			} else {
				regRootFiles = append(regRootFiles, fc)
			}
		}
		if len(regRootFiles) > 0 {
			out <- regRootFiles
		}
	}

	if validRoots == 0 {
		if firstErr != nil {
			return primaryRoot, nil, firstErr
		}
		return primaryRoot, nil, fmt.Errorf("no valid search paths provided")
	}
	if len(dirStack) == 0 {
		return primaryRoot, warnings, nil
	}

	explicitMatch := len(opts.ExtFilter) > 0 || len(opts.Globs) > 0
	walkWorkers := min(runtime.NumCPU(), 10)
	var wWG sync.WaitGroup
	for w := 0; w < walkWorkers; w++ {
		wWG.Add(1)
		go func() {
			defer wWG.Done()
			const batchCap = 32
			batch := make([]fileCandidate, 0, batchCap)
			flush := func() {
				if len(batch) > 0 {
					out <- batch
					batch = make([]fileCandidate, 0, batchCap)
				}
			}
			for {
				stackMu.Lock()
				for len(dirStack) == 0 && activeWorkers > 0 {
					stackCond.Wait()
				}
				if len(dirStack) == 0 {
					stackMu.Unlock()
					flush()
					return
				}
				dt := dirStack[len(dirStack)-1]
				dirStack = dirStack[:len(dirStack)-1]
				activeWorkers++
				stackMu.Unlock()

				var entries []os.DirEntry
				var err error
				if f, oerr := os.Open(dt.dirAbs); oerr == nil {
					entries, err = f.ReadDir(-1)
					_ = f.Close()
				} else {
					err = oerr
				}

				var subDirs []dirTask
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

					canDescend := opts.MaxDepth <= 0 || dt.depth+1 < opts.MaxDepth
					for _, e := range entries {
						base := e.Name()
						rel := base
						if dt.dirRel != "" {
							rel = dt.dirRel + "/" + base
						}
						if e.IsDir() {
							if !canDescend {
								continue
							}
							if activeIgn.ShouldSkipDir(rel, base) {
								continue
							}
							if len(opts.ExcludeGlobs) > 0 && matchGlobs(rel, base, opts.ExcludeGlobs) {
								continue
							}
							subDirs = append(subDirs, dirTask{
								rootAbs:    dt.rootAbs,
								displayPfx: dt.displayPfx,
								dirAbs:     filepath.Join(dt.dirAbs, base),
								dirRel:     rel,
								depth:      dt.depth + 1,
								ign:        activeIgn,
							})
							continue
						}
						if !e.Type().IsRegular() {
							continue
						}
						if len(opts.ExtFilter) > 0 && !matchExts(base, opts.ExtFilter) {
							continue
						}
						if len(opts.Globs) > 0 && !matchGlobs(rel, base, opts.Globs) {
							continue
						}
						if activeIgn.ShouldSkipFileNameWithExplicit(rel, base, explicitMatch) {
							continue
						}
						if len(opts.ExcludeGlobs) > 0 && matchGlobs(rel, base, opts.ExcludeGlobs) {
							continue
						}
						dispRel := rel
						if dt.displayPfx != "" {
							dispRel = dt.displayPfx + "/" + rel
						}
						scanned.Add(1)
						batch = append(batch, fileCandidate{absPath: filepath.Join(dt.dirAbs, base), relPath: dispRel, regular: true})
						if len(batch) >= batchCap {
							flush()
						}
					}
				}

				stackMu.Lock()
				activeWorkers--
				if len(subDirs) > 0 {
					dirStack = append(dirStack, subDirs...)
					stackCond.Broadcast()
				} else if len(dirStack) == 0 && activeWorkers == 0 {
					stackCond.Broadcast()
				}
				stackMu.Unlock()
			}
		}()
	}

	wWG.Wait()
	return primaryRoot, warnings, nil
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

var readBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 64*1024)
		return &b
	},
}

func getReadBuf() *[]byte {
	return readBufPool.Get().(*[]byte)
}

func putReadBuf(bp *[]byte) {
	if cap(*bp) <= 256*1024 {
		*bp = (*bp)[:0]
		readBufPool.Put(bp)
	}
}

func sortFileResults(files []FileResult) {
	sort.Slice(files, func(i, j int) bool {
		if files[i].Score != files[j].Score {
			return files[i].Score > files[j].Score
		}
		if files[i].TotalHits != files[j].TotalHits {
			return files[i].TotalHits > files[j].TotalHits
		}
		return files[i].RelPath < files[j].RelPath
	})
}

// enrichTopFileSymbols iteratively enriches files[:limit] using exact block-comment/fence-aware
// symbol extraction and globally re-sorts whenever false-positive quick-def scores drop,
// guaranteeing exact global top-K parity with eager symbol extraction.
func enrichTopFileSymbols(files []FileResult, maxBytes int64, limit int, includeTests bool) {
	if limit > len(files) {
		limit = len(files)
	}
	if limit <= 0 {
		return
	}
	enrichOne := func(f *FileResult, buf []byte) ([]byte, bool) {
		f.enriched = true
		if !lang.HasSymbols(f.RelPath) || len(f.Matches) == 0 {
			return buf, false
		}
		var data []byte
		var ok bool
		fileMaxBytes := maxBytes
		if f.explicit && fileMaxBytes < 32*1024*1024 {
			fileMaxBytes = 32 * 1024 * 1024
		}
		data, buf, ok = readFileBounded(f.Path, fileMaxBytes, buf, true)
		if !ok || len(data) == 0 {
			return buf, false
		}
		lines := strings.Split(string(data), "\n")
		syms := lang.ExtractSymbols(f.RelPath, lines)
		f.Symbols = syms
		defChanged := false
		for i := range f.Matches {
			m := &f.Matches[i]
			prevDef := m.IsDef
			m.IsDef = false
			m.Enclosing = nil
			if len(syms) > 0 {
				if def := lang.IsDefinitionLine(syms, m.LineNum); def != nil {
					m.IsDef = true
					m.Enclosing = def
				} else if enc := lang.EnclosingSymbol(syms, m.LineNum); enc != nil {
					m.Enclosing = enc
				}
			}
			if m.IsDef != prevDef {
				defChanged = true
			}
		}
		if defChanged {
			f.Score = scoreFile(f.RelPath, f.Dirty, f.Matches, includeTests)
		}
		return buf, defChanged
	}

	pending := make([]int, 0, limit)
	for {
		pending = pending[:0]
		for i := 0; i < limit; i++ {
			if !files[i].enriched {
				pending = append(pending, i)
			}
		}
		if len(pending) == 0 {
			return
		}

		var anyChanged atomic.Bool
		if len(pending) <= 4 {
			bp := getReadBuf()
			buf := *bp
			for _, fi := range pending {
				var ch bool
				buf, ch = enrichOne(&files[fi], buf)
				if ch {
					anyChanged.Store(true)
				}
			}
			*bp = buf
			putReadBuf(bp)
		} else {
			workers := min(runtime.NumCPU(), min(8, len(pending)))
			var idx atomic.Int64
			var wg sync.WaitGroup
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					bp := getReadBuf()
					buf := *bp
					defer func() {
						*bp = buf
						putReadBuf(bp)
					}()
					for {
						pi := int(idx.Add(1) - 1)
						if pi >= len(pending) {
							return
						}
						var ch bool
						buf, ch = enrichOne(&files[pending[pi]], buf)
						if ch {
							anyChanged.Store(true)
						}
					}
				}()
			}
			wg.Wait()
		}

		if !anyChanged.Load() {
			return
		}
		sortFileResults(files)
	}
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

	// Launch git dirty lookup lazily after 10ms on cache miss so sub-10ms searches never pay git fork+exec latency.
	dirtyMap, dirtyCached := ignore.GitDirtyFilesCachedOnly(primaryRoot)
	var dirtyFiles map[string]bool
	dirtyCtx, dirtyCancel := context.WithCancel(context.Background())
	defer dirtyCancel()
	var dirtyDone chan struct{}
	if !dirtyCached {
		dirtyDone = make(chan struct{})
		go func(root string) {
			defer close(dirtyDone)
			timer := time.NewTimer(10 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-dirtyCtx.Done():
				return
			case <-timer.C:
			}
			dirtyFiles = ignore.GitDirtyFilesContext(dirtyCtx, root)
		}(primaryRoot)
	}

	candCh := make(chan []fileCandidate, 128)
	var scanned atomic.Int64
	var walkErr error
	var walkWarnings []string
	var walkRoot string

	witnesses, canJump := buildJumpWitnesses(queries)

	// Start scanner workers IMMEDIATELY while directory walk streams batched candidates
	workers := min(runtime.NumCPU(), 16)
	collectFallback := !opts.NoFallback && !opts.InvertMatch && len(opts.Patterns) == 1
	workerCands := make([][]fileCandidate, workers)
	perWorkerCap := 25000/max(1, workers) + 1

	type scanOut struct {
		fr       FileResult
		rawBytes int
	}
	outCh := make(chan scanOut, 256)
	maxBytes := int64(4 * 1024 * 1024)
	if opts.IncludeNoise || opts.IncludeHidden || len(opts.ExtFilter) > 0 || len(opts.Globs) > 0 {
		maxBytes = 32 * 1024 * 1024
	}

	needLines := opts.Mode == ModeScope || opts.ContextLines > 0 || opts.BeforeLines > 0 || opts.AfterLines > 0
	eagerSyms := needLines || opts.Mode == ModeJSON || opts.SymbolsOnly

	var scanWG sync.WaitGroup
	for w := 0; w < workers; w++ {
		scanWG.Add(1)
		workerIdx := w
		go func() {
			defer scanWG.Done()
			bp := getReadBuf()
			buf := *bp
			defer func() {
				*bp = buf
				putReadBuf(bp)
			}()
			var localCands []fileCandidate
			for batch := range candCh {
				if collectFallback && len(localCands) < perWorkerCap {
					rem := perWorkerCap - len(localCands)
					if len(batch) <= rem {
						localCands = append(localCands, batch...)
					} else {
						localCands = append(localCands, batch[:rem]...)
					}
				}
				for _, fc := range batch {
					var data []byte
					var ok bool
					fileMaxBytes := maxBytes
					if fc.explicit && fileMaxBytes < 32*1024*1024 {
						fileMaxBytes = 32 * 1024 * 1024
					}
					data, buf, ok = readFileBounded(fc.absPath, fileMaxBytes, buf, fc.regular)
					if !ok || len(data) == 0 {
						continue
					}
					if !opts.InvertMatch && !fastPrefilter(data, queries) {
						continue
					}

					var matches []Match
					rawBytes := 0
					var lines []string
					if opts.InvertMatch {
						lines = strings.Split(string(data), "\n")
						scanLines := lines
						if len(scanLines) > 0 && scanLines[len(scanLines)-1] == "" && data[len(data)-1] == '\n' {
							scanLines = scanLines[:len(scanLines)-1]
						}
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
						matches, rawBytes = scanMatchingLinesBytes(data, fc.relPath, queries, witnesses, canJump)
					}
					if len(matches) == 0 {
						continue
					}

					var syms []lang.Symbol
					var filtered []Match
					enrichNow := eagerSyms || !fc.regular
					if enrichNow {
						needSyms := lang.HasSymbols(fc.relPath)
						if (needLines || needSyms) && lines == nil {
							lines = strings.Split(string(data), "\n")
						}
						if needSyms {
							syms = lang.ExtractSymbols(fc.relPath, lines)
						}
						for i := range matches {
							m := &matches[i]
							if len(syms) > 0 {
								if def := lang.IsDefinitionLine(syms, m.LineNum); def != nil {
									m.IsDef = true
									m.Enclosing = def
								} else if enc := lang.EnclosingSymbol(syms, m.LineNum); enc != nil {
									m.Enclosing = enc
								}
							}
							if !opts.SymbolsOnly || m.IsDef {
								filtered = append(filtered, *m)
							}
						}
					} else {
						if lang.HasSymbols(fc.relPath) {
							for i := range matches {
								matches[i].IsDef = lang.IsQuickDefLine(fc.relPath, matches[i].Text)
							}
						}
						filtered = matches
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
						enriched:  enrichNow,
						explicit:  fc.explicit,
					}
					if needLines {
						fr.Lines = lines
					}
					outCh <- scanOut{fr: fr, rawBytes: rawBytes}
				}
			}
			if collectFallback && len(localCands) > 0 {
				workerCands[workerIdx] = localCands
			}
		}()
	}

	go func() {
		walkRoot, walkWarnings, walkErr = walkParallel(opts.Paths, opts, candCh, &scanned)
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
		dirtyCancel()
		return nil, walkErr
	}

	if !dirtyCached {
		scanElapsed := time.Since(start)
		needDirty := (len(files) > 1 || (len(files) == 0 && collectFallback)) && scanElapsed >= 10*time.Millisecond
		if !needDirty {
			dirtyCancel()
			ignore.TriggerAsyncDirtyRefresh(primaryRoot)
		} else {
			grace := min(scanElapsed/4, 15*time.Millisecond)
			select {
			case <-dirtyDone:
				dirtyMap = dirtyFiles
			case <-time.After(grace):
				dirtyCancel()
				select {
				case <-dirtyDone:
					dirtyMap = dirtyFiles
				default:
					ignore.TriggerAsyncDirtyRefresh(primaryRoot)
				}
			}
		}
	}

	for i := range files {
		files[i].Dirty = dirtyMap != nil && dirtyMap[files[i].RelPath]
		files[i].Score = scoreFile(files[i].RelPath, files[i].Dirty, files[i].Matches, opts.IncludeTests)
	}
	sortFileResults(files)

	if !eagerSyms && len(files) > 0 {
		enrichLimit := max(96, opts.BudgetTokens/10)
		if opts.Mode == ModeFiles {
			enrichLimit = max(128, opts.BudgetTokens/8)
		}
		if enrichLimit > len(files) {
			enrichLimit = len(files)
		}
		enrichTopFileSymbols(files, maxBytes, enrichLimit, opts.IncludeTests)
	}

	if walkRoot != "" {
		primaryRoot = walkRoot
	}
	if opts.MaxMatches > 0 && totalHits > opts.MaxMatches {
		rem := opts.MaxMatches
		capped := make([]FileResult, 0, len(files))
		for _, f := range files {
			if rem <= 0 {
				break
			}
			if len(f.Matches) > rem {
				f.Matches = f.Matches[:rem]
				f.TotalHits = rem
			}
			rem -= len(f.Matches)
			capped = append(capped, f)
		}
		files = capped
		totalHits = opts.MaxMatches
	}

	res := &Result{
		Patterns:     opts.Patterns,
		Root:         primaryRoot,
		FilesScanned: int(scanned.Load()),
		FilesMatched: len(files),
		TotalMatches: totalHits,
		RawGrepBytes: totalRaw,
		Files:        files,
		Warnings:     walkWarnings,
	}

	if len(files) == 0 && collectFallback {
		var allCandidates []fileCandidate
		for _, wc := range workerCands {
			for _, fc := range wc {
				if fc.regular {
					allCandidates = append(allCandidates, fc)
				}
			}
		}
		if len(allCandidates) > 0 {
			res.Fallback = runZeroHitFallback(opts.Patterns[0], allCandidates, dirtyMap, opts)
		}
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
				cq.requiredCI = makeFoldNeedles(reqs)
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
					data, buf, ok = readFileBounded(fc.absPath, 2*1024*1024, buf, fc.regular)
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
				data, buf, ok = readFileBounded(fc.absPath, 192*1024, buf, fc.regular)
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

	dirtyMap, dirtyCached := ignore.GitDirtyFilesCachedOnly(absRoot)
	var dirty map[string]bool
	dirtyCtx, dirtyCancel := context.WithCancel(context.Background())
	defer dirtyCancel()
	var dirtyDone chan struct{}
	if !dirtyCached {
		dirtyDone = make(chan struct{})
		go func(root string) {
			defer close(dirtyDone)
			if opts.MaxDepth > 0 && opts.MaxDepth <= 3 {
				timer := time.NewTimer(10 * time.Millisecond)
				defer timer.Stop()
				select {
				case <-dirtyCtx.Done():
					return
				case <-timer.C:
				}
			}
			dirty = ignore.GitDirtyFilesContext(dirtyCtx, root)
		}(absRoot)
	}

	candCh := make(chan []fileCandidate, 128)
	var scanned atomic.Int64
	out := make(chan RepoMapEntry, 256)

	workers := min(runtime.NumCPU(), 14)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bp := getReadBuf()
			buf := *bp
			defer func() {
				*bp = buf
				putReadBuf(bp)
			}()
			for batch := range candCh {
				for _, fc := range batch {
					var data []byte
					var ok bool
					data, buf, ok = readFileBounded(fc.absPath, 2*1024*1024, buf, fc.regular)
					if !ok {
						continue
					}
					spec := lang.Detect(fc.relPath)
					var top []string
					var lineCount int
					if lang.HasSymbols(fc.relPath) {
						top, lineCount = lang.ExtractTopSymbolNames(fc.relPath, data, 6)
					} else {
						lineCount = bytes.Count(data, []byte{'\n'}) + 1
					}
					out <- RepoMapEntry{
						RelPath: fc.relPath,
						Lang:    spec.Name,
						Lines:   lineCount,
						TopSyms: top,
					}
				}
			}
		}()
	}

	var walkErr error
	go func() {
		_, _, walkErr = walkParallel([]string{root}, opts, candCh, &scanned)
		close(candCh)
		wg.Wait()
		close(out)
	}()

	var entries []RepoMapEntry
	for e := range out {
		entries = append(entries, e)
	}
	if walkErr != nil {
		dirtyCancel()
		return nil, 0, walkErr
	}
	if !dirtyCached {
		scanElapsed := time.Since(start)
		grace := 50 * time.Millisecond
		if opts.MaxDepth > 0 && opts.MaxDepth <= 3 {
			grace = min(scanElapsed/2, 10*time.Millisecond)
		}
		select {
		case <-dirtyDone:
		case <-time.After(grace):
			dirtyCancel()
		}
		select {
		case <-dirtyDone:
			dirtyMap = dirty
		default:
			ignore.TriggerAsyncDirtyRefresh(absRoot)
		}
	}
	for i := range entries {
		entries[i].Dirty = dirtyMap != nil && dirtyMap[entries[i].RelPath]
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Dirty != entries[j].Dirty {
			return entries[i].Dirty
		}
		return entries[i].RelPath < entries[j].RelPath
	})
	return entries, float64(time.Since(start).Microseconds()) / 1000.0, nil
}
