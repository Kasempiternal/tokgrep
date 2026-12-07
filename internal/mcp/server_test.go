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
		"slices": []any{"server.go:40-44", "server.go:189"},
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

	rawSchemas, err := json.Marshal(toolSchemas())
	if err != nil {
		t.Fatal(err)
	}
	if len(rawSchemas) > 3800 {
		t.Fatalf("MCP toolSchemas regressed above lean budget: %d bytes (limit 3800)", len(rawSchemas))
	}
}
