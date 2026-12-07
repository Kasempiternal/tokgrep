package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIMuscleMemoryFlags(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "tokgrep")
	build := exec.Command("go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build failed: %v\n%s", err, string(out))
	}

	repoRoot := filepath.Clean("../..")
	cases := [][]string{
		{"-rn", "ServeStdio", repoRoot},
		{"-E", "-w", "-t", "go", "ServeStdio", repoRoot},
		{"-e", "ServeStdio", "-e", "SnippetWindow", "--no-heading", "--color=never", repoRoot},
		{"-C2", "ServeStdio", filepath.Join(repoRoot, "internal/mcp")},
		{"--include=*.go", "--exclude-dir=macos", "Search", repoRoot},
	}
	for _, args := range cases {
		cmd := exec.Command(bin, args...)
		cmd.Env = append(cmd.Environ(), "TOKGREP_NO_TELEMETRY=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("tokgrep %v failed: %v\n%s", args, err, string(out))
		}
		if !strings.HasPrefix(string(out), "# tokgrep ") {
			t.Fatalf("unexpected output for %v:\n%s", args, string(out))
		}
	}

	// Unknown flag must still fail closed with exit code 2
	bad := exec.Command(bin, "-z", "foo", repoRoot)
	if err := bad.Run(); err == nil {
		t.Fatalf("expected exit error for unknown -z flag")
	} else if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 2 {
		t.Fatalf("expected exit code 2, got %v", err)
	}

	verOut, err := exec.Command(bin, "-v").CombinedOutput()
	if err != nil || !strings.HasPrefix(string(verOut), "tokgrep "+version) {
		t.Fatalf("expected version %q from bare -v, got err=%v out=%q", version, err, string(verOut))
	}
	// Actionable hints for -p and repeated -s, plus --max-matches support
	if pOut, pErr := exec.Command(bin, "-p", repoRoot, "ServeStdio").CombinedOutput(); pErr == nil || !strings.Contains(string(pOut), "pass target paths positionally") {
		t.Fatalf("expected actionable -p hint, got err=%v out=%q", pErr, string(pOut))
	}
	if sOut, sErr := exec.Command(bin, "-s", "ServeStdio", "-s", "MissingPat", repoRoot).CombinedOutput(); sErr == nil || !strings.Contains(string(sOut), "-s -q") {
		t.Fatalf("expected actionable repeated -s hint, got err=%v out=%q", sErr, string(sOut))
	}
	mmCmd := exec.Command(bin, "--max-matches", "2", "func", filepath.Join(repoRoot, "internal/mcp"))
	mmCmd.Env = append(mmCmd.Environ(), "TOKGREP_NO_TELEMETRY=1")
	if mmOut, mmErr := mmCmd.CombinedOutput(); mmErr != nil || !strings.Contains(string(mmOut), "2 hits") && strings.Count(strings.TrimSpace(string(mmOut)), "\n") > 2 {
		t.Fatalf("expected --max-matches 2 to cap hits, got err=%v out=%q", mmErr, string(mmOut))
	}
	invFile := filepath.Join(t.TempDir(), "sample.txt")
	_ = os.WriteFile(invFile, []byte("alpha\nbeta\n"), 0644)
	invCmd := exec.Command(bin, "-v", "alpha", invFile)
	invCmd.Env = append(invCmd.Environ(), "TOKGREP_NO_TELEMETRY=1")
	invOut, err := invCmd.CombinedOutput()
	if err != nil || !strings.Contains(string(invOut), "beta") || strings.Contains(string(invOut), "alpha") {
		t.Fatalf("expected -v pattern file to invert match, got err=%v out=%q", err, string(invOut))
	}

	// Symlinked "*grep" binary name exposes matching MCP tool prefix while normalizing telemetry
	aliasBin := filepath.Join(t.TempDir(), "altgrep")
	if err := os.Symlink(bin, aliasBin); err != nil {
		t.Fatalf("symlink failed: %v", err)
	}
	telPath := filepath.Join(t.TempDir(), "telemetry.jsonl")
	mcpCmd := exec.Command(aliasBin, "mcp")
	mcpCmd.Env = append(mcpCmd.Environ(), "TOKGREP_TELEMETRY_PATH="+telPath, "TOKGREP_NO_TELEMETRY=0")
	mcpCmd.Stdin = strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n" +
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"altgrep_search","arguments":{"pattern":"ServeStdio","path":"` + repoRoot + `"}}}` + "\n",
	)
	mcpOut, err := mcpCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("altgrep mcp failed: %v\n%s", err, string(mcpOut))
	}
	if !strings.Contains(string(mcpOut), `"altgrep_search"`) || !strings.Contains(string(mcpOut), `"isError":false`) {
		t.Fatalf("unexpected altgrep mcp output:\n%s", string(mcpOut))
	}
	telRaw, err := os.ReadFile(telPath)
	if err != nil {
		t.Fatalf("expected telemetry file: %v", err)
	}
	if !strings.Contains(string(telRaw), `"cmd":"mcp:tokgrep_search"`) || !strings.Contains(string(telRaw), `"repo_id":`) {
		t.Fatalf("expected normalized mcp:tokgrep_search telemetry, got:\n%s", string(telRaw))
	}
}
