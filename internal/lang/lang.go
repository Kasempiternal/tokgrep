package lang

import (
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

type Style int

const (
	StyleBrace Style = iota
	StyleIndent
	StyleMarkdown
	StyleGeneric
)

type Symbol struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Signature string `json:"signature"`
	StartLine int    `json:"start_line"` // 1-based
	EndLine   int    `json:"end_line"`   // 1-based inclusive
	Depth     int    `json:"depth"`
}

type LangSpec struct {
	Name  string
	Style Style
}

func Detect(path string) LangSpec {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".go":
		return LangSpec{"go", StyleBrace}
	case ".swift":
		return LangSpec{"swift", StyleBrace}
	case ".ts", ".tsx", ".mts", ".cts":
		return LangSpec{"ts", StyleBrace}
	case ".js", ".jsx", ".mjs", ".cjs":
		return LangSpec{"js", StyleBrace}
	case ".rs":
		return LangSpec{"rust", StyleBrace}
	case ".c", ".h", ".cc", ".cpp", ".cxx", ".hpp", ".m", ".mm":
		return LangSpec{"c", StyleBrace}
	case ".java", ".kt", ".kts", ".cs", ".scala", ".dart":
		return LangSpec{"jvm", StyleBrace}
	case ".py", ".pyi":
		return LangSpec{"python", StyleIndent}
	case ".rb":
		return LangSpec{"ruby", StyleIndent}
	case ".yaml", ".yml":
		return LangSpec{"yaml", StyleIndent}
	case ".md", ".mdx", ".markdown":
		return LangSpec{"markdown", StyleMarkdown}
	case ".sh", ".bash", ".zsh":
		return LangSpec{"shell", StyleBrace}
	case ".sql":
		return LangSpec{"sql", StyleGeneric}
	case ".toml", ".json", ".jsonc":
		return LangSpec{"config", StyleGeneric}
	default:
		base := strings.ToLower(filepath.Base(path))
		if base == "makefile" || base == "dockerfile" {
			return LangSpec{base, StyleGeneric}
		}
		return LangSpec{"text", StyleGeneric}
	}
}

type symPattern struct {
	kind string
	re   *regexp.Regexp
}

var (
	reGo = []symPattern{
		{"func", regexp.MustCompile(`^func\s+(?:\([^)]+\)\s+)?([A-Za-z_]\w*)`)},
		{"type", regexp.MustCompile(`^type\s+([A-Za-z_]\w*)\s+(?:struct|interface|func|\w)`)},
		{"const", regexp.MustCompile(`^(?:const|var)\s+([A-Za-z_]\w*)\b`)},
	}
	reSwift = []symPattern{
		{"class", regexp.MustCompile(`^\s*(?:public|private|internal|fileprivate|open|final|actor|@MainActor|\s)*(?:class|struct|enum|protocol|actor|extension)\s+([A-Za-z_]\w*)`)},
		{"func", regexp.MustCompile(`^\s*(?:public|private|internal|fileprivate|open|static|class|override|mutating|nonmutating|@objc|@MainActor|\s)*func\s+([A-Za-z_]\w*)`)},
		{"init", regexp.MustCompile(`^\s*(?:public|private|internal|fileprivate|open|convenience|required|override|\s)*(init\??)\s*\(`)},
	}
	reTS = []symPattern{
		{"class", regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:abstract\s+)?(?:class|interface|type|enum)\s+([A-Za-z_$][\w$]*)`)},
		{"func", regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:async\s+)?function\*?\s+([A-Za-z_$][\w$]*)`)},
		{"const", regexp.MustCompile(`^\s*(?:export\s+)?const\s+([A-Za-z_$][\w$]*)\s*(?::[^=]+)?=\s*(?:async\s*)?(?:\([^)]*\)|[A-Za-z_$][\w$]*)\s*=>`)},
		{"method", regexp.MustCompile(`^\s{2,4}(?:public|private|protected|static|readonly|async|\s)*([A-Za-z_$][\w$]*)\s*\([^)]*\)\s*(?::[^{]+)?\{`)},
	}
	reRust = []symPattern{
		{"type", regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:struct|enum|trait|type|mod)\s+([A-Za-z_]\w*)`)},
		{"impl", regexp.MustCompile(`^\s*impl(?:<[^>]+>)?\s+([A-Za-z_][\w:<>,\s]*)`)},
		{"func", regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(?:unsafe\s+)?fn\s+([A-Za-z_]\w*)`)},
	}
	rePython = []symPattern{
		{"class", regexp.MustCompile(`^\s*class\s+([A-Za-z_]\w*)`)},
		{"func", regexp.MustCompile(`^\s*(?:async\s+)?def\s+([A-Za-z_]\w*)`)},
	}
	reC = []symPattern{
		{"type", regexp.MustCompile(`^\s*(?:typedef\s+)?(?:struct|class|enum|union|namespace)\s+([A-Za-z_]\w*)`)},
		{"func", regexp.MustCompile(`^(?:static\s+|inline\s+|extern\s+|virtual\s+|const\s+)*[A-Za-z_][\w:*&<>\s]+\s+([A-Za-z_]\w*)\s*\([^;]*$`)},
	}
	reJVM = []symPattern{
		{"class", regexp.MustCompile(`^\s*(?:public|private|protected|internal|sealed|data|abstract|final|open|\s)*(?:class|interface|enum|object|record)\s+([A-Za-z_]\w*)`)},
		{"func", regexp.MustCompile(`^\s*(?:public|private|protected|internal|static|override|suspend|final|async|\s)*(?:fun\s+|[A-Za-z_][\w<>?\[\],\s]+\s+)([A-Za-z_]\w*)\s*\(`)},
	}
	reShell = []symPattern{
		{"func", regexp.MustCompile(`^\s*(?:function\s+)?([A-Za-z_][\w-]*)\s*\(\s*\)\s*\{?`)},
	}
	reMarkdown = []symPattern{
		{"h", regexp.MustCompile(`^(#{1,6})\s+(.+?)\s*#*$`)},
	}
	reYAML = []symPattern{
		{"key", regexp.MustCompile(`^([A-Za-z_][\w.-]*)\s*:`)},
	}
)

