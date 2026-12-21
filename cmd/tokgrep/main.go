package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kasempiternal/tokgrep/internal/budget"
	"github.com/kasempiternal/tokgrep/internal/engine"
	"github.com/kasempiternal/tokgrep/internal/ignore"
	"github.com/kasempiternal/tokgrep/internal/lang"
	"github.com/kasempiternal/tokgrep/internal/macos"
	"github.com/kasempiternal/tokgrep/internal/mcp"
	"github.com/kasempiternal/tokgrep/internal/telemetry"
)

const version = "1.5.2"

func usage() {
	fmt.Print(`tokgrep ` + version + ` - Token-mindful, scope-aware agent search engine

USAGE:
  tokgrep <pattern> [path...]                 Compact symbol-tagged search (default 1200 tok budget)
  tokgrep -s <pattern> [path...]              Scope mode: return enclosing func/class/section blocks
  tokgrep -q <p1> -q <p2> ... [path...]       Single-pass multi-query batch search
  tokgrep slice <file:start-end|file:line>... Batch line-numbered slices or enclosing-scope anchors
  tokgrep sym <name> [path...]                Find symbol definitions first
  tokgrep outline <file...>                   Structural skeleton with Lstart-Lend ranges
  tokgrep map [path] [--depth N]              Token-budgeted repo architecture map
  tokgrep mac [query] [--recent 15m] [--in ~] macOS Spotlight + cross-platform fs search
  tokgrep mcp                                 Start stdio MCP server
  tokgrep stats                               Show cumulative token savings telemetry

FLAGS (search / scope / sym):
  -s, --scope              Return enclosing function/struct/class/heading blocks
  -l, --files              Ranked files + hit counts + enclosing symbols only
  -c, --count              Per-file hit counts only
  -m, --mode <mode>        compact | scope | files | count | json (or -m <n> for --max-count)
  -q, -e, --query <pat>    Add pattern (repeatable; compatible with grep/rg -e)
  -p, --path <path>        Target file/dir path (repeatable; or pass positionally)
  -b, --budget <tokens>    Output token budget (default: 1200, scope: 2000)
  -t, --type <lang>        Language filter (py, ts, js, go, swift, rust, cpp, md, ...)
  --ext <ext>              Extension filter (repeatable or comma-separated: --ext py,ts)
  -g, --glob, --include    Include glob (repeatable, e.g. -g '*.swift')
  -x, --exclude <glob>     Exclude glob (repeatable; also --exclude-dir <dir>)
  -w, --word-regexp        Match whole words only
  -F, --fixed              Literal fixed-string search
  -i, --ignore-case        Force case-insensitive (default: smart-case)
  -S, --case-sensitive     Force case-sensitive
  -v, --invert-match       Select non-matching lines (when pattern is supplied)
  -C, -A, -B <n>           Context lines around matches (prefer -s for full functions)
  --max-line <chars>       Max chars per line before centered match window (default: 180)
  --max-per-file <n>       Max hits shown per file before overflow note (alias: --max-count, -m <n>)
  --max-matches <n>        Cap total matched hits across all files (aliases: --max-lines, --limit)
  --max-scope-lines <n>    Max lines per enclosing block before smart elision (default: 55)
  --depth, --max-depth <n> Limit directory traversal depth (1 = root files only)
  --tests                  Do not demote test files in ranking
  --all, -u, --no-ignore   Include noise files (lockfiles, minified, dist, .gitignored)
  --hidden                 Include hidden dotfiles/dotdirs and .jsonl/.log logs
  --allow-root             Allow walking bare "/" or "$HOME" directly
  --no-fallback            Disable zero-hit automatic recovery
`)
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "tokgrep error:", msg)
	os.Exit(2)
}

func parsePositiveInt(flag, val string) int {
	n, err := strconv.Atoi(val)
	if err != nil || n <= 0 {
		fail(fmt.Sprintf("%s expects a positive integer, got %q", flag, val))
	}
	return n
}

func parseNonNegativeInt(flag, val string) int {
	n, err := strconv.Atoi(val)
	if err != nil || n < 0 {
		fail(fmt.Sprintf("%s expects a non-negative integer, got %q", flag, val))
	}
	return n
}

