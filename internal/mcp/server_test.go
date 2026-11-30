package mcp

import (
	"encoding/json"
	"testing"
)

func TestMCPFailClosedNegativeBudget(t *testing.T) {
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

	// 3. Accidental root "/" walk must refuse immediately (<1ms) instead of timing out after 3m0s
	txtRoot, isErrRoot := callTool("tokgrep_search", map[string]any{
		"pattern": "ServeStdio",
		"path":    "/",
	})
	if !isErrRoot {
		t.Fatalf("expected path=\"/\" without allow_root to fail closed, got txt=%q", txtRoot)
	}
}
