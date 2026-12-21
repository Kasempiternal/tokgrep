package budget

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kasempiternal/tokgrep/internal/lang"
)

type SliceSpec struct {
	RawPath   string
	StartLine int
	EndLine   int // 0 means single-line anchor: expand to enclosing symbol
}

type SliceOptions struct {
	BaseDir       string
	BudgetTokens  int
	MaxLineLen    int
	MaxScopeLines int
}

type SliceStats struct {
	FilesRead       int
	RangesRequested int
	RangesEmitted   int
	RawBytes        int
	ElapsedMs       float64
}

// ParseSliceSpec parses "path:start-end", "path:Lstart-Lend", "path:line", or "path:Lline".
func ParseSliceSpec(raw string) (SliceSpec, error) {
	s := strings.TrimSpace(raw)
	colon := strings.LastIndexByte(s, ':')
	if colon <= 0 || colon >= len(s)-1 {
		return SliceSpec{}, fmt.Errorf("invalid slice %q (expected path:start-end or path:line)", raw)
	}
	pathPart := strings.TrimSpace(s[:colon])
	rangePart := strings.TrimSpace(s[colon+1:])
	if pathPart == "" || rangePart == "" {
		return SliceSpec{}, fmt.Errorf("invalid slice %q (expected path:start-end or path:line)", raw)
	}
	parseLine := func(tok string) (int, error) {
		tok = strings.TrimSpace(tok)
		tok = strings.TrimPrefix(tok, "L")
		tok = strings.TrimPrefix(tok, "l")
		n, err := strconv.Atoi(tok)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("invalid line number %q in slice %q", tok, raw)
		}
		return n, nil
	}
	if dash := strings.IndexByte(rangePart, '-'); dash >= 0 {
		start, err := parseLine(rangePart[:dash])
		if err != nil {
			return SliceSpec{}, err
		}
		end, err := parseLine(rangePart[dash+1:])
		if err != nil {
			return SliceSpec{}, err
		}
		if end < start {
			return SliceSpec{}, fmt.Errorf("reversed line range %d-%d in slice %q", start, end, raw)
		}
		return SliceSpec{RawPath: pathPart, StartLine: start, EndLine: end}, nil
	}
	line, err := parseLine(rangePart)
	if err != nil {
		return SliceSpec{}, err
	}
	return SliceSpec{RawPath: pathPart, StartLine: line, EndLine: 0}, nil
}

func expandHomePrefix(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, herr := os.UserHomeDir(); herr == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

func resolveSlicePath(rawPath, baseDir string) (absPath, displayPath string, err error) {
	p := expandHomePrefix(strings.TrimSpace(rawPath))
	var baseAbs string
	if baseDir != "" {
		baseAbs, err = filepath.Abs(expandHomePrefix(strings.TrimSpace(baseDir)))
		if err != nil {
			return "", "", err
		}
		if resolved, rerr := filepath.EvalSymlinks(baseAbs); rerr == nil {
			baseAbs = resolved
		}
	}
	if filepath.IsAbs(p) {
		absPath = filepath.Clean(p)
	} else if baseAbs != "" {
		absPath = filepath.Join(baseAbs, p)
	} else {
		absPath, err = filepath.Abs(p)
		if err != nil {
			return "", "", err
		}
	}
	if resolved, rerr := filepath.EvalSymlinks(absPath); rerr == nil {
		absPath = resolved
	}
	if baseAbs != "" && !filepath.IsAbs(rawPath) {
		rel, rerr := filepath.Rel(baseAbs, absPath)
		if rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", "", fmt.Errorf("slice path %q escapes base directory %q", rawPath, baseDir)
		}
		displayPath = filepath.ToSlash(rel)
	} else if baseAbs != "" {
		if rel, rerr := filepath.Rel(baseAbs, absPath); rerr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			displayPath = filepath.ToSlash(rel)
		} else {
			displayPath = filepath.ToSlash(rawPath)
		}
	} else {
		displayPath = filepath.ToSlash(rawPath)
	}
	return absPath, displayPath, nil
}

type resolvedRange struct {
	startLine  int
	endLine    int
	label      string
	anchorLine int
}

type loadedSliceFile struct {
	absPath     string
	displayPath string
	lines       []string
	rawBytes    int
	syms        []lang.Symbol
	symsLoaded  bool
	ranges      []resolvedRange
}

