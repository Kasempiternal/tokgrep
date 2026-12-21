package budget

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/kasempiternal/tokgrep/internal/engine"
	"github.com/kasempiternal/tokgrep/internal/lang"
)

func EstimateTokens(s string) int {
	if len(s) == 0 {
		return 0
	}
	return (len(s) + 3) / 4
}

// SnippetWindow truncates long lines (>maxLen) centered around the match on valid UTF-8 rune boundaries.
func SnippetWindow(line string, col, matchEnd, maxLen int) string {
	trimmed := strings.TrimRight(line, "\r\n")
	origLen := len(trimmed)
	if maxLen <= 0 || origLen <= maxLen {
		return strings.ToValidUTF8(trimmed, "")
	}
	if col < 0 {
		col = 0
	}
	if matchEnd <= col {
		matchEnd = min(origLen, col+10)
	}
	half := (maxLen - (matchEnd - col)) / 2
	if half < 20 {
		half = 20
	}
	start := col - half
	if start < 0 {
		start = 0
	}
	end := start + maxLen
	if end > origLen {
		end = origLen
		start = max(0, end-maxLen)
	}
	// Snap byte offsets to valid UTF-8 rune boundaries
	for start > 0 && start < origLen && !utf8.RuneStart(trimmed[start]) {
		start--
	}
	for end > start && end < origLen && !utf8.RuneStart(trimmed[end]) {
		end--
	}
	var b strings.Builder
	if start > 0 {
		b.WriteString("…")
	}
	b.WriteString(strings.ToValidUTF8(trimmed[start:end], ""))
	if end < origLen {
		b.WriteString("…")
	}
	fmt.Fprintf(&b, " [len=%d]", origLen)
	return b.String()
}

func FormatResult(res *engine.Result, opts engine.Options) string {
	if opts.Mode == engine.ModeJSON {
		b, _ := json.MarshalIndent(res, "", "  ")
		return string(b) + "\n"
	}
	budgetTok := opts.BudgetTokens
	if budgetTok <= 0 {
		budgetTok = 1200
	}
	maxLine := opts.MaxLineLen
	if maxLine <= 0 {
		maxLine = 180
	}

	beforeCtx := max(opts.BeforeLines, opts.ContextLines)
	afterCtx := max(opts.AfterLines, opts.ContextLines)
	isCompact := opts.Mode == "" || opts.Mode == engine.ModeCompact
	if isCompact && res.FilesMatched > 0 && res.TotalMatches <= 8 && res.RawGrepBytes > 0 && res.RawGrepBytes < 1024 && beforeCtx == 0 && afterCtx == 0 && opts.MaxPerFile == 0 {
		return formatLeanMicro(res, maxLine)
	}

	var b strings.Builder

	// Header: compact 1-line summary
	patStr := strings.Join(res.Patterns, " | ")
	if len(patStr) > 80 {
		patStr = patStr[:77] + "..."
	}
	fmt.Fprintf(&b, "# tokgrep %q (%d hits in %d/%d files, %.1fms)\n",
		patStr, res.TotalMatches, res.FilesMatched, res.FilesScanned, res.ElapsedMs)

	if res.FilesMatched == 0 {
		if res.Fallback != nil {
			fmt.Fprintf(&b, "[fallback:%s] %s\n", res.Fallback.Stage, res.Fallback.Message)
			if len(res.Fallback.Paths) > 0 {
				for _, p := range res.Fallback.Paths {
					fmt.Fprintf(&b, "  %s\n", p)
				}
			}
			for _, f := range res.Fallback.Files {
				fmt.Fprintf(&b, "\n%s (%d hits)\n", f.RelPath, f.TotalHits)
				limit := min(3, len(f.Matches))
				for i := 0; i < limit; i++ {
					m := f.Matches[i]
					fmt.Fprintf(&b, "  L%d: %s\n", m.LineNum, SnippetWindow(m.Text, m.Col, m.MatchEnd, maxLine))
				}
			}
		} else {
			b.WriteString("No matches found.\n")
		}
		return b.String()
	}

	if opts.Mode == engine.ModeFiles || opts.Mode == engine.ModeCount {
		return formatFilesMode(&b, res, budgetTok, opts.Mode == engine.ModeCount)
	}
	if opts.Mode == engine.ModeScope {
		return formatScopeMode(&b, res, budgetTok, maxLine, opts.MaxScopeLines)
	}

	return formatCompactMode(&b, res, budgetTok, maxLine, opts.MaxPerFile, beforeCtx, afterCtx)
}