func parseBoolFlag(flag, inlineVal string, hasInline bool) bool {
	if !hasInline {
		return true
	}
	b, err := strconv.ParseBool(inlineVal)
	if err != nil {
		fail(fmt.Sprintf("%s expects true or false, got %q", flag, inlineVal))
	}
	return b
}

func splitInlineFlag(arg string) (flagName, val string, hasVal bool) {
	if strings.HasPrefix(arg, "--") {
		if idx := strings.IndexByte(arg, '='); idx > 2 {
			return arg[:idx], arg[idx+1:], true
		}
	}
	return arg, "", false
}

func expandUserPath(raw string) string {
	if raw == "~" || strings.HasPrefix(raw, "~/") || strings.HasPrefix(raw, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if raw == "~" {
				return home
			}
			return filepath.Join(home, raw[2:])
		}
	}
	return raw
}

var typeExtensions = map[string][]string{
	"py":         {"py", "pyi"},
	"python":     {"py", "pyi"},
	"ts":         {"ts", "tsx", "mts", "cts"},
	"typescript": {"ts", "tsx", "mts", "cts"},
	"js":         {"js", "jsx", "mjs", "cjs"},
	"javascript": {"js", "jsx", "mjs", "cjs"},
	"go":         {"go"},
	"golang":     {"go"},
	"swift":      {"swift"},
	"rust":       {"rs"},
	"rs":         {"rs"},
	"c":          {"c", "h"},
	"cpp":        {"c", "h", "cc", "cpp", "cxx", "hpp", "m", "mm"},
	"objc":       {"m", "mm", "h"},
	"java":       {"java"},
	"kotlin":     {"kt", "kts"},
	"kt":         {"kt", "kts"},
	"rb":         {"rb"},
	"ruby":       {"rb"},
	"sh":         {"sh", "bash", "zsh"},
	"shell":      {"sh", "bash", "zsh"},
	"md":         {"md", "mdx", "markdown"},
	"markdown":   {"md", "mdx", "markdown"},
	"yaml":       {"yaml", "yml"},
	"yml":        {"yaml", "yml"},
	"json":       {"json", "jsonc"},
	"toml":       {"toml"},
	"html":       {"html", "htm"},
	"css":        {"css", "scss", "less"},
	"sql":        {"sql"},
	"dart":       {"dart"},
	"cs":         {"cs"},
	"csharp":     {"cs"},
	"ps1":        {"ps1", "psm1", "psd1"},
	"powershell": {"ps1", "psm1", "psd1"},
	"hlsl":       {"hlsl", "hlsli", "ush", "usf"},
	"glsl":       {"glsl", "vert", "frag", "comp"},
	"lua":        {"lua"},
	"xml":        {"xml"},
	"ini":        {"ini", "cfg"},
}

func expandTypeExts(spec string) []string {
	var out []string
	for _, item := range strings.Split(spec, ",") {
		t := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(item)), ".")
		if t == "" {
			continue
		}
		if mapped, ok := typeExtensions[t]; ok {
			out = append(out, mapped...)
		} else {
			out = append(out, t)
		}
	}
	return out
}

