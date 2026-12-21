package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCLIMuscleMemoryFlags(t *testing.T) {
	exeExt := ""
	if runtime.GOOS == "windows" {
		exeExt = ".exe"
	}
	bin := filepath.Join(t.TempDir(), "tokgrep"+exeExt)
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
	runCLI := func(args ...string) string {
		c := exec.Command(bin, args...)
		c.Env = append(c.Environ(), "TOKGREP_NO_TELEMETRY=1")
		o, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("tokgrep %v failed: %v\n%s", args, err, string(o))
		}
		return string(o)
	}

	// -p/--path explicit target paths (search, --path=, batch, multi -p, literal "map" pattern, and fail-closed errors)
	if pOut := runCLI("-p", repoRoot, "ServeStdio"); !strings.Contains(pOut, "ServeStdio") {
		t.Fatalf("expected -p <dir> <pat> to match ServeStdio, got:\n%s", pOut)
	}
	if pEqOut := runCLI("--path="+filepath.Join(repoRoot, "internal/mcp"), "ServeStdio"); !strings.Contains(pEqOut, "ServeStdio") {
		t.Fatalf("expected --path=<dir> <pat> to match ServeStdio, got:\n%s", pEqOut)
	}
	if bpOut := runCLI("batch", "-p", filepath.Join(repoRoot, "internal/mcp"), "-q", "ServeStdio", "-q", "toolSchemas"); !strings.Contains(bpOut, "ServeStdio") || !strings.Contains(bpOut, "toolSchemas") {
		t.Fatalf("expected batch -p <dir> -q ... to match both patterns, got:\n%s", bpOut)
	}
	if pbOut := runCLI("-p", filepath.Join(repoRoot, "internal/mcp"), "batch", "-q", "ServeStdio", "-q", "toolSchemas"); !strings.Contains(pbOut, "ServeStdio") || !strings.Contains(pbOut, "toolSchemas") || strings.Contains(pbOut, "tokgrep warn:") {
		t.Fatalf("expected -p <dir> batch -q ... to run cleanly without missing-path warning, got:\n%s", pbOut)
	}
	if missPatErr := exec.Command(bin, "-p", repoRoot).Run(); missPatErr == nil {
		t.Fatalf("expected exit error for -p without pattern")
	} else if ee, ok := missPatErr.(*exec.ExitError); !ok || ee.ExitCode() != 2 {
		t.Fatalf("expected exit code 2 for -p without pattern, got %v", missPatErr)
	}
	if emptyPathErr := exec.Command(bin, "-p", "", "ServeStdio").Run(); emptyPathErr == nil {
		t.Fatalf("expected exit error for empty -p value")
	} else if ee, ok := emptyPathErr.(*exec.ExitError); !ok || ee.ExitCode() != 2 {
		t.Fatalf("expected exit code 2 for empty -p value, got %v", emptyPathErr)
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
	aliasBin := filepath.Join(t.TempDir(), "altgrep"+exeExt)
	if err := os.Symlink(bin, aliasBin); err != nil {
		if runtime.GOOS != "windows" {
			t.Fatalf("symlink failed: %v", err)
		}
		rawBin, rerr := os.ReadFile(bin)
		if rerr != nil {
			t.Fatalf("read bin for windows alias copy failed: %v", rerr)
		}
		if werr := os.WriteFile(aliasBin, rawBin, 0755); werr != nil {
			t.Fatalf("write windows alias bin failed: %v", werr)
		}
	}
	telPath := filepath.Join(t.TempDir(), "telemetry.jsonl")
	mcpCmd := exec.Command(aliasBin, "mcp")
	mcpCmd.Env = append(mcpCmd.Environ(), "TOKGREP_TELEMETRY_PATH="+telPath, "TOKGREP_NO_TELEMETRY=0")
	mcpCmd.Stdin = strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n" +
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"altgrep_search","arguments":{"pattern":"ServeStdio","path":"` + filepath.ToSlash(repoRoot) + `"}}}` + "\n",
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

	// v1.5.0 CLI ergonomic flags: map --depth/-d/-p, --no-ignore, --max-lines, --files-only, search subcommand, mac --in-dir
	tmp := t.TempDir()
	_ = os.WriteFile(filepath.Join(tmp, ".gitignore"), []byte("ignored.go\n"), 0644)
	_ = os.WriteFile(filepath.Join(tmp, "root.go"), []byte("package p\nfunc RootHit() {}\n"), 0644)
	_ = os.WriteFile(filepath.Join(tmp, "ignored.go"), []byte("package p\nfunc IgnoredHit() {}\n"), 0644)
	_ = os.MkdirAll(filepath.Join(tmp, "sub", "deep"), 0755)
	_ = os.WriteFile(filepath.Join(tmp, "sub", "deep", "nested.go"), []byte("package d\nfunc DeepHit() {}\n"), 0644)

	if mOut := runCLI("map", "--depth", "1", "-p", tmp); !strings.Contains(mOut, "root.go") || strings.Contains(mOut, "nested.go") {
		t.Fatalf("map --depth 1 -p failed:\n%s", mOut)
	}
	if mOut2 := runCLI("map", "-d", "1", tmp); strings.Contains(mOut2, "nested.go") {
		t.Fatalf("map -d 1 leaked deep file:\n%s", mOut2)
	}
	if niOut := runCLI("--no-ignore", "IgnoredHit", tmp); !strings.Contains(niOut, "ignored.go") {
		t.Fatalf("--no-ignore missed gitignored file:\n%s", niOut)
	}
	if foOut := runCLI("search", "--files-only", "--max-lines", "1", "Hit", tmp); !strings.Contains(foOut, "1 hits") {
		t.Fatalf("search --files-only --max-lines failed:\n%s", foOut)
	}
	if srOut := runCLI("search", "RootHit", tmp); !strings.Contains(srOut, "root.go") {
		t.Fatalf("tokgrep search <pattern> <path> failed:\n%s", srOut)
	}
	if mpOut := runCLI("-p", filepath.Join(tmp, "sub"), "-p", filepath.Join(tmp, "root.go"), "Hit"); !strings.Contains(mpOut, "root.go") || !strings.Contains(mpOut, "nested.go") {
		t.Fatalf("multi -p failed:\n%s", mpOut)
	}
	_ = os.WriteFile(filepath.Join(tmp, "dict.go"), []byte("package p\nvar m = map[string]int{}\n"), 0644)
	if litMapOut := runCLI("-p", tmp, "map"); !strings.Contains(litMapOut, "dict.go") {
		t.Fatalf("-p <dir> map should search literal 'map', got:\n%s", litMapOut)
	}
	if macOut := runCLI("mac", "root", "--in-dir", tmp, "--limit", "5"); !strings.Contains(macOut, "root.go") {
		t.Fatalf("mac --in-dir failed:\n%s", macOut)
	}
	if macPOut := runCLI("mac", "root", "-p", tmp, "--limit", "5"); !strings.Contains(macPOut, "root.go") {
		t.Fatalf("mac -p failed:\n%s", macPOut)
	}
	if outP := runCLI("outline", "-p", filepath.Join(tmp, "root.go")); !strings.Contains(outP, "RootHit") {
		t.Fatalf("outline -p failed:\n%s", outP)
	}

	// CLI tilde expansion on --path=~/... across search, map, and slice (using isolated HOME)
	runWithHome := func(home string, args ...string) string {
		c := exec.Command(bin, args...)
		c.Env = append(c.Environ(), "TOKGREP_NO_TELEMETRY=1", "HOME="+home, "USERPROFILE="+home)
		o, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("tokgrep %v (HOME=%s) failed: %v\n%s", args, home, err, string(o))
		}
		return string(o)
	}
	if tSearch := runWithHome(tmp, "--path=~/sub", "DeepHit"); !strings.Contains(tSearch, "nested.go") {
		t.Fatalf("--path=~/sub search failed:\n%s", tSearch)
	}
	if tMap := runWithHome(tmp, "map", "--path=~/sub"); !strings.Contains(tMap, "nested.go") {
		t.Fatalf("map --path=~/sub failed:\n%s", tMap)
	}
	if tSlice := runWithHome(tmp, "slice", "-p", "~/sub", "deep/nested.go:1-2"); !strings.Contains(tSlice, "DeepHit") {
		t.Fatalf("slice -p ~/sub failed:\n%s", tSlice)
	}

	// v1.5.1 CLI muscle-memory: -m <N> / -m<N> / --max-count, clustered -rnC2 / -nA2, and actionable fail-closed hints
	_ = os.WriteFile(filepath.Join(tmp, "many.txt"), []byte("alpha 1\nalpha 2\nalpha 3\nalpha 4\n"), 0644)
	if m1 := runCLI("-m", "1", "alpha", filepath.Join(tmp, "many.txt")); !strings.Contains(m1, "+3 more in file") {
		t.Fatalf("expected -m 1 to cap micro-sized file to 1 hit, got:\n%s", m1)
	}
	if m1c := runCLI("-m1", "alpha", filepath.Join(tmp, "many.txt")); !strings.Contains(m1c, "+3 more in file") {
		t.Fatalf("expected -m1 to cap micro-sized file to 1 hit, got:\n%s", m1c)
	}
	if mc := runCLI("--max-count", "2", "alpha", filepath.Join(tmp, "many.txt")); !strings.Contains(mc, "+2 more in file") {
		t.Fatalf("expected --max-count 2 to cap to 2 hits, got:\n%s", mc)
	}
	if ctxOut := runCLI("-rnC1", "alpha 2", filepath.Join(tmp, "many.txt")); !strings.Contains(ctxOut, "alpha 1") || !strings.Contains(ctxOut, "alpha 3") {
		t.Fatalf("expected -rnC1 to include before/after context, got:\n%s", ctxOut)
	}
	if aftOut := runCLI("-nA2", "alpha 1", filepath.Join(tmp, "many.txt")); !strings.Contains(aftOut, "alpha 3") || strings.Contains(aftOut, "alpha 4") {
		t.Fatalf("expected -nA2 to include 2 lines after match, got:\n%s", aftOut)
	}
	if tpyOut := runCLI("-tgo", "RootHit", tmp); !strings.Contains(tpyOut, "root.go") {
		t.Fatalf("expected attached -tgo flag to work, got:\n%s", tpyOut)
	}
	if globOut := runCLI("RootHit", filepath.Join(tmp, "*.go")); !strings.Contains(globOut, "root.go") {
		t.Fatalf("expected positional wildcard path expansion to work, got:\n%s", globOut)
	}
	failHints := []struct {
		args []string
		want string
	}{
		{[]string{"-m", "0", "ServeStdio", repoRoot}, "positive integer"},
		{[]string{"--mode", "30", "ServeStdio", repoRoot}, "invalid --mode"},
		{[]string{"-b", "pat1|pat2", repoRoot}, "-q"},
		{[]string{"-d", "2", "ServeStdio", repoRoot}, "--depth"},
		{[]string{"--map", repoRoot}, "tokgrep map"},
		{[]string{"outline", tmp}, "tokgrep map"},
	}
	for _, tc := range failHints {
		c := exec.Command(bin, tc.args...)
		c.Env = append(c.Environ(), "TOKGREP_NO_TELEMETRY=1")
		o, err := c.CombinedOutput()
		if err == nil || !strings.Contains(string(o), tc.want) {
			t.Fatalf("expected fail-closed %q for %v, got err=%v out=%q", tc.want, tc.args, err, string(o))
		}
	}
}