func containsWordASCII(haystack, needle string) bool {
	if needle == "" || len(haystack) < len(needle) {
		return false
	}
	isWord := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
	}
	for off := 0; off+len(needle) <= len(haystack); {
		idx := strings.Index(haystack[off:], needle)
		if idx < 0 {
			return false
		}
		pos := off + idx
		end := pos + len(needle)
		leftOK := pos == 0 || !isWord(haystack[pos-1])
		rightOK := end == len(haystack) || !isWord(haystack[end])
		if leftOK && rightOK {
			return true
		}
		off = pos + 1
	}
	return false
}

func compactEncTag(m engine.Match, snip, lastEnc string) (string, string) {
	if m.Enclosing == nil || m.IsDef {
		return "", ""
	}
	name := m.Enclosing.Name
	if name == "" {
		return "", lastEnc
	}
	if name == lastEnc {
		return "", lastEnc
	}
	if containsWordASCII(snip, name) {
		return "", ""
	}
	return " [" + name + "]", name
}

func formatLeanMicro(res *engine.Result, maxLine int) string {
	var b strings.Builder
	for _, f := range res.Files {
		ordered := make([]engine.Match, len(f.Matches))
		copy(ordered, f.Matches)
		sort.SliceStable(ordered, func(i, j int) bool {
			if ordered[i].IsDef != ordered[j].IsDef {
				return ordered[i].IsDef
			}
			return ordered[i].LineNum < ordered[j].LineNum
		})
		dirtyMark := ""
		if f.Dirty {
			dirtyMark = "*"
		}
		if len(ordered) == 1 {
			m := ordered[0]
			lead := leadingSpaces(m.Text)
			snip := SnippetWindow(strings.TrimSpace(m.Text), max(0, m.Col-lead), max(0, m.MatchEnd-lead), maxLine)
			encTag, _ := compactEncTag(m, snip, "")
			fmt.Fprintf(&b, "%s%s:%s%s: %s\n", f.RelPath, dirtyMark, formatHitLineTag(m), encTag, snip)
			continue
		}
		fmt.Fprintf(&b, "%s%s:\n", f.RelPath, dirtyMark)
		lastEnc := ""
		for _, m := range ordered {
			lead := leadingSpaces(m.Text)
			snip := SnippetWindow(strings.TrimSpace(m.Text), max(0, m.Col-lead), max(0, m.MatchEnd-lead), maxLine)
			var encTag string
			encTag, lastEnc = compactEncTag(m, snip, lastEnc)
			fmt.Fprintf(&b, "  %s%s: %s\n", formatHitLineTag(m), encTag, snip)
		}
	}
	return b.String()
}

func formatFilesMode(b *strings.Builder, res *engine.Result, budgetTok int, countOnly bool) string {
	omittedFiles := 0
	omittedHits := 0
	for _, f := range res.Files {
		var line string
		if countOnly {
			line = fmt.Sprintf("%4d  %s\n", f.TotalHits, f.RelPath)
		} else {
			tag := ""
			if f.Dirty {
				tag = " [dirty]"
			}
			var syms []string
			seen := make(map[string]bool)
			for _, m := range f.Matches {
				if m.Enclosing != nil && !seen[m.Enclosing.Name] {
					seen[m.Enclosing.Name] = true
					s := m.Enclosing.Name
					if m.IsDef {
						s = "★" + s
					}
					syms = append(syms, s)
					if len(syms) >= 4 {
						break
					}
				}
			}
			symPart := ""
			if len(syms) > 0 {
				symPart = "  {" + strings.Join(syms, ", ") + "}"
			}
			line = fmt.Sprintf("%4d  %s%s%s\n", f.TotalHits, f.RelPath, tag, symPart)
		}
		if EstimateTokens(b.String())+EstimateTokens(line) > budgetTok-40 {
			omittedFiles++
			omittedHits += f.TotalHits
			continue
		}
		b.WriteString(line)
	}
	if omittedFiles > 0 {
		fmt.Fprintf(b, "... +%d more files (%d hits) | raise --budget or narrow path/glob\n", omittedFiles, omittedHits)
	}
	return b.String()
}