// expandShortCluster expands combined grep/rg short flags like -rn, -riw, -C3, -A10, -B2, -m30, -rnC3.
func expandShortCluster(args []string) []string {
	isShortBool := func(ch byte) bool {
		switch ch {
		case 'r', 'R', 'n', 'E', 'H', 's', 'l', 'c', 'F', 'i', 'S', 'w', 'u', 'h', 'v':
			return true
		default:
			return false
		}
	}
	isDigits := func(s string) bool {
		if len(s) == 0 {
			return false
		}
		for i := 0; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return false
			}
		}
		return true
	}

	var out []string
	afterDoubleDash := false
	for _, raw := range args {
		if afterDoubleDash {
			out = append(out, raw)
			continue
		}
		if raw == "--" {
			afterDoubleDash = true
			out = append(out, raw)
			continue
		}
		if !strings.HasPrefix(raw, "-") || strings.HasPrefix(raw, "--") || len(raw) <= 2 {
			out = append(out, raw)
			continue
		}
		// Expand attached -t<lang> (e.g. -tpy, -tcpp, -tts,js) matching rg muscle memory
		if raw[1] == 't' {
			okType := true
			for j := 2; j < len(raw); j++ {
				c := raw[j]
				if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == ',' || c == '_') {
					okType = false
					break
				}
			}
			if okType {
				out = append(out, "-t", raw[2:])
				continue
			}
		}
		// Expand short-bool prefixes optionally ending in attached numeric flag (-C3, -A10, -B2, -m30, -rnC3)
		expanded := false
		allShortBool := true
		for j := 1; j < len(raw); j++ {
			ch := raw[j]
			if (ch == 'C' || ch == 'A' || ch == 'B' || ch == 'm') && j+1 < len(raw) && isDigits(raw[j+1:]) {
				for k := 1; k < j; k++ {
					out = append(out, "-"+string(raw[k]))
				}
				out = append(out, "-"+string(ch), raw[j+1:])
				expanded = true
				break
			}
			if !isShortBool(ch) {
				allShortBool = false
				break
			}
		}
		if expanded {
			continue
		}
		if allShortBool {
			for j := 1; j < len(raw); j++ {
				out = append(out, "-"+string(raw[j]))
			}
		} else {
			out = append(out, raw)
		}
	}
	return out
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usage()
		os.Exit(0)
	}

	switch args[0] {
	case "-h", "--help", "help":
		usage()
		return
	case "-v", "--version", "version":
		if args[0] != "-v" || len(args) == 1 {
			fmt.Println("tokgrep", version)
			return
		}
		runSearch(args)
		return
	case "mcp":
		ignore.EnableAsyncDirtyRefresh()
		if err := mcp.ServeStdio(); err != nil {
			fail(err.Error())
		}
		return
	case "stats":
		fmt.Print(telemetry.Summary())
		return
	case "slice":
		runSlice(args[1:])
		return
	case "outline":
		runOutline(args[1:])
		return
	case "map":
		runMap(args[1:])
		return
	case "mac":
		runMac(args[1:])
		return
	case "scope":
		runSearch(append([]string{"--scope"}, args[1:]...))
		return
	case "sym":
		runSearch(append([]string{"--symbols-only"}, args[1:]...))
		return
	case "batch":
		runSearch(args[1:])
		return
	case "search":
		if len(args) >= 2 {
			a1 := args[1]
			if strings.HasPrefix(a1, "-") {
				runSearch(args[1:])
				return
			}
			if _, serr := os.Stat(a1); serr != nil {
				if len(args) >= 3 || (!strings.Contains(a1, "/") && !strings.HasPrefix(a1, ".") && !strings.HasPrefix(a1, "~")) {
					runSearch(args[1:])
					return
				}
			}
		}
		runSearch(args)
		return
	default:
		runSearch(args)
	}
}

