package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kasempiternal/tokgrep/internal/telemetry"
)

func TestMCPFailClosedNegativeBudget(t *testing.T) {
	t.Setenv("TOKGREP_NO_TELEMETRY", "1")
	text, isErr := callTool("tokgrep_search", map[string]any{
		"pattern":       "foo",
		"path":          ".",
		"budget_tokens": float64(-5),
	})
	if !isErr {
		t.Fatalf("expected isError=true for negative budget_tokens, got text=%q", text)
	}

	text2, isErr2 := callTool("tokgrep_mac", map[string]any{
		"query": "foo",
		"limit": float64(0),
	})
	if !isErr2 {
		t.Fatalf("expected isError=true for zero limit, got text=%q", text2)
	}
}

func TestMCPMalformedJSONErrorCode(t *testing.T) {
	var req rpcRequest
	if err := json.Unmarshal([]byte("{malformed"), &req); err == nil {
		t.Fatal("expected unmarshal error")
	}
	resp := handle(rpcRequest{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: "unknown_method"})
	if resp == nil || resp.Error == nil || resp.Error.Code != -32601 {
		t.Fatalf("expected -32601 method not found, got %+v", resp)
	}
}

func TestMCPProtocolNegotiationAndPatternsArray(t *testing.T) {
	t.Setenv("TOKGREP_NO_TELEMETRY", "1")
	resp := handle(rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage("1"),
		Method:  "initialize",
		Params:  json.RawMessage(`{"protocolVersion":"2025-03-26"}`),
	})
	m, ok := resp.Result.(map[string]any)
	if !ok || m["protocolVersion"] != "2025-03-26" {
		t.Fatalf("expected negotiated protocolVersion 2025-03-26, got %+v", resp)
	}

	txt, isErr := callTool("tokgrep_search", map[string]any{
		"patterns":    []any{"ServeStdio", "positiveIntArg"},
		"path":        ".",
		"word_regexp": true,
	})
	if isErr || txt == "" {
		t.Fatalf("expected patterns-only tokgrep_search to succeed, got isErr=%v txt=%q", isErr, txt)
	}
}

func TestMCPAliasesFailClosedUnknownKeysAndRootWalkGuard(t *testing.T) {
	t.Setenv("TOKGREP_NO_TELEMETRY", "1")
	// 1. Intuitive lazy-MCP aliases (`dir` + `pat`, and `dir` + `queries` on tokgrep_batch) must succeed
	txt1, isErr1 := callTool("tokgrep_search", map[string]any{
		"pat": "ServeStdio",
		"dir": ".",
	})
	if isErr1 || txt1 == "" {
		t.Fatalf("expected dir+pat aliases on tokgrep_search to succeed, got isErr=%v txt=%q", isErr1, txt1)
	}

	txt2, isErr2 := callTool("tokgrep_batch", map[string]any{
		"queries": []any{"ServeStdio", "toolSchemas"},
		"dir":     ".",
	})
	if isErr2 || txt2 == "" {
		t.Fatalf("expected dir+queries aliases on tokgrep_batch to succeed, got isErr=%v txt=%q", isErr2, txt2)
	}

	// 2. Unknown parameter keys must fail closed instead of silently dropping scope filters
	txtUnknown, isErrUnknown := callTool("tokgrep_search", map[string]any{
		"pattern":      "ServeStdio",
		"path":         ".",
		"bogus_filter": "xyz",
	})
	if !isErrUnknown {
		t.Fatalf("expected unknown key to fail closed, got txt=%q", txtUnknown)
	}

	for _, unsafePath := range []string{"/", "~"} {
		txtGuard, isErrGuard := callTool("tokgrep_search", map[string]any{
			"pattern": "ServeStdio",
			"path":    unsafePath,
		})
		if !isErrGuard {
			t.Fatalf("expected path=%q without allow_root to fail closed, got txt=%q", unsafePath, txtGuard)
		}
	}

	tmp := t.TempDir()
	_ = os.MkdirAll(filepath.Join(tmp, ".trace"), 0755)
	_ = os.WriteFile(filepath.Join(tmp, ".trace", "run.jsonl"), []byte("{\"ok\":true}\n{\"err\":\"boom\"}\n"), 0644)
	txtHid, isErrHid := callTool("tokgrep_search", map[string]any{
		"pattern": "ok",
		"path":    tmp,
		"hidden":  true,
		"invert":  true,
	})
	if isErrHid || !strings.Contains(txtHid, "boom") || strings.Contains(txtHid, "\"ok\":true") {
		t.Fatalf("expected hidden+invert MCP search to return only boom line, got isErr=%v txt=%q", isErrHid, txtHid)
	}

	for _, tool := range toolSchemas() {
		schema, ok := tool["inputSchema"].(map[string]any)
		if !ok || schema["additionalProperties"] != false {
			t.Fatalf("expected additionalProperties=false on %v, got %+v", tool["name"], schema)
		}
	}
}

