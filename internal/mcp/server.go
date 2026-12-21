package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kasempiternal/tokgrep/internal/budget"
	"github.com/kasempiternal/tokgrep/internal/engine"
	"github.com/kasempiternal/tokgrep/internal/lang"
	"github.com/kasempiternal/tokgrep/internal/macos"
	"github.com/kasempiternal/tokgrep/internal/telemetry"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func ServeStdio() error {
	if _, err := clampMCPBudget(0); err != nil {
		return err
	}
	r := bufio.NewReaderSize(os.Stdin, 1024*1024)
	w := bufio.NewWriter(os.Stdout)

	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				var req rpcRequest
				var resp *rpcResponse
				if jerr := json.Unmarshal([]byte(trimmed), &req); jerr != nil {
					resp = &rpcResponse{
						JSONRPC: "2.0",
						Error:   &rpcError{Code: -32700, Message: "parse error: " + jerr.Error()},
					}
				} else {
					resp = handle(req)
				}
				if resp != nil {
					out, _ := json.Marshal(resp)
					_, _ = w.Write(out)
					_ = w.WriteByte('\n')
					_ = w.Flush()
				}
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func handle(req rpcRequest) *rpcResponse {
	switch req.Method {
	case "initialize":
		proto := "2024-11-05"
		var initParams struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(req.Params) > 0 && json.Unmarshal(req.Params, &initParams) == nil {
			switch initParams.ProtocolVersion {
			case "2025-06-18", "2025-03-26", "2024-11-05":
				proto = initParams.ProtocolVersion
			}
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": proto,
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    binPrefix(),
					"version": "1.5.2",
				},
			},
		}
	case "notifications/initialized":
		return nil
	case "ping":
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": toolSchemas()},
		}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: err.Error()}}
		}
		text, isErr := callTool(p.Name, p.Arguments)
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": text}},
				"isError": isErr,
			},
		}
	default:
		if len(req.ID) == 0 {
			return nil
		}
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32601, Message: "method not found: " + req.Method}}
	}
}

func strArg(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func expandUserPath(raw string) string {
	p := strings.TrimSpace(raw)
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) || p == "~" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

func resolveSafeRepoPath(raw string, allowRoot bool) (string, error) {
	p := expandUserPath(raw)
	if p == "" {
		p = "."
	}
	if err := engine.ValidateWalkRoots([]string{p}, allowRoot); err != nil {
		return "", err
	}
	return p, nil
}

func validateAllowedKeys(tool string, args map[string]any, allowed ...string) error {
	if len(args) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(allowed))
	for _, k := range allowed {
		set[k] = struct{}{}
	}
	for k := range args {
		if _, ok := set[k]; !ok {
			sorted := append([]string(nil), allowed...)
			sort.Strings(sorted)
			return fmt.Errorf("unknown argument %q for %s (valid keys: %s)", k, tool, strings.Join(sorted, ", "))
		}
	}
	return nil
}

const maxSafeIntFloat = float64(1 << 30)

func positiveIntArg(m map[string]any, k string, def int) (int, error) {
	raw, exists := m[k]
	if !exists || raw == nil {
		return def, nil
	}
	v, ok := raw.(float64)
	if !ok || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > maxSafeIntFloat || v != float64(int(v)) {
		return 0, fmt.Errorf("%s must be a positive integer, got %v", k, raw)
	}
	return int(v), nil
}

func nonNegativeIntArg(m map[string]any, k string, def int) (int, error) {
	raw, exists := m[k]
	if !exists || raw == nil {
		return def, nil
	}
	v, ok := raw.(float64)
	if !ok || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > maxSafeIntFloat || v != float64(int(v)) {
		return 0, fmt.Errorf("%s must be a non-negative integer, got %v", k, raw)
	}
	return int(v), nil
}

func boolArg(m map[string]any, k string) bool {
	if v, ok := m[k].(bool); ok {
		return v
	}
	return false
}