func runSearch(rawArgs []string) {
	args := expandShortCluster(rawArgs)
	opts := engine.Options{
		Mode:          engine.ModeCompact,
		BudgetTokens:  0,
		MaxLineLen:    180,
		MaxScopeLines: 55,
	}
	var positional []string
	budgetSet := false
	scopeFlagCount := 0

	for i := 0; i < len(args); i++ {
		raw := args[i]
		if raw == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		a, inlineVal, hasInline := splitInlineFlag(raw)
		needVal := func() string {
			if hasInline {
				return inlineVal
			}
			if i+1 >= len(args) {
				fail("missing value for flag " + a)
			}
			i++
			return args[i]
		}

		switch a {
		case "-h", "--help":
			usage()
			return
		// Benign grep/rg muscle-memory flags (recursive, line-number, ERE, filename, color)
		case "-r", "-R", "--recursive", "-n", "--line-number", "-E", "--extended-regexp", "-H", "--with-filename", "--no-heading":
			_ = parseBoolFlag(a, inlineVal, hasInline)
		case "--color", "--colour":
			if hasInline {
				_ = inlineVal
			}
		case "-s", "--scope":
			scopeFlagCount++
			if scopeFlagCount > 1 {
				fail(`-s/--scope is a boolean mode flag and cannot be repeated (hint: for multiple scope patterns use: tokgrep -s -q "pat1" -q "pat2" <path>)`)
			}
			if parseBoolFlag(a, inlineVal, hasInline) {
				opts.Mode = engine.ModeScope
			} else if opts.Mode == engine.ModeScope {
				opts.Mode = engine.ModeCompact
			}
		case "-l", "--files", "--files-with-matches", "--files-only":
			if parseBoolFlag(a, inlineVal, hasInline) {
				opts.Mode = engine.ModeFiles
			} else if opts.Mode == engine.ModeFiles {
				opts.Mode = engine.ModeCompact
			}
		case "-c", "--count":
			if parseBoolFlag(a, inlineVal, hasInline) {
				opts.Mode = engine.ModeCount
			} else if opts.Mode == engine.ModeCount {
				opts.Mode = engine.ModeCompact
			}
		case "-m", "--mode":
			v := needVal()
			if a == "-m" {
				if n, err := strconv.Atoi(v); err == nil {
					if n <= 0 {
						fail(fmt.Sprintf("-m/--max-count expects a positive integer, got %q", v))
					}
					opts.MaxPerFile = n
					break
				}
			}
			switch engine.Mode(v) {
			case engine.ModeCompact, engine.ModeScope, engine.ModeFiles, engine.ModeCount, engine.ModeJSON:
				opts.Mode = engine.Mode(v)
			default:
				if a == "-m" {
					fail(fmt.Sprintf("invalid -m %q (valid modes: compact, scope, files, count, json; or positive integer for --max-count)", v))
				}
				fail(fmt.Sprintf("invalid --mode %q (valid: compact, scope, files, count, json)", v))
			}
		case "-q", "--query", "-e", "--regexp":
			opts.Patterns = append(opts.Patterns, needVal())
		case "-p", "--path":
			v := needVal()
			if v == "" {
				fail("empty value for flag " + a)
			}
			opts.Paths = append(opts.Paths, expandUserPath(v))
		case "-b", "--budget":
			v := needVal()
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				fail(fmt.Sprintf("%s expects a positive integer token budget, got %q (hint: for multi-pattern batch search use: tokgrep -q \"pat1\" -q \"pat2\" <path>)", a, v))
			}
			opts.BudgetTokens = n
			budgetSet = true
		case "-g", "--glob", "--include":
			opts.Globs = append(opts.Globs, needVal())
		case "-x", "--exclude":
			opts.ExcludeGlobs = append(opts.ExcludeGlobs, needVal())
		case "--exclude-dir":
			d := strings.Trim(needVal(), "/")
			if d != "" {
				opts.ExcludeGlobs = append(opts.ExcludeGlobs, d, "*/"+d, d+"/*", "*/"+d+"/*")
			}
		case "-t", "--type", "--ext":
			opts.ExtFilter = append(opts.ExtFilter, expandTypeExts(needVal())...)
		case "-w", "--word-regexp":
			opts.WordRegexp = parseBoolFlag(a, inlineVal, hasInline)
		case "-F", "--fixed", "--fixed-strings":
			opts.FixedStrings = parseBoolFlag(a, inlineVal, hasInline)
		case "-i", "--ignore-case":
			opts.IgnoreCase = parseBoolFlag(a, inlineVal, hasInline)
		case "-S", "--case-sensitive":
			opts.CaseSensitive = parseBoolFlag(a, inlineVal, hasInline)
		case "-v", "--invert-match":
			opts.InvertMatch = parseBoolFlag(a, inlineVal, hasInline)
		case "-C", "--context":
			opts.ContextLines = parseNonNegativeInt(a, needVal())
		case "-B", "--before-context":
			opts.BeforeLines = parseNonNegativeInt(a, needVal())
		case "-A", "--after-context":
			opts.AfterLines = parseNonNegativeInt(a, needVal())
		case "--max-line":
			opts.MaxLineLen = parsePositiveInt(a, needVal())
		case "--max-per-file", "--max-count":
			opts.MaxPerFile = parsePositiveInt(a, needVal())
		case "--max-matches", "--max-lines", "--limit":
			opts.MaxMatches = parsePositiveInt(a, needVal())
		case "--max-scope-lines":
			opts.MaxScopeLines = parsePositiveInt(a, needVal())
		case "--depth", "--max-depth":
			opts.MaxDepth = parsePositiveInt(a, needVal())
		case "--symbols-only":
			opts.SymbolsOnly = parseBoolFlag(a, inlineVal, hasInline)
		case "--tests":
			opts.IncludeTests = parseBoolFlag(a, inlineVal, hasInline)
		case "--all", "-u", "--no-ignore":
			opts.IncludeNoise = parseBoolFlag(a, inlineVal, hasInline)
		case "--hidden":
			opts.IncludeHidden = parseBoolFlag(a, inlineVal, hasInline)
		case "--allow-root":
			opts.AllowRoot = parseBoolFlag(a, inlineVal, hasInline)
		case "--no-fallback":
			opts.NoFallback = parseBoolFlag(a, inlineVal, hasInline)
		case "-d":
			fail(`unknown flag "-d" in search (use -p/--path <dir> for target directory or --depth <n> for traversal depth)`)
		case "--map":
			fail(`unknown flag "--map" in search (hint: map is a subcommand — use 'tokgrep map [path]')`)
		default:
			if strings.HasPrefix(raw, "-") && len(raw) > 1 {
				fail(fmt.Sprintf("unknown flag %q (run 'tokgrep --help' for valid flags)", raw))
			}
			positional = append(positional, raw)
		}
	}

	if len(opts.Patterns) == 0 {
		if len(positional) == 0 {
			fail("missing search pattern (usage: tokgrep <pattern> [path...])")
		}
		opts.Patterns = []string{positional[0]}
		positional = positional[1:]
	}
	if len(opts.Patterns) > 0 && len(opts.Paths) > 0 && len(positional) == 1 && positional[0] == "batch" {
		if _, serr := os.Stat("batch"); serr != nil {
			positional = nil
		}
	}
	for _, p := range positional {
		opts.Paths = append(opts.Paths, expandUserPath(p))
	}
	if len(opts.Paths) == 0 {
		opts.Paths = []string{"."}
	}
	if !budgetSet {
		if opts.Mode == engine.ModeScope {
			opts.BudgetTokens = 2000
		} else {
			opts.BudgetTokens = 1200
		}
	}

	res, err := engine.Search(opts)
	if err != nil {
		fail(err.Error())
	}
	for _, w := range res.Warnings {
		fmt.Fprintln(os.Stderr, "tokgrep warn:", w)
	}

	out := budget.FormatResult(res, opts)
	fmt.Print(out)

	fbStage := ""
	if res.Fallback != nil {
		fbStage = res.Fallback.Stage
	}
	telemetry.Record(telemetry.Event{
		RepoID:        telemetry.AnonymizePath(res.Root),
		Command:       "cli:search",
		Mode:          string(opts.Mode),
		QueryCount:    len(opts.Patterns),
		BudgetTokens:  opts.BudgetTokens,
		FilesScanned:  res.FilesScanned,
		FilesMatched:  res.FilesMatched,
		TotalMatches:  res.TotalMatches,
		RawGrepBytes:  res.RawGrepBytes,
		EmittedBytes:  len(out),
		ElapsedMs:     res.ElapsedMs,
		UsedFallback:  res.Fallback != nil,
		FallbackStage: fbStage,
	})

	if res.FilesMatched == 0 && res.Fallback == nil {
		os.Exit(1)
	}
}

