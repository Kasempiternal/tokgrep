package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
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
					"version": "1.3.0",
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
	if strings.HasPrefix(p, "~/") || p == "~" {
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

func positiveIntArg(m map[string]any, k string, def int) (int, error) {
	raw, exists := m[k]
	if !exists || raw == nil {
		return def, nil
	}
	v, ok := raw.(float64)
	if !ok || v <= 0 || v != float64(int(v)) {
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
	if !ok || v < 0 || v != float64(int(v)) {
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

func callTool(name string, args map[string]any) (string, bool) {
	op := normalizeToolOp(name)
	switch op {
	case "search", "scope", "batch":
		if err := validateAllowedKeys(
			name,
			args,
			"pattern", "pat", "query", "regex",
			"patterns", "queries",
			"path", "dir", "directory", "root",
			"mode", "budget_tokens", "max_line_len", "max_scope_lines", "max_matches",
			"globs", "exts", "symbols_only", "word_regexp", "context_lines",
			"fixed", "ignore_case", "case_sensitive", "invert", "invert_match",
			"hidden", "include_hidden", "include_tests", "include_noise", "allow_root",
		); err != nil {
			return "error: " + err.Error(), true
		}
		var patterns []string
		if p := strArg(args, "pattern", "pat", "query", "regex"); p != "" {
			patterns = append(patterns, p)
		}
		patterns = append(patterns, strSliceArg(args, "patterns", "queries")...)
		if len(patterns) == 0 {
			return "error: pattern (or patterns) is required", true
		}
		allowRoot := boolArg(args, "allow_root")
		path, err := resolveSafeRepoPath(strArg(args, "path", "dir", "directory", "root"), allowRoot)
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
		}
		defaultBudget := 1200
		if mode == engine.ModeScope {
			defaultBudget = 2000
		}
		budgetTok, err := positiveIntArg(args, "budget_tokens", defaultBudget)
		if err != nil {
			return "error: " + err.Error(), true
		}
		maxLineLen, err := positiveIntArg(args, "max_line_len", 180)
		if err != nil {
			return "error: " + err.Error(), true
		}
		maxScopeLines, err := positiveIntArg(args, "max_scope_lines", 55)
		if err != nil {
			return "error: " + err.Error(), true
		}
		maxMatches, err := positiveIntArg(args, "max_matches", 0)
		if err != nil {
			return "error: " + err.Error(), true
		}
		ctxLines, err := nonNegativeIntArg(args, "context_lines", 0)
		if err != nil {
			return "error: " + err.Error(), true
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
			IncludeNoise:  boolArg(args, "include_noise"),
			IncludeTests:  boolArg(args, "include_tests"),
			AllowRoot:     allowRoot,
			Globs:         strSliceArg(args, "globs"),
			ExtFilter:     strSliceArg(args, "exts"),
			BudgetTokens:  budgetTok,
			MaxLineLen:    maxLineLen,
			MaxMatches:    maxMatches,
			MaxScopeLines: maxScopeLines,
			ContextLines:  ctxLines,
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
		if err := validateAllowedKeys(name, args, "path", "file", "budget_tokens"); err != nil {
			return "error: " + err.Error(), true
		}
		path := expandUserPath(strArg(args, "path", "file"))
		if path == "" {
			return "error: path is required", true
		}
		budgetTok, err := positiveIntArg(args, "budget_tokens", 1500)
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
		if err := validateAllowedKeys(name, args, "path", "dir", "directory", "root", "budget_tokens", "exts", "globs", "hidden", "include_hidden", "include_noise", "allow_root"); err != nil {
			return "error: " + err.Error(), true
		}
		allowRoot := boolArg(args, "allow_root")
		path, err := resolveSafeRepoPath(strArg(args, "path", "dir", "directory", "root"), allowRoot)
		if err != nil {
			return "error: " + err.Error(), true
		}
		budgetTok, err := positiveIntArg(args, "budget_tokens", 1400)
		if err != nil {
			return "error: " + err.Error(), true
		}
		abs, _ := filepath.Abs(path)
		entries, ms, err := engine.BuildRepoMap(path, engine.Options{
			Globs:         strSliceArg(args, "globs"),
			ExtFilter:     strSliceArg(args, "exts"),
			IncludeHidden: boolArg(args, "hidden") || boolArg(args, "include_hidden"),
			IncludeNoise:  boolArg(args, "include_noise"),
			AllowRoot:     allowRoot,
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
		if err := validateAllowedKeys(name, args, "query", "pattern", "pat", "in_dir", "dir", "path", "directory", "name_only", "recent", "kind", "limit", "budget_tokens"); err != nil {
			return "error: " + err.Error(), true
		}
		limit, err := positiveIntArg(args, "limit", 35)
		if err != nil {
			return "error: " + err.Error(), true
		}
		budgetTok, err := positiveIntArg(args, "budget_tokens", 1000)
		if err != nil {
			return "error: " + err.Error(), true
		}
		inDir := expandUserPath(strArg(args, "in_dir", "dir", "path", "directory"))
		qStr := strArg(args, "query", "pattern", "pat")
		out, hits, ms, err := macos.Search(macos.SpotlightOptions{
			Query:        qStr,
			InDir:        inDir,
			NameOnly:     boolArg(args, "name_only"),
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
	pathProp := map[string]any{"type": "string", "description": "Explicit project directory or file path (never '/' or bare '~')."}
	return []map[string]any{
		{
			"name":        pfx + "search",
			"description": "Token-budgeted, relevance-ranked, symbol-tagged code search with auto-fallback on zero hits and zero silent truncation. Prefer over raw grep/rg.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"pattern":         map[string]any{"type": "string", "description": "Regex or literal pattern (smart-case default, BRE \\| normalized)."},
					"patterns":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional multiple patterns in one pass."},
					"path":            pathProp,
					"mode":            map[string]any{"type": "string", "enum": []string{"compact", "scope", "files", "count"}},
					"budget_tokens":   map[string]any{"type": "integer", "description": "Target output token budget (default 1200; 2000 for scope)."},
					"max_line_len":    map[string]any{"type": "integer", "description": "Max chars per line before centered match window (default 180)."},
					"max_matches":     map[string]any{"type": "integer", "description": "Optional cap on total matched hits across all files."},
					"max_scope_lines": map[string]any{"type": "integer", "description": "Max lines per scope block before smart elision (default 55)."},
					"globs":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"exts":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"symbols_only":    map[string]any{"type": "boolean"},
					"word_regexp":     map[string]any{"type": "boolean"},
					"context_lines":   map[string]any{"type": "integer", "description": "Optional context lines around matches."},
					"fixed":           map[string]any{"type": "boolean"},
					"ignore_case":     map[string]any{"type": "boolean"},
					"case_sensitive":  map[string]any{"type": "boolean"},
					"invert":          map[string]any{"type": "boolean", "description": "Select non-matching lines (-v)."},
					"hidden":          map[string]any{"type": "boolean", "description": "Include dotfiles/dotdirs and .jsonl/.log logs."},
					"include_tests":   map[string]any{"type": "boolean"},
					"include_noise":   map[string]any{"type": "boolean"},
					"allow_root":      map[string]any{"type": "boolean"},
				},
			},
		},
		{
			"name":        pfx + "scope",
			"description": "Search code and return the exact enclosing function, class, struct, or Markdown section around each match in one turn (eliminates follow-up Read calls).",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"pattern":         map[string]any{"type": "string"},
					"patterns":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional multiple patterns to fetch scopes in one pass."},
					"path":            pathProp,
					"budget_tokens":   map[string]any{"type": "integer"},
					"max_line_len":    map[string]any{"type": "integer"},
					"max_matches":     map[string]any{"type": "integer"},
					"max_scope_lines": map[string]any{"type": "integer"},
					"globs":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"exts":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"context_lines":   map[string]any{"type": "integer"},
					"fixed":           map[string]any{"type": "boolean"},
					"ignore_case":     map[string]any{"type": "boolean"},
					"case_sensitive":  map[string]any{"type": "boolean"},
					"word_regexp":     map[string]any{"type": "boolean"},
					"invert":          map[string]any{"type": "boolean"},
					"hidden":          map[string]any{"type": "boolean"},
					"include_tests":   map[string]any{"type": "boolean"},
					"include_noise":   map[string]any{"type": "boolean"},
					"allow_root":      map[string]any{"type": "boolean"},
				},
			},
		},
		{
			"name":        pfx + "batch",
			"description": "Run multiple search patterns in a single parallel disk pass with shared token budget (replaces multi-turn grep chains).",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"patterns":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"path":            pathProp,
					"mode":            map[string]any{"type": "string", "enum": []string{"compact", "scope", "files"}},
					"budget_tokens":   map[string]any{"type": "integer"},
					"max_line_len":    map[string]any{"type": "integer"},
					"max_matches":     map[string]any{"type": "integer"},
					"max_scope_lines": map[string]any{"type": "integer"},
					"globs":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"exts":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"context_lines":   map[string]any{"type": "integer"},
					"fixed":           map[string]any{"type": "boolean"},
					"ignore_case":     map[string]any{"type": "boolean"},
					"case_sensitive":  map[string]any{"type": "boolean"},
					"word_regexp":     map[string]any{"type": "boolean"},
					"invert":          map[string]any{"type": "boolean"},
					"hidden":          map[string]any{"type": "boolean"},
					"include_tests":   map[string]any{"type": "boolean"},
					"include_noise":   map[string]any{"type": "boolean"},
					"allow_root":      map[string]any{"type": "boolean"},
				},
				"required": []string{"patterns"},
			},
		},
		{
			"name":        pfx + "outline",
			"description": "Extract structural skeleton (classes, structs, functions, methods, headings) with exact Lstart-Lend ranges without reading the whole file.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"path":          map[string]any{"type": "string", "description": "File path to outline."},
					"budget_tokens": map[string]any{"type": "integer"},
				},
				"required": []string{"path"},
			},
		},
		{
			"name":        pfx + "map",
			"description": "Token-budgeted repository map showing files, line counts, git-dirty flags, and top symbols (replaces find/tree/ls).",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"path":          pathProp,
					"budget_tokens": map[string]any{"type": "integer"},
					"globs":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"exts":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"hidden":        map[string]any{"type": "boolean"},
					"include_noise": map[string]any{"type": "boolean"},
					"allow_root":    map[string]any{"type": "boolean"},
				},
			},
		},
		{
			"name":        pfx + "mac",
			"description": "Instant macOS Spotlight search across local disk by query, filename, kind (code/pdf/image/doc/app/dir), or recency (e.g. 10m, 2h, 7d).",
			"inputSchema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"query":         map[string]any{"type": "string"},
					"in_dir":        map[string]any{"type": "string", "description": "Optional directory scope (e.g. '~/Downloads')."},
					"name_only":     map[string]any{"type": "boolean"},
					"recent":        map[string]any{"type": "string", "description": "Duration like 10m, 2h, 7d"},
					"kind":          map[string]any{"type": "string", "enum": []string{"code", "pdf", "image", "doc", "app", "dir"}},
					"limit":         map[string]any{"type": "integer"},
					"budget_tokens": map[string]any{"type": "integer"},
				},
			},
		},
	}
}