var tsMethodBlacklist = map[string]bool{
	"if": true, "for": true, "while": true, "switch": true, "catch": true, "return": true, "else": true,
}

func patternsFor(langName string) []symPattern {
	switch langName {
	case "go":
		return reGo
	case "swift":
		return reSwift
	case "ts", "js":
		return reTS
	case "rust":
		return reRust
	case "python", "ruby":
		return rePython
	case "c":
		return reC
	case "jvm":
		return reJVM
	case "shell":
		return reShell
	case "markdown":
		return reMarkdown
	case "yaml":
		return reYAML
	default:
		return nil
	}
}

func leadingIndent(line string) int {
	n := 0
	for i := 0; i < len(line); i++ {
		if line[i] == ' ' {
			n++
		} else if line[i] == '\t' {
			n += 4
		} else {
			break
		}
	}
	return n
}

func cleanSignature(line string) string {
	s := strings.TrimSpace(line)
	if len(s) > 110 {
		cut := 107
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + "..."
	}
	return strings.ToValidUTF8(s, "")
}

// HasSymbols reports whether the language detector has symbol patterns for path.
func HasSymbols(path string) bool {
	return len(patternsFor(Detect(path).Name)) > 0
}

// ExtractSymbols parses structural definitions and computes exact StartLine..EndLine ranges.
func ExtractSymbols(path string, lines []string) []Symbol {
	spec := Detect(path)
	pats := patternsFor(spec.Name)
	if len(pats) == 0 {
		return nil
	}

	var syms []Symbol
	inBlockComment := false
	inFence := false

	for i, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if spec.Style == StyleMarkdown {
			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				inFence = !inFence
				continue
			}
			if inFence {
				continue
			}
			if m := reMarkdown[0].re.FindStringSubmatch(raw); m != nil {
				depth := len(m[1])
				syms = append(syms, Symbol{
					Kind:      "h" + string(rune('0'+depth)),
					Name:      strings.TrimSpace(m[2]),
					Signature: cleanSignature(raw),
					StartLine: i + 1,
					EndLine:   len(lines),
					Depth:     depth,
				})
			}
			continue
		}

		// Lightweight comment skip for brace languages
		if spec.Style == StyleBrace {
			if inBlockComment {
				if strings.Contains(trimmed, "*/") {
					inBlockComment = false
				}
				continue
			}
			if strings.HasPrefix(trimmed, "/*") {
				if !strings.Contains(trimmed, "*/") {
					inBlockComment = true
				}
				continue
			}
			if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") {
				continue
			}
		} else if spec.Style == StyleIndent {
			if strings.HasPrefix(trimmed, "#") {
				continue
			}
		}

		for _, sp := range pats {
			if m := sp.re.FindStringSubmatch(raw); m != nil {
				name := strings.TrimSpace(m[1])
				if spec.Name == "ts" || spec.Name == "js" || spec.Name == "jvm" || spec.Name == "c" {
					if tsMethodBlacklist[name] {
						continue
					}
				}
				syms = append(syms, Symbol{
					Kind:      sp.kind,
					Name:      name,
					Signature: cleanSignature(raw),
					StartLine: i + 1,
					EndLine:   i + 1,
					Depth:     leadingIndent(raw),
				})
				break
			}
		}
	}

	if len(syms) == 0 {
		return nil
	}

	// Compute EndLine based on language block style
	switch spec.Style {
	case StyleMarkdown:
		for i := range syms {
			end := len(lines)
			for j := i + 1; j < len(syms); j++ {
				if syms[j].Depth <= syms[i].Depth {
					end = syms[j].StartLine - 1
					break
				}
			}
			for end > syms[i].StartLine && strings.TrimSpace(lines[end-1]) == "" {
				end--
			}
			syms[i].EndLine = end
		}
	case StyleIndent:
		for i := range syms {
			syms[i].EndLine = findIndentEnd(lines, syms[i].StartLine-1, syms[i].Depth, spec.Name)
		}
	case StyleBrace:
		for i := range syms {
			syms[i].EndLine = findBraceEnd(lines, syms[i].StartLine-1)
		}
	}
	return syms
}

