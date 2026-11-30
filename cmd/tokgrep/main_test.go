package main

import (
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
}