func formatCompactMode(b *strings.Builder, res *engine.Result, budgetTok, maxLine, maxPerFile, beforeCtx, afterCtx int) string {
	if maxPerFile <= 0 {
		switch {
		case len(res.Files) <= 3:
			maxPerFile = 25
		case len(res.Files) <= 10:
			maxPerFile = 8
		case len(res.Files) <= 25:
			maxPerFile = 4
		default:
			maxPerFile = 3
		}
	}

	softLimit := budgetTok - 80
	if softLimit < 200 {
		softLimit = budgetTok
	}
	hardTok := budgetTok - 40
	if hardTok < 160 {
		hardTok = budgetTok
	}

	shownFiles := 0
	truncatedInFirst := false
	var overflow []engine.FileResult
	overflowHits := 0

	for _, f := range res.Files {
		if truncatedInFirst {
			overflow = append(overflow, f)
			overflowHits += f.TotalHits
			continue
		}
		var chunk strings.Builder
		dirtyTag := ""
		if f.Dirty {
			dirtyTag = " [dirty]"
		}

		ordered := make([]engine.Match, len(f.Matches))
		copy(ordered, f.Matches)
		if beforeCtx > 0 || afterCtx > 0 {
			sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].LineNum < ordered[j].LineNum })
		} else {
			sort.SliceStable(ordered, func(i, j int) bool {
				if ordered[i].IsDef != ordered[j].IsDef {
					return ordered[i].IsDef
				}
				return ordered[i].LineNum < ordered[j].LineNum
			})
		}

		if beforeCtx == 0 && afterCtx == 0 && len(ordered) == 1 && f.TotalHits == 1 {
			m := ordered[0]
			lead := leadingSpaces(m.Text)
			snip := SnippetWindow(strings.TrimSpace(m.Text), max(0, m.Col-lead), max(0, m.MatchEnd-lead), maxLine)
			encTag, _ := compactEncTag(m, snip, "")
			dirtyMark := ""
			if f.Dirty {
				dirtyMark = "*"
			}
			fmt.Fprintf(&chunk, "%s%s:%s%s: %s\n", f.RelPath, dirtyMark, formatHitLineTag(m), encTag, snip)
		} else {
			fmt.Fprintf(&chunk, "\n%s (%d)%s\n", f.RelPath, f.TotalHits, dirtyTag)

			limit := min(maxPerFile, len(ordered))
			linesEmitted := 0
			truncatedLines := 0
			if (beforeCtx > 0 || afterCtx > 0) && len(f.Lines) > 0 {
				hitMap := make(map[int]engine.Match, limit)
				printed := make(map[int]bool)
				for i := 0; i < limit; i++ {
					m := ordered[i]
					hitMap[m.LineNum] = m
					lo := max(1, m.LineNum-beforeCtx)
					hi := min(len(f.Lines), m.LineNum+afterCtx)
					for ln := lo; ln <= hi; ln++ {
						printed[ln] = true
					}
				}
				var lns []int
				for ln := range printed {
					lns = append(lns, ln)
				}
				sort.Ints(lns)
				prev := 0
				lastEnc := ""
				for li, ln := range lns {
					if linesEmitted > 0 && EstimateTokens(b.String())+EstimateTokens(chunk.String()) >= hardTok {
						truncatedLines = len(lns) - li
						break
					}
					if prev > 0 && ln > prev+1 {
						chunk.WriteString("  --\n")
					}
					if m, ok := hitMap[ln]; ok {
						snip := SnippetWindow(f.Lines[ln-1], m.Col, m.MatchEnd, maxLine)
						var encTag string
						encTag, lastEnc = compactEncTag(m, snip, lastEnc)
						fmt.Fprintf(&chunk, "> %s%s: %s\n", formatHitLineTag(m), encTag, snip)
					} else {
						fmt.Fprintf(&chunk, "  L%d: %s\n", ln, SnippetWindow(f.Lines[ln-1], 0, 0, maxLine))
					}
					prev = ln
					linesEmitted++
				}
			} else {
				lastEnc := ""
				for i := 0; i < limit; i++ {
					if linesEmitted > 0 && EstimateTokens(b.String())+EstimateTokens(chunk.String()) >= hardTok {
						truncatedLines = limit - i
						break
					}
					m := ordered[i]
					lead := leadingSpaces(m.Text)
					snip := SnippetWindow(strings.TrimSpace(m.Text), max(0, m.Col-lead), max(0, m.MatchEnd-lead), maxLine)
					var encTag string
					encTag, lastEnc = compactEncTag(m, snip, lastEnc)
					fmt.Fprintf(&chunk, "  %s%s: %s\n", formatHitLineTag(m), encTag, snip)
					linesEmitted++
				}
			}
			if truncatedLines > 0 {
				fmt.Fprintf(&chunk, "  ... +%d more lines truncated [budget=%dtok]\n", truncatedLines, budgetTok)
				if shownFiles == 0 {
					truncatedInFirst = true
				}
			} else if len(ordered) > limit {
				fmt.Fprintf(&chunk, "  ... +%d more in file\n", len(ordered)-limit)
			}
		}

		if shownFiles > 0 && EstimateTokens(b.String())+EstimateTokens(chunk.String()) > softLimit {
			overflow = append(overflow, f)
			overflowHits += f.TotalHits
			continue
		}
		b.WriteString(chunk.String())
		shownFiles++
	}

	if len(overflow) > 0 {
		fmt.Fprintf(b, "\n--- overflow: +%d files (%d hits) not expanded [budget=%dtok] ---\n", len(overflow), overflowHits, budgetTok)
		var brief []string
		for i, f := range overflow {
			if i >= 12 {
				brief = append(brief, fmt.Sprintf("+%d more", len(overflow)-i))
				break
			}
			brief = append(brief, fmt.Sprintf("%s(%d)", f.RelPath, f.TotalHits))
		}
		fmt.Fprintf(b, "  %s\n", strings.Join(brief, ", "))
		b.WriteString("  tip: refine path/-g or raise --budget (or use -s for full enclosing scopes)\n")
	}

	return b.String()
}

