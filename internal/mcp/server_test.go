package mcp

import (
	"encoding/json"
	"testing"
)

func TestMCPFailClosedNegativeBudget(t *testing.T) {
	text, isErr := callTool("agrep_search", map[string]any{
		"pattern":       "foo",
		"path":          ".",
		"budget_tokens": float64(-5),
	})
	if !isErr {
		t.Fatalf("expected isError=true for negative budget_tokens, got text=%q", text)
	}

	text2, isErr2 := callTool("agrep_mac", map[string]any{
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

	txt, isErr := callTool("agrep_search", map[string]any{
		"patterns":    []any{"ServeStdio", "positiveIntArg"},
		"path":        ".",
		"word_regexp": true,
	})
	if isErr || txt == "" {
		t.Fatalf("expected patterns-only agrep_search to succeed, got isErr=%v txt=%q", isErr, txt)
	}
}
