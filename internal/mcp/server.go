package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/kasempiternal/agrep/internal/budget"
	"github.com/kasempiternal/agrep/internal/engine"
	"github.com/kasempiternal/agrep/internal/lang"
	"github.com/kasempiternal/agrep/internal/macos"
	"github.com/kasempiternal/agrep/internal/telemetry"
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
					"name":    "agrep",
					"version": "1.1.0",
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

func strArg(m map[string]any, k string) string {
	if v, ok := m[k].(string); ok {
		return v
	}
	return ""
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

func strSliceArg(m map[string]any, k string) []string {
	raw, ok := m[k].([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, x := range raw {
		if s, ok := x.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func callTool(name string, args map[string]any) (string, bool) {
	switch name {
	case "agrep_search", "agrep_scope", "agrep_batch":
		var patterns []string
		if p := strArg(args, "pattern"); p != "" {
			patterns = append(patterns, p)
		}
		patterns = append(patterns, strSliceArg(args, "patterns")...)
		if len(patterns) == 0 {
			return "error: pattern or patterns is required", true
		}
		path := strArg(args, "path")
		if path == "" {
			path = "."
		}
		mode := engine.ModeCompact
		if name == "agrep_scope" {
			mode = engine.ModeScope
		} else if ms := strArg(args, "mode"); ms != "" {
			switch engine.Mode(ms) {
			case engine.ModeCompact, engine.ModeScope, engine.ModeFiles, engine.ModeCount:
				mode = engine.Mode(ms)
			default:
				return fmt.Sprintf("error: invalid mode %q (valid: compact, scope, files, count)", ms), true
			}
		}
		budgetTok, err := positiveIntArg(args, "budget_tokens", 1400)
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
			SymbolsOnly:   boolArg(args, "symbols_only"),
			IncludeNoise:  boolArg(args, "include_noise"),
			IncludeTests:  boolArg(args, "include_tests"),
			Globs:         strSliceArg(args, "globs"),
			ExtFilter:     strSliceArg(args, "exts"),
			BudgetTokens:  budgetTok,
			MaxLineLen:    maxLineLen,
			MaxScopeLines: maxScopeLines,
			ContextLines:  ctxLines,
		}
		res, err := engine.Search(opts)
		if err != nil {
			return "error: " + err.Error(), true
		}
		out := budget.FormatResult(res, opts)
		telemetry.Record(telemetry.Event{
			Command:      "mcp:" + name,
			Mode:         string(opts.Mode),
			RawGrepBytes: res.RawGrepBytes,
			EmittedBytes: len(out),
			ElapsedMs:    res.ElapsedMs,
			FilesMatched: res.FilesMatched,
			UsedFallback: res.Fallback != nil,
		})
		return out, false

	case "agrep_outline":
		path := strArg(args, "path")
		if path == "" {
			return "error: path is required", true
		}
		budgetTok, err := positiveIntArg(args, "budget_tokens", 1500)
		if err != nil {
			return "error: " + err.Error(), true
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return "error: " + err.Error(), true
		}
		lines := strings.Split(string(data), "\n")
		syms := lang.ExtractSymbols(path, lines)
		out := budget.FormatOutline(path, lines, syms, budgetTok)
		telemetry.Record(telemetry.Event{
			Command:      "mcp:agrep_outline",
			Mode:         "outline",
			RawGrepBytes: len(data),
			EmittedBytes: len(out),
			FilesMatched: 1,
		})
		return out, false

	case "agrep_map":
		path := strArg(args, "path")
		if path == "" {
			path = "."
		}
		budgetTok, err := positiveIntArg(args, "budget_tokens", 1400)
		if err != nil {
			return "error: " + err.Error(), true
		}
		abs, _ := filepath.Abs(path)
		entries, ms, err := engine.BuildRepoMap(path, engine.Options{
			Globs:     strSliceArg(args, "globs"),
			ExtFilter: strSliceArg(args, "exts"),
		})
		if err != nil {
			return "error: " + err.Error(), true
		}
		return budget.FormatRepoMap(abs, entries, ms, budgetTok), false

	case "agrep_mac":
		limit, err := positiveIntArg(args, "limit", 35)
		if err != nil {
			return "error: " + err.Error(), true
		}
		budgetTok, err := positiveIntArg(args, "budget_tokens", 1000)
		if err != nil {
			return "error: " + err.Error(), true
		}
		out, _, _, err := macos.Search(macos.SpotlightOptions{
			Query:        strArg(args, "query"),
			InDir:        strArg(args, "in_dir"),
			NameOnly:     boolArg(args, "name_only"),
			Recent:       strArg(args, "recent"),
			Kind:         strArg(args, "kind"),
			Limit:        limit,
			BudgetTokens: budgetTok,
		})
		if err != nil {
			return "error: " + err.Error(), true
		}
		return out, false

	default:
		return "error: unknown tool " + name, true
	}
}

func toolSchemas() []map[string]any {
	return []map[string]any{
		{
			"name":        "agrep_search",
			"description": "Token-budgeted, relevance-ranked, symbol-tagged code search with auto-fallback on zero hits and zero silent truncation. Prefer over raw grep/rg.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"pattern":         map[string]any{"type": "string", "description": "Regex or literal pattern (smart-case default, BRE \\| normalized)."},
					"patterns":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional multiple patterns in one pass."},
					"path":            map[string]any{"type": "string", "description": "Directory or file path (default '.')."},
					"mode":            map[string]any{"type": "string", "enum": []string{"compact", "scope", "files", "count"}},
					"budget_tokens":   map[string]any{"type": "integer", "description": "Max output token budget (default 1400)."},
					"max_line_len":    map[string]any{"type": "integer", "description": "Max chars per line before centered match window (default 180)."},
					"max_scope_lines": map[string]any{"type": "integer", "description": "Max lines per scope block before smart elision (default 55)."},
					"globs":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"exts":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"symbols_only":    map[string]any{"type": "boolean"},
					"word_regexp":     map[string]any{"type": "boolean"},
					"context_lines":   map[string]any{"type": "integer", "description": "Optional context lines around matches."},
					"fixed":           map[string]any{"type": "boolean"},
					"ignore_case":     map[string]any{"type": "boolean"},
					"include_tests":   map[string]any{"type": "boolean"},
					"include_noise":   map[string]any{"type": "boolean"},
				},
			},
		},
		{
			"name":        "agrep_scope",
			"description": "Search code and return the exact enclosing function, class, struct, or Markdown section around each match in one turn (eliminates follow-up Read calls).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"pattern":         map[string]any{"type": "string"},
					"path":            map[string]any{"type": "string"},
					"budget_tokens":   map[string]any{"type": "integer"},
					"max_scope_lines": map[string]any{"type": "integer"},
					"exts":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
				"required": []string{"pattern"},
			},
		},
		{
			"name":        "agrep_batch",
			"description": "Run multiple search patterns in a single parallel disk pass with shared token budget (replaces multi-turn grep chains).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"patterns":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"path":          map[string]any{"type": "string"},
					"mode":          map[string]any{"type": "string", "enum": []string{"compact", "scope", "files"}},
					"budget_tokens": map[string]any{"type": "integer"},
					"exts":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
				"required": []string{"patterns"},
			},
		},
		{
			"name":        "agrep_outline",
			"description": "Extract structural skeleton (classes, structs, functions, methods, headings) with exact Lstart-Lend ranges without reading the whole file.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":          map[string]any{"type": "string"},
					"budget_tokens": map[string]any{"type": "integer"},
				},
				"required": []string{"path"},
			},
		},
		{
			"name":        "agrep_map",
			"description": "Token-budgeted repository map showing files, line counts, git-dirty flags, and top symbols (replaces find/tree/ls).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":          map[string]any{"type": "string"},
					"budget_tokens": map[string]any{"type": "integer"},
					"exts":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
			},
		},
		{
			"name":        "agrep_mac",
			"description": "Instant macOS Spotlight search across local disk by query, filename, kind (code/pdf/image/doc/app/dir), or recency (e.g. 10m, 2h, 7d).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":     map[string]any{"type": "string"},
					"in_dir":    map[string]any{"type": "string"},
					"name_only": map[string]any{"type": "boolean"},
					"recent":    map[string]any{"type": "string", "description": "Duration like 10m, 2h, 7d"},
					"kind":          map[string]any{"type": "string", "enum": []string{"code", "pdf", "image", "doc", "app", "dir"}},
					"limit":         map[string]any{"type": "integer"},
					"budget_tokens": map[string]any{"type": "integer"},
				},
			},
		},
	}
}