func strSliceArg(m map[string]any, keys ...string) []string {
	var out []string
	for _, k := range keys {
		raw, ok := m[k].([]any)
		if !ok {
			continue
		}
		for _, x := range raw {
			if s, ok := x.(string); ok && s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func strOrSliceArg(m map[string]any, keys ...string) ([]string, error) {
	var out []string
	for _, k := range keys {
		raw, exists := m[k]
		if !exists || raw == nil {
			continue
		}
		switch v := raw.(type) {
		case string:
			if s := strings.TrimSpace(v); s != "" {
				out = append(out, s)
			}
		case []any:
			for _, x := range v {
				s, ok := x.(string)
				if !ok {
					return nil, fmt.Errorf("%s elements must be strings, got %T", k, x)
				}
				if s = strings.TrimSpace(s); s != "" {
					out = append(out, s)
				}
			}
		default:
			return nil, fmt.Errorf("%s must be a string or string array, got %T", k, raw)
		}
	}
	return out, nil
}

func binPrefix() string {
	base := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
	if strings.HasSuffix(base, "grep") && len(base) <= 16 {
		return base
	}
	return "tokgrep"
}

func normalizeToolOp(name string) string {
	for _, p := range []string{"tokgrep_", binPrefix() + "_"} {
		if strings.HasPrefix(name, p) {
			return name[len(p):]
		}
	}
	return ""
}

func normalizeArgKeys(args map[string]any) (map[string]any, error) {
	if len(args) == 0 {
		return args, nil
	}
	needsNorm := false
	for k := range args {
		if strings.ToLower(k) != k {
			needsNorm = true
			break
		}
	}
	if !needsNorm {
		return args, nil
	}
	out := make(map[string]any, len(args))
	for k, v := range args {
		lk := strings.ToLower(k)
		if _, dup := out[lk]; dup {
			return nil, fmt.Errorf("duplicate argument key %q (case-insensitive collision)", k)
		}
		out[lk] = v
	}
	return out, nil
}

func positiveIntArgAny(m map[string]any, def int, keys ...string) (int, error) {
	found := false
	firstKey := ""
	val := def
	for _, k := range keys {
		if raw, exists := m[k]; exists && raw != nil {
			n, err := positiveIntArg(m, k, def)
			if err != nil {
				return 0, err
			}
			if !found {
				val = n
				firstKey = k
				found = true
			} else if n != val {
				return 0, fmt.Errorf("conflicting values for %s (%d) and %s (%d)", firstKey, val, k, n)
			}
		}
	}
	return val, nil
}

func strArgUnique(m map[string]any, keys ...string) (string, error) {
	found := false
	firstKey := ""
	val := ""
	for _, k := range keys {
		raw, exists := m[k]
		if !exists || raw == nil {
			continue
		}
		s, ok := raw.(string)
		if !ok {
			return "", fmt.Errorf("%s must be a string, got %T", k, raw)
		}
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !found {
			val = s
			firstKey = k
			found = true
		} else if s != val {
			return "", fmt.Errorf("conflicting values for %s (%q) and %s (%q)", firstKey, val, k, s)
		}
	}
	return val, nil
}

func nonNegativeIntArgAny(m map[string]any, def int, keys ...string) (int, error) {
	found := false
	firstKey := ""
	val := def
	for _, k := range keys {
		if raw, exists := m[k]; exists && raw != nil {
			n, err := nonNegativeIntArg(m, k, def)
			if err != nil {
				return 0, err
			}
			if !found {
				val = n
				firstKey = k
				found = true
			} else if n != val {
				return 0, fmt.Errorf("conflicting values for %s (%d) and %s (%d)", firstKey, val, k, n)
			}
		}
	}
	return val, nil
}

func callTool(name string, rawArgs map[string]any) (string, bool) {
	args, nerr := normalizeArgKeys(rawArgs)
	if nerr != nil {
		return "error: " + nerr.Error(), true
	}
	op := normalizeToolOp(name)
	switch op {
	case "search", "scope", "batch":
		allowed := []string{
			"pattern", "pat", "q", "query", "regex",
			"patterns", "queries",
			"slices", "ranges",
			"path", "dir", "directory", "root", "cwd", "repo", "repo_root", "workdir", "workspace", "file", "file_path",
			"mode", "budget_tokens", "budget", "max_tokens", "max_line_len", "max_line_chars", "max_scope_lines",
			"max_matches", "limit", "max_results", "max_per_file", "max_count",
			"depth", "max_depth",
			"globs", "glob", "exts", "ext", "symbols_only", "word_regexp",
			"context_lines", "context", "before_lines", "before", "after_lines", "after",
			"fixed", "ignore_case", "case_sensitive", "invert", "invert_match",
			"hidden", "include_hidden", "include_tests", "include_noise", "no_ignore", "allow_root",
		}
		if op == "search" || op == "batch" {
			allowed = append(allowed, "scope")
		}
		if op == "scope" {
			allowed = append(allowed, "line", "symbol")
		}
		if err := validateAllowedKeys(name, args, allowed...); err != nil {
			return "error: " + err.Error(), true
		}
		var patterns []string
		patKeys := []string{"pattern", "pat", "q", "query", "regex"}
		if op == "scope" {
			patKeys = append(patKeys, "symbol")
		}
		if p, perr := strArgUnique(args, patKeys...); perr != nil {
			return "error: " + perr.Error(), true
		} else if p != "" {
			patterns = append(patterns, p)
		}
		patterns = append(patterns, strSliceArg(args, "patterns", "queries")...)
		slices := strSliceArg(args, "slices", "ranges")
		usedPathAsLineTarget := false
		usedLine := false
		if op == "scope" {
			if rawLine, hasLine := args["line"]; hasLine && rawLine != nil {
				lineNum, lerr := positiveIntArg(args, "line", 0)
				if lerr != nil {
					return "error: " + lerr.Error(), true
				}
				if len(patterns) > 0 || len(slices) > 0 {
					return "error: pass either line+file, slices, or pattern/patterns to tokgrep_scope", true
				}
				targetFile, tferr := strArgUnique(args, "file", "file_path")
				if tferr != nil {
					return "error: " + tferr.Error(), true
				}
				if targetFile == "" {
					targetFile = strArg(args, "path")
					usedPathAsLineTarget = targetFile != ""
				}
				if targetFile == "" {
					return "error: file (or path) is required when using line on tokgrep_scope", true
				}
				usedLine = true
				slices = []string{fmt.Sprintf("%s:%d", targetFile, lineNum)}
			}
		}
		if len(slices) > 0 {
			if op != "scope" {
				return "error: slices is only supported on tokgrep_scope", true
			}
			if len(patterns) > 0 {
				return "error: pass either slices or pattern/patterns to tokgrep_scope, not both", true
			}
			if !usedLine && (strArg(args, "file") != "" || strArg(args, "file_path") != "") {
				return "error: pass base directory via path/dir/cwd, not file, when using slices", true
			}
			allowRoot := boolArg(args, "allow_root")
			baseDir := ""
			baseKeys := []string{"dir", "directory", "root", "cwd", "repo", "repo_root", "workdir", "workspace"}
			if !usedPathAsLineTarget {
				baseKeys = append([]string{"path"}, baseKeys...)
			}
			rawBase, berr := strArgUnique(args, baseKeys...)
			if berr != nil {
				return "error: " + berr.Error(), true
			}
			if rawBase != "" {
				var err error
				baseDir, err = resolveSafeRepoPath(rawBase, allowRoot)
				if err != nil {
					return "error: " + err.Error(), true
				}
			}
			budgetTok, err := positiveIntArgAny(args, 2400, "budget_tokens", "budget", "max_tokens")
			if err != nil {
				return "error: " + err.Error(), true
			}
			budgetTok, err = clampMCPBudget(budgetTok)
			if err != nil {
				return "error: " + err.Error(), true
			}
			maxLineLen, err := positiveIntArgAny(args, 180, "max_line_len", "max_line_chars")
			if err != nil {
				return "error: " + err.Error(), true
			}
			maxScopeLines, err := positiveIntArg(args, "max_scope_lines", 80)
			if err != nil {
				return "error: " + err.Error(), true
			}
			out, stats, err := budget.FormatSlices(slices, budget.SliceOptions{
				BaseDir:       baseDir,
				BudgetTokens:  budgetTok,
				MaxLineLen:    maxLineLen,
				MaxScopeLines: maxScopeLines,
			})
			if err != nil {
				return "error: " + err.Error(), true
			}
			telemetry.Record(telemetry.Event{
				RepoID:       telemetry.AnonymizePath(baseDir),
				Command:      "mcp:tokgrep_scope",
				Mode:         "slice",
				QueryCount:   len(slices),
				BudgetTokens: budgetTok,
				FilesScanned: stats.FilesRead,
				FilesMatched: stats.FilesRead,
				TotalMatches: stats.RangesEmitted,
				RawGrepBytes: stats.RawBytes,
				EmittedBytes: len(out),
				ElapsedMs:    stats.ElapsedMs,
			})
			return out, false
		}
		if len(patterns) == 0 {
			if op == "scope" {
				return "error: pattern, patterns, or slices is required", true
			}
			return "error: pattern (or patterns) is required", true
		}
		scopeModeFlag := false
		scopePathAlias := ""
		if op == "search" || op == "batch" {
			if rawScope, hasScope := args["scope"]; hasScope && rawScope != nil {
				switch sv := rawScope.(type) {
				case bool:
					scopeModeFlag = sv
				case string:
					scopePathAlias = strings.TrimSpace(sv)
				default:
					return fmt.Sprintf("error: scope must be a boolean or path string, got %T", rawScope), true
				}
			}
		}
		allowRoot := boolArg(args, "allow_root")
		rawPath, perr := strArgUnique(args, "path", "dir", "directory", "root", "cwd", "repo", "repo_root", "workdir", "workspace", "file", "file_path")
		if perr != nil {
			return "error: " + perr.Error(), true
		}
		if scopePathAlias != "" {
			if rawPath != "" {
				return "error: pass either path or string scope, not both (use scope:true for scope mode)", true
			}
			rawPath = scopePathAlias
		}
		path, err := resolveSafeRepoPath(rawPath, allowRoot)
		if err != nil {
			return "error: " + err.Error(), true
		}
		mode := engine.ModeCompact
		if op == "scope" {
			mode = engine.ModeScope
		} else if ms := strArg(args, "mode"); ms != "" {
			switch engine.Mode(ms) {
			case engine.ModeCompact, engine.ModeScope, engine.ModeFiles, engine.ModeCount:
				mode = engine.Mode(ms)
			default:
				return fmt.Sprintf("error: invalid mode %q (valid: compact, scope, files, count)", ms), true
			}
			if scopeModeFlag && mode != engine.ModeScope {
				return fmt.Sprintf("error: conflicting arguments scope:true and mode:%q", ms), true
			}
		} else if scopeModeFlag {
			mode = engine.ModeScope
		}
		defaultBudget := 1200
		if mode == engine.ModeScope {
			defaultBudget = 2000
		}
		budgetTok, err := positiveIntArgAny(args, defaultBudget, "budget_tokens", "budget", "max_tokens")
		if err != nil {
			return "error: " + err.Error(), true
		}
		budgetTok, err = clampMCPBudget(budgetTok)
		if err != nil {
			return "error: " + err.Error(), true
		}
		maxLineLen, err := positiveIntArgAny(args, 180, "max_line_len", "max_line_chars")
		if err != nil {
			return "error: " + err.Error(), true
		}
		maxScopeLines, err := positiveIntArg(args, "max_scope_lines", 55)
		if err != nil {
			return "error: " + err.Error(), true
		}
		maxMatches, err := positiveIntArgAny(args, 0, "max_matches", "limit", "max_results")
		if err != nil {
			return "error: " + err.Error(), true
		}
		maxPerFile, err := positiveIntArgAny(args, 0, "max_per_file", "max_count")
		if err != nil {
			return "error: " + err.Error(), true
		}
		maxDepth, err := positiveIntArgAny(args, 0, "depth", "max_depth")
		if err != nil {
			return "error: " + err.Error(), true
		}
		ctxLines, err := nonNegativeIntArgAny(args, 0, "context_lines", "context")
		if err != nil {
			return "error: " + err.Error(), true
		}
		beforeLines, err := nonNegativeIntArgAny(args, 0, "before_lines", "before")
		if err != nil {
			return "error: " + err.Error(), true
		}
		afterLines, err := nonNegativeIntArgAny(args, 0, "after_lines", "after")
		if err != nil {
			return "error: " + err.Error(), true
		}
		globs, gerr := strOrSliceArg(args, "globs", "glob")
		if gerr != nil {
			return "error: " + gerr.Error(), true
		}
		exts, eerr := strOrSliceArg(args, "exts", "ext")
		if eerr != nil {
			return "error: " + eerr.Error(), true
		}
		opts := engine.Options{
			Patterns:      patterns,
			Paths:         []string{path},
			Mode:          mode,
			FixedStrings:  boolArg(args, "fixed"),
			WordRegexp:    boolArg(args, "word_regexp"),
			IgnoreCase:    boolArg(args, "ignore_case"),
			CaseSensitive: boolArg(args, "case_sensitive"),
			InvertMatch:   boolArg(args, "invert") || boolArg(args, "invert_match"),
			SymbolsOnly:   boolArg(args, "symbols_only"),
			IncludeHidden: boolArg(args, "hidden") || boolArg(args, "include_hidden"),
			IncludeNoise:  boolArg(args, "include_noise") || boolArg(args, "no_ignore"),
			IncludeTests:  boolArg(args, "include_tests"),
			AllowRoot:     allowRoot,
			Globs:         globs,
			ExtFilter:     exts,
			BudgetTokens:  budgetTok,
			MaxLineLen:    maxLineLen,
			MaxPerFile:    maxPerFile,
			MaxMatches:    maxMatches,
			MaxScopeLines: maxScopeLines,
			ContextLines:  ctxLines,
			BeforeLines:   beforeLines,
			AfterLines:    afterLines,
			MaxDepth:      maxDepth,
		}
		res, err := engine.Search(opts)
		if err != nil {
			return "error: " + err.Error(), true
		}
		out := budget.FormatResult(res, opts)
		fbStage := ""
		if res.Fallback != nil {
			fbStage = res.Fallback.Stage
		}
		telemetry.Record(telemetry.Event{
			RepoID:        telemetry.AnonymizePath(res.Root),
			Command:       "mcp:tokgrep_" + op,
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
		return out, false

	case "outline":
		if err := validateAllowedKeys(name, args, "path", "file", "file_path", "budget_tokens", "budget", "max_tokens"); err != nil {
			return "error: " + err.Error(), true
		}
		rawPath, perr := strArgUnique(args, "path", "file", "file_path")
		if perr != nil {
			return "error: " + perr.Error(), true
		}
		path := expandUserPath(rawPath)
		if path == "" {
			return "error: path is required", true
		}
		if info, serr := os.Stat(path); serr == nil && info.IsDir() {
			return fmt.Sprintf("error: path %q is a directory (use tokgrep_map for directories or pass a file path to tokgrep_outline)", path), true
		}
		budgetTok, err := positiveIntArgAny(args, 1500, "budget_tokens", "budget", "max_tokens")
		if err != nil {
			return "error: " + err.Error(), true
		}
		budgetTok, err = clampMCPBudget(budgetTok)
		if err != nil {
			return "error: " + err.Error(), true
		}
		t0 := time.Now()
		data, err := os.ReadFile(path)
		if err != nil {
			return "error: " + err.Error(), true
		}
		lines := strings.Split(string(data), "\n")
		syms := lang.ExtractSymbols(path, lines)
		out := budget.FormatOutline(path, lines, syms, budgetTok)
		elapsed := float64(time.Since(t0).Microseconds()) / 1000.0
		telemetry.Record(telemetry.Event{
			RepoID:       telemetry.AnonymizePath(filepath.Dir(path)),
			Command:      "mcp:tokgrep_outline",
			Mode:         "outline",
			BudgetTokens: budgetTok,
			FilesScanned: 1,
			FilesMatched: 1,
			TotalMatches: len(syms),
			RawGrepBytes: len(data),
			EmittedBytes: len(out),
			ElapsedMs:    elapsed,
		})
		return out, false

	case "map":
		for _, k := range []string{"pattern", "pat", "q", "query", "patterns", "queries"} {
			if _, exists := args[k]; exists {
				return fmt.Sprintf("error: unknown argument %q for %s (tokgrep_map lists files/symbols and does not filter by pattern; use tokgrep_search or tokgrep_batch)", k, name), true
			}
		}
		if err := validateAllowedKeys(name, args, "path", "dir", "directory", "root", "cwd", "repo", "repo_root", "workdir", "workspace", "budget_tokens", "budget", "max_tokens", "depth", "max_depth", "exts", "ext", "globs", "glob", "hidden", "include_hidden", "include_noise", "no_ignore", "allow_root"); err != nil {
			return "error: " + err.Error(), true
		}
		allowRoot := boolArg(args, "allow_root")
		rawMapPath, mperr := strArgUnique(args, "path", "dir", "directory", "root", "cwd", "repo", "repo_root", "workdir", "workspace")
		if mperr != nil {
			return "error: " + mperr.Error(), true
		}
		path, err := resolveSafeRepoPath(rawMapPath, allowRoot)
		if err != nil {
			return "error: " + err.Error(), true
		}
		budgetTok, err := positiveIntArgAny(args, 1400, "budget_tokens", "budget", "max_tokens")
		if err != nil {
			return "error: " + err.Error(), true
		}
		budgetTok, err = clampMCPBudget(budgetTok)
		if err != nil {
			return "error: " + err.Error(), true
		}
		maxDepth, err := positiveIntArgAny(args, 0, "depth", "max_depth")
		if err != nil {
			return "error: " + err.Error(), true
		}
		mapGlobs, mgerr := strOrSliceArg(args, "globs", "glob")
		if mgerr != nil {
			return "error: " + mgerr.Error(), true
		}
		mapExts, meerr := strOrSliceArg(args, "exts", "ext")
		if meerr != nil {
			return "error: " + meerr.Error(), true
		}
		abs, _ := filepath.Abs(path)
		entries, ms, err := engine.BuildRepoMap(path, engine.Options{
			Globs:         mapGlobs,
			ExtFilter:     mapExts,
			IncludeHidden: boolArg(args, "hidden") || boolArg(args, "include_hidden"),
			IncludeNoise:  boolArg(args, "include_noise") || boolArg(args, "no_ignore"),
			AllowRoot:     allowRoot,
			MaxDepth:      maxDepth,
		})
		if err != nil {
			return "error: " + err.Error(), true
		}
		out := budget.FormatRepoMap(abs, entries, ms, budgetTok)
		rawMapBytes := 0
		for _, e := range entries {
			rawMapBytes += len(e.RelPath) + 1
		}
		telemetry.Record(telemetry.Event{
			RepoID:       telemetry.AnonymizePath(abs),
			Command:      "mcp:tokgrep_map",
			Mode:         "map",
			BudgetTokens: budgetTok,
			FilesScanned: len(entries),
			FilesMatched: len(entries),
			RawGrepBytes: rawMapBytes,
			EmittedBytes: len(out),
			ElapsedMs:    ms,
		})
		return out, false

	case "mac":
		if err := validateAllowedKeys(name, args, "query", "pattern", "pat", "q", "in_dir", "dir", "path", "directory", "cwd", "repo", "repo_root", "name_only", "name", "recent", "kind", "limit", "max_results", "budget_tokens", "budget", "max_tokens"); err != nil {
			return "error: " + err.Error(), true
		}
		limit, err := positiveIntArgAny(args, 35, "limit", "max_results")
		if err != nil {
			return "error: " + err.Error(), true
		}
		budgetTok, err := positiveIntArgAny(args, 1000, "budget_tokens", "budget", "max_tokens")
		if err != nil {
			return "error: " + err.Error(), true
		}
		budgetTok, err = clampMCPBudget(budgetTok)
		if err != nil {
			return "error: " + err.Error(), true
		}
		rawInDir, ierr := strArgUnique(args, "in_dir", "dir", "path", "directory", "cwd", "repo", "repo_root")
		if ierr != nil {
			return "error: " + ierr.Error(), true
		}
		inDir := expandUserPath(rawInDir)
		qStr, qerr := strArgUnique(args, "query", "pattern", "pat", "q")
		if qerr != nil {
			return "error: " + qerr.Error(), true
		}
		nameOnly := boolArg(args, "name_only")
		if rawName, hasName := args["name"]; hasName && rawName != nil {
			switch nv := rawName.(type) {
			case bool:
				nameOnly = nameOnly || nv
			case string:
				if s := strings.TrimSpace(nv); s != "" {
					if qStr != "" {
						return "error: pass either query (with name_only:true) or name as a filename query string, not both", true
					}
					nameOnly = true
					qStr = s
				}
			default:
				return fmt.Sprintf("error: name must be a boolean or filename query string, got %T", rawName), true
			}
		}
		out, hits, ms, err := macos.Search(macos.SpotlightOptions{
			Query:        qStr,
			InDir:        inDir,
			NameOnly:     nameOnly,
			Recent:       strArg(args, "recent"),
			Kind:         strArg(args, "kind"),
			Limit:        limit,
			BudgetTokens: budgetTok,
		})
		if err != nil {
			return "error: " + err.Error(), true
		}
		rawMacBytes := 0
		for _, h := range hits {
			rawMacBytes += len(h.Path) + 1
		}
		qCount := 0
		if qStr != "" {
			qCount = 1
		}
		telemetry.Record(telemetry.Event{
			RepoID:       telemetry.AnonymizePath(inDir),
			Command:      "mcp:tokgrep_mac",
			Mode:         "spotlight",
			QueryCount:   qCount,
			BudgetTokens: budgetTok,
			FilesMatched: len(hits),
			TotalMatches: len(hits),
			RawGrepBytes: rawMacBytes,
			EmittedBytes: len(out),
			ElapsedMs:    ms,
		})
		return out, false

	default:
		return "error: unknown tool " + name, true
	}
}

func toolSchemas() []map[string]any {
	pfx := binPrefix() + "_"
	strT := map[string]any{"type": "string"}
	intT := map[string]any{"type": "integer"}
	boolT := map[string]any{"type": "boolean"}
	strArrT := map[string]any{"type": "array", "items": strT}
	pathProp := map[string]any{"type": "string", "description": "Repo/file path (not '/' or '~')."}
	return []map[string]any{
		{
			"name":        pfx + "search",
			"description": "Ranked, token-budgeted code search with Lstart-Lend definition tags and zero-hit auto-fallback. Prefer over grep/rg.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"pattern":       map[string]any{"type": "string", "description": "Regex/literal (smart-case, BRE \\| ok)."},
					"patterns":      strArrT,
					"path":          pathProp,
					"mode":          map[string]any{"type": "string", "enum": []string{"compact", "scope", "files", "count"}},
					"budget_tokens": intT,
					"max_matches":   intT,
					"depth":         intT,
					"globs":         strArrT,
					"exts":          strArrT,
					"context_lines": intT,
					"before_lines":  intT,
					"after_lines":   intT,
					"symbols_only":  boolT,
					"word_regexp":   boolT,
					"fixed":         boolT,
					"ignore_case":   boolT,
					"invert":        boolT,
					"hidden":        boolT,
					"include_tests": boolT,
				},
			},
		},
		{
			"name":        pfx + "scope",
			"description": "Read exact enclosing functions/classes for pattern matches OR batch line-numbered slices across files in 1 call (replaces multiple Read/sed calls).",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"pattern":         strT,
					"patterns":        strArrT,
					"slices":          map[string]any{"type": "array", "items": strT, "description": "Line ranges or anchors e.g. ['a.py:55-66', 'b.ts:120'] (anchor auto-expands enclosing function)."},
					"file":            strT,
					"line":            intT,
					"path":            pathProp,
					"budget_tokens":   intT,
					"max_scope_lines": intT,
					"depth":           intT,
					"globs":           strArrT,
					"exts":            strArrT,
					"hidden":          boolT,
					"include_tests":   boolT,
				},
			},
		},
		{
			"name":        pfx + "batch",
			"description": "Search multiple patterns in one parallel disk pass with shared token budget and Lstart-Lend definition tags.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"patterns":      strArrT,
					"path":          pathProp,
					"mode":          map[string]any{"type": "string", "enum": []string{"compact", "scope", "files"}},
					"budget_tokens": intT,
					"depth":         intT,
					"globs":         strArrT,
					"exts":          strArrT,
					"hidden":        boolT,
					"include_tests": boolT,
				},
				"required": []string{"patterns"},
			},
		},
		{
			"name":        pfx + "outline",
			"description": "File symbol skeleton with exact Lstart-Lend ranges.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"path":          strT,
					"budget_tokens": intT,
				},
				"required": []string{"path"},
			},
		},
		{
			"name":        pfx + "map",
			"description": "Token-budgeted repo map (files, line counts, dirty flags, top symbols).",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"path":          pathProp,
					"budget_tokens": intT,
					"depth":         intT,
					"globs":         strArrT,
					"exts":          strArrT,
					"hidden":        boolT,
				},
			},
		},
		{
			"name":        pfx + "mac",
			"description": "macOS Spotlight search by query, filename, kind, or recency (10m, 2h, 7d).",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"query":         strT,
					"in_dir":        strT,
					"name_only":     boolT,
					"recent":        strT,
					"kind":          map[string]any{"type": "string", "enum": []string{"code", "pdf", "image", "doc", "app", "dir"}},
					"limit":         intT,
					"budget_tokens": intT,
				},
			},
		},
	}
}

func clampMCPBudget(budgetTok int) (int, error) {
	raw := strings.TrimSpace(os.Getenv("TOKGREP_MCP_MAX_BUDGET"))
	if raw == "" {
		return budgetTok, nil
	}
	capTok, err := strconv.Atoi(raw)
	if err != nil || capTok <= 0 {
		return 0, fmt.Errorf("invalid TOKGREP_MCP_MAX_BUDGET %q (must be a positive integer)", raw)
	}
	if budgetTok > capTok {
		return capTok, nil
	}
	return budgetTok, nil
}
