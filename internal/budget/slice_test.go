package budget_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kasempiternal/tokgrep/internal/budget"
	"github.com/kasempiternal/tokgrep/internal/engine"
)

func TestSliceParsingRangesAnchorsMergingAndFailClosed(t *testing.T) {
	tmp := t.TempDir()
	py := strings.Join([]string{
		"CONST_A = 1",
		"CONST_B = 2",
		"",
		"def helper(x):",
		"    y = x + 1",
		"    return y * 2",
		"",
		"def multiline_fn(",
		"    alpha: int,",
		"    beta: int,",
		") -> int:",
		"    total = alpha + beta",
		"    return total",
		"",
		"def runner():",
		"    return helper(3)",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(tmp, "mod.py"), []byte(py), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "bin.dat"), []byte("ab\x00cd"), 0644); err != nil {
		t.Fatal(err)
	}

	out, stats, err := budget.FormatSlices(
		[]string{"mod.py:L1-L2", "mod.py:5", "mod.py:15-16"},
		budget.SliceOptions{BaseDir: tmp, BudgetTokens: 2000},
	)
	if err != nil {
		t.Fatalf("FormatSlices failed: %v", err)
	}
	if stats.FilesRead != 1 || stats.RangesEmitted != 2 {
		t.Fatalf("expected 1 file and 2 merged ranges, got %+v\n%s", stats, out)
	}
	for _, want := range []string{"# tokgrep slice", "1 | CONST_A = 1", ">   5 |     y = x + 1", "16 |     return helper(3)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in slice output:\n%s", want, out)
		}
	}

	// Single-line anchor inside a multi-line Python signature must expand through the body
	mlOut, _, err := budget.FormatSlices([]string{"mod.py:8"}, budget.SliceOptions{BaseDir: tmp})
	if err != nil || !strings.Contains(mlOut, "L8-L13") || !strings.Contains(mlOut, "return total") {
		t.Fatalf("expected multi-line Python signature anchor to span L8-L13, got err=%v\n%s", err, mlOut)
	}

	for _, bad := range []string{
		"mod.py",
		"mod.py:0-2",
		"mod.py:5-3",
		"mod.py:99-100",
		"bin.dat:1-1",
		"../outside.py:1-2",
	} {
		if _, _, err := budget.FormatSlices([]string{bad}, budget.SliceOptions{BaseDir: tmp}); err == nil {
			t.Fatalf("expected error for invalid slice %q", bad)
		}
	}

	// Compact mode definition hit must include Lstart-Lend★ span
	res, err := engine.Search(engine.Options{
		Patterns: []string{"helper"},
		Paths:    []string{tmp},
		Mode:     engine.ModeCompact,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Force multi-line compact formatter (RawGrepBytes >= 1024 bypasses lean micro)
	res.RawGrepBytes = 2048
	compact := budget.FormatResult(res, engine.Options{Mode: engine.ModeCompact, BudgetTokens: 1200})
	if !strings.Contains(compact, "L4-6★:") {
		t.Fatalf("expected L4-6★ definition span in compact output, got:\n%s", compact)
	}
}