func TestMCPTelemetryAllToolFamiliesAndDefaultBudgets(t *testing.T) {
	telPath := filepath.Join(t.TempDir(), "mcp_telemetry.jsonl")
	t.Setenv("TOKGREP_TELEMETRY_PATH", telPath)
	t.Setenv("TOKGREP_NO_TELEMETRY", "")

	if _, isErr := callTool("tokgrep_search", map[string]any{"pattern": "ServeStdio", "path": "."}); isErr {
		t.Fatal("tokgrep_search failed")
	}
	if _, isErr := callTool("tokgrep_scope", map[string]any{"pattern": "ServeStdio", "path": "."}); isErr {
		t.Fatal("tokgrep_scope failed")
	}
	if _, isErr := callTool("tokgrep_outline", map[string]any{"path": "server.go"}); isErr {
		t.Fatal("tokgrep_outline failed")
	}
	if _, isErr := callTool("tokgrep_map", map[string]any{"path": "."}); isErr {
		t.Fatal("tokgrep_map failed")
	}
	if _, isErr := callTool("tokgrep_mac", map[string]any{"query": "server", "in_dir": "."}); isErr {
		t.Fatal("tokgrep_mac failed")
	}

	raw, err := os.ReadFile(telPath)
	if err != nil {
		t.Fatalf("failed reading telemetry log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected 5 telemetry events across MCP tools, got %d:\n%s", len(lines), string(raw))
	}

	var events []telemetry.Event
	for _, ln := range lines {
		var ev telemetry.Event
		if err := json.Unmarshal([]byte(ln), &ev); err != nil {
			t.Fatalf("invalid jsonl line %q: %v", ln, err)
		}
		events = append(events, ev)
	}

	if events[0].BudgetTokens != 1200 || events[1].BudgetTokens != 2000 {
		t.Fatalf("expected default budgets 1200 (search) and 2000 (scope), got %d and %d", events[0].BudgetTokens, events[1].BudgetTokens)
	}
	if events[2].Mode != "outline" || events[2].ElapsedMs <= 0 {
		t.Fatalf("expected outline event with positive ElapsedMs, got %+v", events[2])
	}
	if events[3].Mode != "map" || events[4].Mode != "spotlight" {
		t.Fatalf("expected map and spotlight telemetry modes, got %q and %q", events[3].Mode, events[4].Mode)
	}
}