func runOutline(args []string) {
	budgetTok := 1500
	var paths []string
	for i := 0; i < len(args); i++ {
		raw := args[i]
		a, inlineVal, hasInline := splitInlineFlag(raw)
		needVal := func() string {
			if hasInline {
				return inlineVal
			}
			if i+1 >= len(args) {
				fail("missing value for " + a)
			}
			i++
			return args[i]
		}
		switch a {
		case "-h", "--help":
			usage()
			return
		case "-b", "--budget":
			budgetTok = parsePositiveInt(a, needVal())
		case "-p", "--path":
			v := needVal()
			if v == "" {
				fail("empty value for " + a)
			}
			paths = append(paths, expandUserPath(v))
		default:
			if strings.HasPrefix(raw, "-") {
				fail("unknown outline flag " + raw)
			}
			paths = append(paths, expandUserPath(raw))
		}
	}
	if len(paths) == 0 {
		fail("outline requires at least one file path (usage: tokgrep outline <file...>)")
	}
	perFileBudget := budgetTok / len(paths)
	if perFileBudget < 200 {
		perFileBudget = 200
	}
	for _, p := range paths {
		t0 := time.Now()
		if info, serr := os.Stat(p); serr == nil && info.IsDir() {
			fail(fmt.Sprintf("outline target %q is a directory (use 'tokgrep map %s' for directories or pass a file path)", p, p))
		}
		data, err := os.ReadFile(p)
		if err != nil {
			fail(err.Error())
		}
		lines := strings.Split(string(data), "\n")
		syms := lang.ExtractSymbols(p, lines)
		out := budget.FormatOutline(p, lines, syms, perFileBudget)
		elapsed := float64(time.Since(t0).Microseconds()) / 1000.0
		fmt.Print(out)
		telemetry.Record(telemetry.Event{
			RepoID:       telemetry.AnonymizePath(filepath.Dir(p)),
			Command:      "cli:outline",
			Mode:         "outline",
			BudgetTokens: perFileBudget,
			FilesScanned: 1,
			FilesMatched: 1,
			TotalMatches: len(syms),
			RawGrepBytes: len(data),
			EmittedBytes: len(out),
			ElapsedMs:    elapsed,
		})
	}
}