// FormatSlices reads multiple line ranges or single-line symbol anchors across one or more files in a single pass.
func FormatSlices(rawSpecs []string, opts SliceOptions) (string, SliceStats, error) {
	t0 := time.Now()
	if len(rawSpecs) == 0 {
		return "", SliceStats{}, fmt.Errorf("at least one slice spec (path:start-end or path:line) is required")
	}
	budgetTok := opts.BudgetTokens
	if budgetTok <= 0 {
		budgetTok = 2400
	}
	maxLine := opts.MaxLineLen
	if maxLine <= 0 {
		maxLine = 180
	}
	maxScopeLines := opts.MaxScopeLines
	if maxScopeLines <= 0 {
		maxScopeLines = 80
	}

	filesByAbs := make(map[string]*loadedSliceFile)
	var fileOrder []*loadedSliceFile

	for _, raw := range rawSpecs {
		spec, err := ParseSliceSpec(raw)
		if err != nil {
			return "", SliceStats{}, err
		}
		absPath, displayPath, err := resolveSlicePath(spec.RawPath, opts.BaseDir)
		if err != nil {
			return "", SliceStats{}, err
		}
		lf, ok := filesByAbs[absPath]
		if !ok {
			info, serr := os.Stat(absPath)
			if serr != nil {
				return "", SliceStats{}, serr
			}
			if info.IsDir() {
				return "", SliceStats{}, fmt.Errorf("slice target %q is a directory, expected file", spec.RawPath)
			}
			data, rerr := os.ReadFile(absPath)
			if rerr != nil {
				return "", SliceStats{}, rerr
			}
			probe := min(len(data), 8192)
			if bytes.IndexByte(data[:probe], 0) >= 0 {
				return "", SliceStats{}, fmt.Errorf("slice target %q appears to be a binary file", spec.RawPath)
			}
			lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
			lf = &loadedSliceFile{
				absPath:     absPath,
				displayPath: displayPath,
				lines:       lines,
				rawBytes:    len(data),
			}
			filesByAbs[absPath] = lf
			fileOrder = append(fileOrder, lf)
		}

		if spec.StartLine > len(lf.lines) {
			return "", SliceStats{}, fmt.Errorf("slice %q starts at L%d but %s has only %d lines", raw, spec.StartLine, lf.displayPath, len(lf.lines))
		}
		var rr resolvedRange
		if spec.EndLine == 0 {
			if !lf.symsLoaded {
				lf.syms = lang.ExtractSymbols(lf.absPath, lf.lines)
				lf.symsLoaded = true
			}
			if sym := lang.EnclosingSymbol(lf.syms, spec.StartLine); sym != nil {
				rr = resolvedRange{
					startLine:  sym.StartLine,
					endLine:    min(sym.EndLine, len(lf.lines)),
					label:      fmt.Sprintf("%s %s", sym.Kind, sym.Name),
					anchorLine: spec.StartLine,
				}
			} else {
				rr = resolvedRange{
					startLine:  max(1, spec.StartLine-10),
					endLine:    min(len(lf.lines), spec.StartLine+15),
					label:      "context",
					anchorLine: spec.StartLine,
				}
			}
		} else {
			rr = resolvedRange{
				startLine: spec.StartLine,
				endLine:   min(spec.EndLine, len(lf.lines)),
			}
		}
		lf.ranges = append(lf.ranges, rr)
	}

	rawBytesTotal := 0
	totalMerged := 0
	for _, lf := range fileOrder {
		rawBytesTotal += lf.rawBytes
		sort.SliceStable(lf.ranges, func(i, j int) bool {
			if lf.ranges[i].startLine != lf.ranges[j].startLine {
				return lf.ranges[i].startLine < lf.ranges[j].startLine
			}
			return lf.ranges[i].endLine < lf.ranges[j].endLine
		})
		var merged []resolvedRange
		for _, r := range lf.ranges {
			if len(merged) > 0 && r.startLine <= merged[len(merged)-1].endLine+2 {
				last := &merged[len(merged)-1]
				if r.endLine > last.endLine {
					last.endLine = r.endLine
				}
				if last.label == "" && r.label != "" {
					last.label = r.label
				}
				if last.anchorLine == 0 && r.anchorLine != 0 {
					last.anchorLine = r.anchorLine
				}
			} else {
				merged = append(merged, r)
			}
		}
		lf.ranges = merged
		totalMerged += len(merged)
	}

	softLimit := budgetTok - 60
	if softLimit < 240 {
		softLimit = budgetTok
	}
	hardTok := budgetTok - 40
	if hardTok < 180 {
		hardTok = budgetTok
	}

	var body strings.Builder
	emitted := 0
	truncatedInFirst := false
	var overflow []string

	for _, lf := range fileOrder {
		fileHeaderWritten := false
		for _, r := range lf.ranges {
			if truncatedInFirst {
				overflow = append(overflow, fmt.Sprintf("%s:L%d-L%d", lf.displayPath, r.startLine, r.endLine))
				continue
			}
			var chunk strings.Builder
			if !fileHeaderWritten {
				fmt.Fprintf(&chunk, "\n=== %s (%dL) ===\n", lf.displayPath, len(lf.lines))
			}
			if r.label != "" {
				fmt.Fprintf(&chunk, "-- [%s] L%d-L%d --\n", r.label, r.startLine, r.endLine)
			} else {
				fmt.Fprintf(&chunk, "-- L%d-L%d --\n", r.startLine, r.endLine)
			}

			span := r.endLine - r.startLine + 1
			linesEmitted := 0
			hitBudget := false
			if r.anchorLine > 0 && span > maxScopeLines {
				printed := make(map[int]bool)
				addRange := func(a, c int) {
					for ln := max(r.startLine, a); ln <= min(r.endLine, c) && ln <= len(lf.lines); ln++ {
						printed[ln] = true
					}
				}
				addRange(r.startLine, r.startLine+6)
				addRange(r.anchorLine-10, r.anchorLine+14)
				addRange(r.endLine-2, r.endLine)
				var sorted []int
				for ln := range printed {
					sorted = append(sorted, ln)
				}
				sort.Ints(sorted)
				prev := 0
				for si, ln := range sorted {
					if linesEmitted > 0 && EstimateTokens(body.String())+EstimateTokens(chunk.String()) >= hardTok {
						fmt.Fprintf(&chunk, "     | ... (+%d more lines truncated [budget=%dtok]) ...\n", len(sorted)-si, budgetTok)
						hitBudget = true
						break
					}
					if prev > 0 && ln > prev+1 {
						fmt.Fprintf(&chunk, "     | ... (%d lines elided) ...\n", ln-prev-1)
					}
					mark := " "
					if ln == r.anchorLine {
						mark = ">"
					}
					fmt.Fprintf(&chunk, "%s%4d | %s\n", mark, ln, SnippetWindow(lf.lines[ln-1], 0, 0, maxLine))
					prev = ln
					linesEmitted++
				}
			} else {
				endLn := min(r.endLine, len(lf.lines))
				for ln := r.startLine; ln <= endLn; ln++ {
					if linesEmitted > 0 && EstimateTokens(body.String())+EstimateTokens(chunk.String()) >= hardTok {
						fmt.Fprintf(&chunk, "     | ... (+%d more lines truncated [budget=%dtok]) ...\n", endLn-ln+1, budgetTok)
						hitBudget = true
						break
					}
					mark := " "
					if ln == r.anchorLine {
						mark = ">"
					}
					fmt.Fprintf(&chunk, "%s%4d | %s\n", mark, ln, SnippetWindow(lf.lines[ln-1], 0, 0, maxLine))
					linesEmitted++
				}
			}

			if emitted > 0 && EstimateTokens(body.String())+EstimateTokens(chunk.String()) > softLimit {
				overflow = append(overflow, fmt.Sprintf("%s:L%d-L%d", lf.displayPath, r.startLine, r.endLine))
				continue
			}
			body.WriteString(chunk.String())
			fileHeaderWritten = true
			emitted++
			if hitBudget && emitted == 1 {
				truncatedInFirst = true
			}
		}
	}

	elapsedMs := float64(time.Since(t0).Microseconds()) / 1000.0
	var out strings.Builder
	fmt.Fprintf(&out, "# tokgrep slice (%d ranges in %d files, %.1fms)\n", emitted, len(fileOrder), elapsedMs)
	out.WriteString(body.String())
	if len(overflow) > 0 {
		fmt.Fprintf(&out, "\n--- overflow: +%d ranges not expanded [budget=%dtok] ---\n  %s\n",
			len(overflow), budgetTok, strings.Join(overflow, ", "))
	}

	return out.String(), SliceStats{
		FilesRead:       len(fileOrder),
		RangesRequested: totalMerged,
		RangesEmitted:   emitted,
		RawBytes:        rawBytesTotal,
		ElapsedMs:       elapsedMs,
	}, nil
}