type scopeBlock struct {
	startLine int
	endLine   int
	label     string
	hitLines  map[int][2]int // lineNum -> [col, matchEnd]
}

func formatScopeMode(b *strings.Builder, res *engine.Result, budgetTok, maxLine, maxScopeLines int) string {
	if maxScopeLines <= 0 {
		maxScopeLines = 55
	}
	softLimit := budgetTok - 80
	if softLimit < 300 {
		softLimit = budgetTok
	}
	hardTok := budgetTok - 40
	if hardTok < 160 {
		hardTok = budgetTok
	}

	shownBlocks := 0
	truncatedInFirst := false
	var overflow []engine.FileResult
	overflowHits := 0

	for _, f := range res.Files {
		if len(f.Lines) == 0 {
			continue
		}
		if truncatedInFirst {
			overflow = append(overflow, f)
			overflowHits += f.TotalHits
			continue
		}
		// Deduplicate and merge matches falling into the same enclosing symbol/range
		var blocks []scopeBlock
		for _, m := range f.Matches {
			var sLine, eLine int
			label := ""
			if m.Enclosing != nil {
				sLine = m.Enclosing.StartLine
				eLine = m.Enclosing.EndLine
				label = fmt.Sprintf("%s %s", m.Enclosing.Kind, m.Enclosing.Name)
			} else {
				sLine = max(1, m.LineNum-5)
				eLine = min(len(f.Lines), m.LineNum+8)
				label = "context"
			}
			merged := false
			for bi := range blocks {
				if sLine <= blocks[bi].endLine+2 && eLine >= blocks[bi].startLine-2 {
					if sLine < blocks[bi].startLine {
						blocks[bi].startLine = sLine
					}
					if eLine > blocks[bi].endLine {
						blocks[bi].endLine = eLine
					}
					blocks[bi].hitLines[m.LineNum] = [2]int{m.Col, m.MatchEnd}
					merged = true
					break
				}
			}
			if !merged {
				blocks = append(blocks, scopeBlock{
					startLine: sLine,
					endLine:   eLine,
					label:     label,
					hitLines:  map[int][2]int{m.LineNum: {m.Col, m.MatchEnd}},
				})
			}
		}

		var chunk strings.Builder
		dirtyTag := ""
		if f.Dirty {
			dirtyTag = " [dirty]"
		}
		fmt.Fprintf(&chunk, "\n=== %s (%d hits)%s ===\n", f.RelPath, f.TotalHits, dirtyTag)

		hitBudgetInFile := false
		for bi, blk := range blocks {
			if bi >= 3 {
				fmt.Fprintf(&chunk, "  ... +%d more scope blocks in %s\n", len(blocks)-bi, f.RelPath)
				break
			}
			if bi > 0 && EstimateTokens(b.String())+EstimateTokens(chunk.String()) >= softLimit {
				fmt.Fprintf(&chunk, "  ... +%d more scope blocks in %s [budget=%dtok]\n", len(blocks)-bi, f.RelPath, budgetTok)
				hitBudgetInFile = true
				break
			}
			fmt.Fprintf(&chunk, "-- [%s] L%d-L%d --\n", blk.label, blk.startLine, blk.endLine)
			span := blk.endLine - blk.startLine + 1
			blockLines := 0
			if span <= maxScopeLines {
				endLn := min(blk.endLine, len(f.Lines))
				for ln := blk.startLine; ln <= endLn; ln++ {
					if blockLines > 0 && EstimateTokens(b.String())+EstimateTokens(chunk.String()) >= hardTok {
						fmt.Fprintf(&chunk, "     | ... (+%d more lines truncated [budget=%dtok]) ...\n", endLn-ln+1, budgetTok)
						hitBudgetInFile = true
						break
					}
					mark := " "
					col, end := 0, 0
					if pos, ok := blk.hitLines[ln]; ok {
						mark = ">"
						col, end = pos[0], pos[1]
					}
					fmt.Fprintf(&chunk, "%s%4d | %s\n", mark, ln, SnippetWindow(f.Lines[ln-1], col, end, maxLine))
					blockLines++
				}
			} else {
				// Large function (>maxScopeLines): print signature + window around each hit + closing line
				sigEnd := min(blk.startLine+6, blk.endLine)
				printed := make(map[int]bool)
				addRange := func(a, c int) {
					for ln := max(blk.startLine, a); ln <= min(blk.endLine, c) && ln <= len(f.Lines); ln++ {
						printed[ln] = true
					}
				}
				addRange(blk.startLine, sigEnd)
				winBefore, winAfter := 6, 8
				if len(blk.hitLines) > 30 {
					winBefore, winAfter = 1, 1
				} else if len(blk.hitLines) > 12 {
					winBefore, winAfter = 2, 3
				}
				for hln := range blk.hitLines {
					addRange(hln-winBefore, hln+winAfter)
				}
				addRange(blk.endLine-2, blk.endLine)

				var sorted []int
				for ln := range printed {
					sorted = append(sorted, ln)
				}
				sort.Ints(sorted)
				prev := 0
				for si, ln := range sorted {
					if blockLines > 0 && EstimateTokens(b.String())+EstimateTokens(chunk.String()) >= hardTok {
						fmt.Fprintf(&chunk, "     | ... (+%d more lines truncated [budget=%dtok]) ...\n", len(sorted)-si, budgetTok)
						hitBudgetInFile = true
						break
					}
					if prev > 0 && ln > prev+1 {
						fmt.Fprintf(&chunk, "     | ... (%d lines elided) ...\n", ln-prev-1)
					}
					mark := " "
					col, end := 0, 0
					if pos, ok := blk.hitLines[ln]; ok {
						mark = ">"
						col, end = pos[0], pos[1]
					}
					fmt.Fprintf(&chunk, "%s%4d | %s\n", mark, ln, SnippetWindow(f.Lines[ln-1], col, end, maxLine))
					prev = ln
					blockLines++
				}
			}
			if hitBudgetInFile {
				if bi+1 < len(blocks) {
					fmt.Fprintf(&chunk, "  ... +%d more scope blocks in %s [budget=%dtok]\n", len(blocks)-bi-1, f.RelPath, budgetTok)
				}
				break
			}
		}

		if shownBlocks > 0 && EstimateTokens(b.String())+EstimateTokens(chunk.String()) > softLimit {
			overflow = append(overflow, f)
			overflowHits += f.TotalHits
			continue
		}
		b.WriteString(chunk.String())
		shownBlocks++
		if hitBudgetInFile && shownBlocks == 1 {
			truncatedInFirst = true
		}
	}

	if len(overflow) > 0 {
		fmt.Fprintf(b, "\n--- overflow: +%d files (%d hits) [budget=%dtok] ---\n", len(overflow), overflowHits, budgetTok)
		var brief []string
		for i, f := range overflow {
			if i >= 10 {
				brief = append(brief, fmt.Sprintf("+%d more", len(overflow)-i))
				break
			}
			brief = append(brief, fmt.Sprintf("%s(%d)", f.RelPath, f.TotalHits))
		}
		fmt.Fprintf(b, "  %s\n", strings.Join(brief, ", "))
	}
	return b.String()
}