func runSlice(args []string) {
	opts := budget.SliceOptions{BudgetTokens: 2400, MaxLineLen: 180, MaxScopeLines: 80}
	var specs []string
	for i := 0; i < len(args); i++ {
		raw := args[i]
		a, inlineVal, hasInline := splitInlineFlag(raw)
		needVal := func() string {
			if hasInline {
				return inlineVal
			}
			if i+1 >= len(args) {
				fail("missing value for " + a)
			}
			i++
			return args[i]
		}
		switch a {
		case "-h", "--help":
			usage()
			return
		case "-d", "--dir", "-p", "--path":
			v := needVal()
			if v == "" {
				fail("empty value for " + a)
			}
			opts.BaseDir = expandUserPath(v)
		case "-b", "--budget":
			opts.BudgetTokens = parsePositiveInt(a, needVal())
		case "--max-line":
			opts.MaxLineLen = parsePositiveInt(a, needVal())
		case "--max-scope-lines":
			opts.MaxScopeLines = parsePositiveInt(a, needVal())
		default:
			if strings.HasPrefix(raw, "-") {
				fail("unknown slice flag " + raw)
			}
			specs = append(specs, raw)
		}
	}
	if len(specs) == 0 {
		fail("slice requires at least one path:start-end or path:line spec")
	}
	out, stats, err := budget.FormatSlices(specs, opts)
	if err != nil {
		fail(err.Error())
	}
	fmt.Print(out)
	telemetry.Record(telemetry.Event{
		RepoID:       telemetry.AnonymizePath(opts.BaseDir),
		Command:      "cli:slice",
		Mode:         "slice",
		QueryCount:   len(specs),
		BudgetTokens: opts.BudgetTokens,
		FilesScanned: stats.FilesRead,
		FilesMatched: stats.FilesRead,
		TotalMatches: stats.RangesEmitted,
		RawGrepBytes: stats.RawBytes,
		EmittedBytes: len(out),
		ElapsedMs:    stats.ElapsedMs,
	})
}