func findIndentEnd(lines []string, startIdx, baseIndent int, langName string) int {
	end := startIdx + 1
	i := startIdx + 1
	// Advance past multi-line Python headers (e.g. def foo(\n  a: int,\n) -> None:)
	// only when the opening line actually leaves brackets open or uses trailing \.
	if langName == "python" {
		parenDepth, endsColon, tripleQ, lineCont := scanPythonHeaderLine(lines[startIdx], "")
		if !endsColon && (parenDepth > 0 || tripleQ != "" || lineCont) {
			headerLimit := min(len(lines), startIdx+30)
			for i < headerLimit {
				d, ec, nextTQ, nextCont := scanPythonHeaderLine(lines[i], tripleQ)
				parenDepth += d
				tripleQ = nextTQ
				end = i + 1
				i++
				if tripleQ == "" && parenDepth <= 0 && (ec || !nextCont) {
					break
				}
			}
		}
	}
	for ; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		ind := leadingIndent(lines[i])
		if ind <= baseIndent {
			break
		}
		end = i + 1
	}
	return end
}

func scanPythonHeaderLine(s, tripleQ string) (delta int, endsColon bool, nextTriple string, lineCont bool) {
	inStr := byte(0)
	escaped := false
	lastCode := byte(0)
	n := len(s)
	for i := 0; i < n; i++ {
		if tripleQ != "" {
			if strings.HasPrefix(s[i:], tripleQ) {
				tripleQ = ""
				i += 2
			}
			continue
		}
		ch := s[i]
		if inStr != 0 {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == inStr {
				inStr = 0
			}
			continue
		}
		if strings.HasPrefix(s[i:], `"""`) {
			tripleQ = `"""`
			lastCode = '"'
			i += 2
			continue
		}
		if strings.HasPrefix(s[i:], `'''`) {
			tripleQ = `'''`
			lastCode = '\''
			i += 2
			continue
		}
		if ch == '#' {
			break
		}
		switch ch {
		case '"', '\'':
			inStr = ch
			lastCode = ch
		case '(', '[', '{':
			delta++
			lastCode = ch
		case ')', ']', '}':
			delta--
			lastCode = ch
		case ' ', '\t', '\r':
		default:
			lastCode = ch
		}
	}
	return delta, tripleQ == "" && lastCode == ':', tripleQ, tripleQ == "" && lastCode == '\\'
}

func findBraceEnd(lines []string, startIdx int) int {
	depth := 0
	opened := false
	maxScan := startIdx + 400
	if maxScan > len(lines) {
		maxScan = len(lines)
	}
	for i := startIdx; i < maxScan; i++ {
		ln := lines[i]
		inStr := byte(0)
		escaped := false
		for j := 0; j < len(ln); j++ {
			ch := ln[j]
			if inStr != 0 {
				if escaped {
					escaped = false
					continue
				}
				if ch == '\\' {
					escaped = true
					continue
				}
				if ch == inStr {
					inStr = 0
				}
				continue
			}
			if ch == '/' && j+1 < len(ln) && ln[j+1] == '/' {
				break
			}
			if ch == '"' || ch == '\'' || ch == '`' {
				inStr = ch
				continue
			}
			if ch == '{' {
				depth++
				opened = true
			} else if ch == '}' {
				depth--
				if opened && depth <= 0 {
					return i + 1
				}
			}
		}
		// One-liner declaration without braces (e.g. type alias, interface method, const)
		if !opened && i > startIdx+4 {
			return startIdx + 1
		}
		if !opened && i == startIdx && strings.HasSuffix(strings.TrimSpace(ln), ";") {
			return startIdx + 1
		}
	}
	if opened {
		return maxScan
	}
	return startIdx + 1
}

// EnclosingSymbol finds the innermost symbol containing lineNum (1-based).
func EnclosingSymbol(syms []Symbol, lineNum int) *Symbol {
	var best *Symbol
	for i := range syms {
		s := &syms[i]
		if lineNum >= s.StartLine && lineNum <= s.EndLine {
			if best == nil || (s.EndLine-s.StartLine) <= (best.EndLine-best.StartLine) {
				best = s
			}
		}
	}
	return best
}

// IsDefinitionLine returns true if lineNum is the start line of a symbol definition.
func IsDefinitionLine(syms []Symbol, lineNum int) *Symbol {
	for i := range syms {
		if syms[i].StartLine == lineNum {
			return &syms[i]
		}
	}
	return nil
}