func FormatOutline(path string, lines []string, syms []lang.Symbol, budgetTok int) string {
	if budgetTok <= 0 {
		budgetTok = 1500
	}
	var b strings.Builder
	spec := lang.Detect(path)
	fmt.Fprintf(&b, "# outline %s (%s, %d lines, %d symbols)\n", path, spec.Name, len(lines), len(syms))
	if len(syms) == 0 {
		b.WriteString("  (no structural symbols detected)\n")
		return b.String()
	}
	omitted := 0
	for _, s := range syms {
		indent := strings.Repeat("  ", min(s.Depth/2, 3))
		if spec.Style == lang.StyleMarkdown {
			indent = strings.Repeat("  ", max(0, s.Depth-1))
		}
		line := fmt.Sprintf("%sL%d-%d [%s] %s\n", indent, s.StartLine, s.EndLine, s.Kind, s.Signature)
		if EstimateTokens(b.String())+EstimateTokens(line) > budgetTok-30 {
			omitted++
			continue
		}
		b.WriteString(line)
	}
	if omitted > 0 {
		fmt.Fprintf(&b, "... +%d more symbols [budget=%dtok]\n", omitted, budgetTok)
	}
	return b.String()
}

func FormatRepoMap(root string, entries []engine.RepoMapEntry, elapsedMs float64, budgetTok int) string {
	if budgetTok <= 0 {
		budgetTok = 1400
	}
	var b strings.Builder
	totalLines := 0
	langCounts := make(map[string]int)
	for _, e := range entries {
		totalLines += e.Lines
		langCounts[e.Lang]++
	}

	type lc struct {
		k string
		v int
	}
	var lcs []lc
	for k, v := range langCounts {
		lcs = append(lcs, lc{k, v})
	}
	sort.Slice(lcs, func(i, j int) bool { return lcs[i].v > lcs[j].v })
	var langSummary []string
	for i, x := range lcs {
		if i >= 5 {
			break
		}
		langSummary = append(langSummary, fmt.Sprintf("%s:%d", x.k, x.v))
	}

	fmt.Fprintf(&b, "# map %s (%d files, %d lines, %.1fms) [%s]\n",
		filepath.Base(root), len(entries), totalLines, elapsedMs, strings.Join(langSummary, " "))

	// Group by top-level directory for dense scannable output
	dirCounts := make(map[string]int)
	for _, e := range entries {
		dir := filepath.Dir(e.RelPath)
		dirCounts[dir]++
	}

	omitted := 0
	for _, e := range entries {
		dirty := ""
		if e.Dirty {
			dirty = "*"
		}
		symStr := ""
		if len(e.TopSyms) > 0 {
			symStr = "  :: " + strings.Join(e.TopSyms, ", ")
		}
		line := fmt.Sprintf("  %s%s (%dL)%s\n", dirty, e.RelPath, e.Lines, symStr)
		if EstimateTokens(b.String())+EstimateTokens(line) > budgetTok-60 {
			omitted++
			continue
		}
		b.WriteString(line)
	}
	if omitted > 0 {
		fmt.Fprintf(&b, "... +%d more files omitted [budget=%dtok] | narrow with subdirectory or raise --budget\n", omitted, budgetTok)
	}
	return b.String()
}

func formatHitLineTag(m engine.Match) string {
	if m.IsDef {
		if m.Enclosing != nil && m.Enclosing.EndLine > m.LineNum {
			return fmt.Sprintf("L%d-%d★", m.LineNum, m.Enclosing.EndLine)
		}
		return fmt.Sprintf("L%d★", m.LineNum)
	}
	return fmt.Sprintf("L%d", m.LineNum)
}

func leadingSpaces(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' && s[i] != '\t' {
			return i
		}
	}
	return len(s)
}