func TestMCPScopeSlicesAndLeanSchemaBudget(t *testing.T) {
	telPath := filepath.Join(t.TempDir(), "slice_tel.jsonl")
	t.Setenv("TOKGREP_TELEMETRY_PATH", telPath)
	t.Setenv("TOKGREP_NO_TELEMETRY", "")

	txt, isErr := callTool("tokgrep_scope", map[string]any{
		"path":   ".",
		"slices": []any{"server.go:42-46", "server.go:198"},
	})
	if isErr || !strings.Contains(txt, "func ServeStdio") || !strings.Contains(txt, "positiveIntArg") {
		t.Fatalf("expected tokgrep_scope slices to return ServeStdio and positiveIntArg, got isErr=%v txt=%q", isErr, txt)
	}

	if _, isErr := callTool("tokgrep_scope", map[string]any{"pattern": "ServeStdio", "slices": []any{"server.go:1-5"}}); !isErr {
		t.Fatal("expected error when passing both pattern and slices")
	}
	if _, isErr := callTool("tokgrep_search", map[string]any{"slices": []any{"server.go:1-5"}}); !isErr {
		t.Fatal("expected error when passing slices to tokgrep_search")
	}

	schemas := toolSchemas()
	rawSchemas, err := json.Marshal(schemas)
	if err != nil {
		t.Fatal(err)
	}
	if len(rawSchemas) > 3800 {
		t.Fatalf("MCP toolSchemas regressed above lean budget: %d bytes (limit 3800)", len(rawSchemas))
	}
	checkedDepth := map[string]bool{"tokgrep_map": false, "tokgrep_search": false, "tokgrep_scope": false, "tokgrep_batch": false}
	for _, tool := range schemas {
		name, _ := tool["name"].(string)
		if _, want := checkedDepth[name]; !want {
			continue
		}
		schema, _ := tool["inputSchema"].(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		depthProp, ok := props["depth"].(map[string]any)
		if !ok || depthProp["type"] != "integer" {
			t.Fatalf("expected %s inputSchema.properties.depth to be integer, got %+v", name, props["depth"])
		}
		if name == "tokgrep_scope" {
			fileProp, okF := props["file"].(map[string]any)
			lineProp, okL := props["line"].(map[string]any)
			if !okF || fileProp["type"] != "string" || !okL || lineProp["type"] != "integer" {
				t.Fatalf("expected tokgrep_scope inputSchema to advertise file(string)+line(integer), got file=%+v line=%+v", props["file"], props["line"])
			}
		}
		checkedDepth[name] = true
	}
	for name, seen := range checkedDepth {
		if !seen {
			t.Fatalf("expected schema for %s", name)
		}
	}
}

func TestMCPRuntimeAliasesAndFailClosedConflicts(t *testing.T) {
	t.Setenv("TOKGREP_NO_TELEMETRY", "1")
	okCases := []struct {
		tool string
		args map[string]any
		want string
	}{
		{"tokgrep_search", map[string]any{"Pattern": "ServeStdio", "Path": ".", "scope": true, "budget": float64(1800)}, "func ServeStdio"},
		{"tokgrep_search", map[string]any{"pattern": "ServeStdio", "scope": ".", "limit": float64(1)}, "ServeStdio"},
		{"tokgrep_search", map[string]any{"pattern": "ServeStdio", "path": ".", "depth": float64(1)}, "ServeStdio"},
		{"tokgrep_batch", map[string]any{"patterns": []any{"ServeStdio", "toolSchemas"}, "cwd": ".", "budget": float64(1200)}, "ServeStdio"},
		{"tokgrep_batch", map[string]any{"patterns": []any{"ServeStdio"}, "repo": ".", "scope": true, "max_tokens": float64(1800)}, "func ServeStdio"},
		{"tokgrep_batch", map[string]any{"patterns": []any{"ServeStdio"}, "repo_root": ".", "max_results": float64(2), "context_lines": float64(1)}, "ServeStdio"},
		{"tokgrep_search", map[string]any{"q": "ServeStdio", "workdir": ".", "before_lines": float64(1), "after_lines": float64(2), "max_count": float64(2)}, "clampMCPBudget(0)"},
		{"tokgrep_scope", map[string]any{"file": "server.go", "line": float64(43)}, "func ServeStdio"},
		{"tokgrep_scope", map[string]any{"path": ".", "file": "server.go", "line": float64(43)}, "func ServeStdio"},
		{"tokgrep_scope", map[string]any{"file": "server.go", "pattern": "ServeStdio"}, "func ServeStdio"},
		{"tokgrep_scope", map[string]any{"file_path": "server.go", "symbol": "ServeStdio", "max_line_chars": float64(160)}, "func ServeStdio"},
		{"tokgrep_search", map[string]any{"pattern": "ServeStdio", "path": ".", "glob": "*.go", "ext": "go"}, "ServeStdio"},
		{"tokgrep_outline", map[string]any{"file_path": "server.go"}, "ServeStdio"},
		{"tokgrep_map", map[string]any{"cwd": ".", "depth": float64(1), "budget": float64(1000)}, "server.go"},
		{"tokgrep_mac", map[string]any{"in_dir": ".", "name": "server", "max_results": float64(5), "budget": float64(800)}, "server.go"},
		{"tokgrep_mac", map[string]any{"in_dir": ".", "query": "server", "name": true}, "server.go"},
	}
	for _, tc := range okCases {
		txt, isErr := callTool(tc.tool, tc.args)
		if isErr || !strings.Contains(txt, tc.want) {
			t.Fatalf("%s(%v) failed: isErr=%v txt=%q", tc.tool, tc.args, isErr, txt)
		}
	}

	errCases := []struct {
		tool string
		args map[string]any
	}{
		{"tokgrep_search", map[string]any{"pattern": "ServeStdio", "path": ".", "scope": "sub"}},
		{"tokgrep_search", map[string]any{"pattern": "ServeStdio", "path": ".", "Path": "."}},
		{"tokgrep_search", map[string]any{"pattern": "ServeStdio", "path": ".", "scope": float64(1)}},
		{"tokgrep_search", map[string]any{"pattern": "ServeStdio", "path": ".", "scope": true, "mode": "compact"}},
		{"tokgrep_search", map[string]any{"pattern": "ServeStdio", "path": ".", "budget": float64(500), "budget_tokens": float64(1200)}},
		{"tokgrep_scope", map[string]any{"file": "server.go", "slices": []any{"server.go:40-44"}}},
		{"tokgrep_scope", map[string]any{"file": "server.go", "line": nil, "slices": []any{"server.go:40-44"}}},
		{"tokgrep_mac", map[string]any{"in_dir": ".", "query": "a", "name": "b"}},
		{"tokgrep_map", map[string]any{"path": ".", "depth": float64(0)}},
		{"tokgrep_search", map[string]any{"pattern": "ServeStdio", "path": ".", "depth": float64(0)}},
		{"tokgrep_search", map[string]any{"pattern": "ServeStdio", "path": ".", "depth": float64(1 << 63)}},
		{"tokgrep_batch", map[string]any{"patterns": []any{"ServeStdio"}, "path": ".", "budget": float64(-1)}},
		{"tokgrep_batch", map[string]any{"patterns": []any{"ServeStdio"}, "path": ".", "repo": ".."}},
		{"tokgrep_batch", map[string]any{"patterns": []any{"ServeStdio"}, "path": ".", "scope": true, "mode": "compact"}},
		{"tokgrep_search", map[string]any{"pattern": "ServeStdio", "path": ".", "before_lines": float64(-1)}},
		{"tokgrep_search", map[string]any{"pattern": "ServeStdio", "path": ".", "context": float64(1), "context_lines": float64(2)}},
		{"tokgrep_search", map[string]any{"pattern": "ServeStdio", "path": ".", "glob": float64(123)}},
		{"tokgrep_outline", map[string]any{"path": "."}},
		{"tokgrep_map", map[string]any{"path": ".", "pattern": "ServeStdio"}},
	}
	for _, tc := range errCases {
		if txt, isErr := callTool(tc.tool, tc.args); !isErr {
			t.Fatalf("expected fail-closed error for %s(%v), got txt=%q", tc.tool, tc.args, txt)
		}
	}

	depthTmp := t.TempDir()
	_ = os.WriteFile(filepath.Join(depthTmp, "root.go"), []byte("package p\nfunc DepthNeedle() {}\n"), 0644)
	_ = os.MkdirAll(filepath.Join(depthTmp, "sub"), 0755)
	_ = os.WriteFile(filepath.Join(depthTmp, "sub", "deep.go"), []byte("package s\nfunc DepthNeedle() {}\n"), 0644)
	if txt, isErr := callTool("tokgrep_search", map[string]any{"pattern": "DepthNeedle", "path": depthTmp, "depth": float64(1)}); isErr || !strings.Contains(txt, "root.go") || strings.Contains(txt, "deep.go") {
		t.Fatalf("tokgrep_search depth=1 failed: isErr=%v txt=%q", isErr, txt)
	}
	if txt, isErr := callTool("tokgrep_map", map[string]any{"path": depthTmp, "depth": float64(1)}); isErr || !strings.Contains(txt, "root.go") || strings.Contains(txt, "deep.go") {
		t.Fatalf("tokgrep_map depth=1 failed: isErr=%v txt=%q", isErr, txt)
	}
}

func TestMCPMaxBudgetCeiling(t *testing.T) {
	t.Setenv("TOKGREP_NO_TELEMETRY", "1")
	t.Setenv("TOKGREP_MCP_MAX_BUDGET", "400")
	got, err := clampMCPBudget(12000)
	if err != nil || got != 400 {
		t.Fatalf("expected 400, got %d err=%v", got, err)
	}
	if gotSmall, err := clampMCPBudget(250); err != nil || gotSmall != 250 {
		t.Fatalf("expected 250, got %d err=%v", gotSmall, err)
	}
	if txt, isErr := callTool("tokgrep_search", map[string]any{"pattern": "ServeStdio", "path": ".", "budget_tokens": float64(12000)}); isErr || !strings.Contains(txt, "ServeStdio") {
		t.Fatalf("expected capped tokgrep_search to succeed, got isErr=%v txt=%q", isErr, txt)
	}
	for _, bad := range []string{"invalid", "0", "-1"} {
		t.Setenv("TOKGREP_MCP_MAX_BUDGET", bad)
		if _, err := clampMCPBudget(1200); err == nil {
			t.Fatalf("expected clampMCPBudget fail-closed error for %q", bad)
		}
		if err := ServeStdio(); err == nil {
			t.Fatalf("expected ServeStdio fail-closed startup error for %q", bad)
		}
		if _, isErr := callTool("tokgrep_search", map[string]any{"pattern": "ServeStdio", "path": "."}); !isErr {
			t.Fatalf("expected callTool fail-closed error for %q", bad)
		}
	}
}
