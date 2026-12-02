package telemetry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTelemetryRecordAnonymizeAndSummary(t *testing.T) {
	tmpFile := filepath.Join(t.TempDir(), "telemetry.jsonl")
	t.Setenv("TOKGREP_TELEMETRY_PATH", tmpFile)
	t.Setenv("TOKGREP_NO_TELEMETRY", "")

	secretPath := filepath.Join(t.TempDir(), "super_secret_repo_name")
	_ = os.MkdirAll(filepath.Join(secretPath, ".git"), 0755)
	subFile := filepath.Join(secretPath, "internal", "pkg", "handler.go")
	_ = os.MkdirAll(filepath.Dir(subFile), 0755)
	_ = os.WriteFile(subFile, []byte("package pkg\n"), 0644)
	repoID := AnonymizePath(secretPath)
	if len(repoID) != 8 || strings.Contains(repoID, "secret") || AnonymizePath(subFile) != repoID {
		t.Fatalf("expected consistent 8-char repo digest across repo root and subfiles, got %q vs %q", repoID, AnonymizePath(subFile))
	}

	Record(Event{
		RepoID:        repoID,
		Command:       "mcp:tokgrep_search",
		Mode:          "compact",
		QueryCount:    2,
		BudgetTokens:  1200,
		FilesScanned:  120,
		FilesMatched:  14,
		TotalMatches:  85,
		RawGrepBytes:  120000,
		EmittedBytes:  4200,
		ElapsedMs:     18.4,
		FallbackStage: "identifier_case_style",
	})

	// Verify TOKGREP_NO_TELEMETRY=1 suppresses writes
	t.Setenv("TOKGREP_NO_TELEMETRY", "1")
	Record(Event{
		Command:      "cli:search",
		Mode:         "compact",
		RawGrepBytes: 5000,
		EmittedBytes: 1000,
		ElapsedMs:    5.0,
	})
	t.Setenv("TOKGREP_NO_TELEMETRY", "")

	raw, err := os.ReadFile(tmpFile)
	if err != nil {
		t.Fatalf("failed reading telemetry file: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected exactly 1 recorded event, got %d", len(lines))
	}

	var got Event
	if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
		t.Fatalf("invalid jsonl event: %v", err)
	}
	if !got.UsedFallback || got.FallbackStage != "identifier_case_style" || got.OS == "" {
		t.Fatalf("unexpected event metadata: %+v", got)
	}
	expectedCapped := (HarnessTruncationBytes - 4200) / 4
	if got.CappedSaved != expectedCapped {
		t.Fatalf("expected CappedSaved=%d, got %d", expectedCapped, got.CappedSaved)
	}

	sum := Summary()
	if !strings.Contains(sum, "1 calls") || !strings.Contains(sum, "1 raw avoided -> 0 emitted") || !strings.Contains(sum, "1 fallback saves") {
		t.Fatalf("unexpected summary output:\n%s", sum)
	}
}