func runMap(args []string) {
	opts := engine.Options{BudgetTokens: 1400}
	root := "."
	for i := 0; i < len(args); i++ {
		raw := args[i]
		a, inlineVal, hasInline := splitInlineFlag(raw)
		needVal := func() string {
			if hasInline {
				return inlineVal
			}
			if i+1 >= len(args) {
				fail("missing value for " + a)
			}
			i++
			return args[i]
		}
		switch a {
		case "-h", "--help":
			usage()
			return
		case "-b", "--budget":
			opts.BudgetTokens = parsePositiveInt(a, needVal())
		case "-d", "--depth", "--max-depth":
			opts.MaxDepth = parsePositiveInt(a, needVal())
		case "-p", "--path":
			v := needVal()
			if v == "" {
				fail("empty value for " + a)
			}
			root = expandUserPath(v)
		case "-t", "--type", "--ext":
			opts.ExtFilter = append(opts.ExtFilter, expandTypeExts(needVal())...)
		case "-g", "--glob":
			opts.Globs = append(opts.Globs, needVal())
		case "--all", "-u", "--no-ignore":
			opts.IncludeNoise = parseBoolFlag(a, inlineVal, hasInline)
		case "--hidden":
			opts.IncludeHidden = parseBoolFlag(a, inlineVal, hasInline)
		case "--allow-root":
			opts.AllowRoot = parseBoolFlag(a, inlineVal, hasInline)
		default:
			if strings.HasPrefix(raw, "-") {
				fail("unknown map flag " + raw)
			}
			root = expandUserPath(raw)
		}
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		fail(err.Error())
	}
	entries, ms, err := engine.BuildRepoMap(root, opts)
	if err != nil {
		fail(err.Error())
	}
	out := budget.FormatRepoMap(abs, entries, ms, opts.BudgetTokens)
	fmt.Print(out)
	rawMapBytes := 0
	for _, e := range entries {
		rawMapBytes += len(e.RelPath) + 1
	}
	telemetry.Record(telemetry.Event{
		RepoID:       telemetry.AnonymizePath(abs),
		Command:      "cli:map",
		Mode:         "map",
		BudgetTokens: opts.BudgetTokens,
		FilesScanned: len(entries),
		FilesMatched: len(entries),
		RawGrepBytes: rawMapBytes,
		EmittedBytes: len(out),
		ElapsedMs:    ms,
	})
}

func runMac(args []string) {
	opts := macos.SpotlightOptions{Limit: 35, BudgetTokens: 1000}
	var positional []string
	for i := 0; i < len(args); i++ {
		raw := args[i]
		a, inlineVal, hasInline := splitInlineFlag(raw)
		needVal := func() string {
			if hasInline {
				return inlineVal
			}
			if i+1 >= len(args) {
				fail("missing value for " + a)
			}
			i++
			return args[i]
		}
		switch a {
		case "-h", "--help":
			usage()
			return
		case "--in", "--in-dir", "-d", "-p", "--path":
			v := needVal()
			if v == "" {
				fail("empty value for " + a)
			}
			opts.InDir = expandUserPath(v)
		case "--name", "-n":
			opts.NameOnly = parseBoolFlag(a, inlineVal, hasInline)
		case "--recent", "-r":
			opts.Recent = needVal()
		case "--kind", "-k":
			opts.Kind = needVal()
		case "--limit", "-l":
			opts.Limit = parsePositiveInt(a, needVal())
		case "-b", "--budget":
			opts.BudgetTokens = parsePositiveInt(a, needVal())
		default:
			if strings.HasPrefix(raw, "-") {
				fail("unknown mac flag " + raw)
			}
			positional = append(positional, raw)
		}
	}
	if len(positional) > 0 {
		opts.Query = strings.Join(positional, " ")
	}
	out, hits, ms, err := macos.Search(opts)
	if err != nil {
		fail(err.Error())
	}
	fmt.Print(out)
	rawMacBytes := 0
	for _, h := range hits {
		rawMacBytes += len(h.Path) + 1
	}
	qCount := 0
	if opts.Query != "" {
		qCount = 1
	}
	telemetry.Record(telemetry.Event{
		RepoID:       telemetry.AnonymizePath(opts.InDir),
		Command:      "cli:mac",
		Mode:         "spotlight",
		QueryCount:   qCount,
		BudgetTokens: opts.BudgetTokens,
		FilesMatched: len(hits),
		TotalMatches: len(hits),
		RawGrepBytes: rawMacBytes,
		EmittedBytes: len(out),
		ElapsedMs:    ms,
	})
}
