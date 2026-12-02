package telemetry

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const HarnessTruncationBytes = 46080

type Event struct {
	Timestamp     string  `json:"ts"`
	OS            string  `json:"os,omitempty"`
	RepoID        string  `json:"repo_id,omitempty"`
	Command       string  `json:"cmd"`
	Mode          string  `json:"mode"`
	QueryCount    int     `json:"query_count,omitempty"`
	BudgetTokens  int     `json:"budget_tokens,omitempty"`
	FilesScanned  int     `json:"files_scanned,omitempty"`
	FilesMatched  int     `json:"files_matched"`
	TotalMatches  int     `json:"total_matches,omitempty"`
	RawGrepBytes  int     `json:"raw_bytes"`
	EmittedBytes  int     `json:"emitted_bytes"`
	SavedTokens   int     `json:"saved_tokens"`
	CappedSaved   int     `json:"capped_saved_tokens,omitempty"`
	ElapsedMs     float64 `json:"elapsed_ms"`
	UsedFallback  bool    `json:"fallback,omitempty"`
	FallbackStage string  `json:"fallback_stage,omitempty"`
}

var writeMu sync.Mutex

// AnonymizePath hashes the enclosing git repository root (or directory path) into an
// 8-hex-char identifier so subdirectory/single-file searches group under one repo_id.
func AnonymizePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	abs, err := filepath.Abs(filepath.Clean(trimmed))
	if err != nil {
		abs = filepath.Clean(trimmed)
	}
	root := canonicalRepoRoot(abs)
	sum := sha256.Sum256([]byte(root))
	return hex.EncodeToString(sum[:4])
}

func canonicalRepoRoot(abs string) string {
	cur := abs
	if fi, err := os.Stat(cur); err == nil && !fi.IsDir() {
		cur = filepath.Dir(cur)
	}
	probe := cur
	for depth := 0; depth < 16; depth++ {
		if _, err := os.Stat(filepath.Join(probe, ".git")); err == nil {
			return probe
		}
		parent := filepath.Dir(probe)
		if parent == probe || parent == "/" {
			break
		}
		probe = parent
	}
	return cur
}

func logPath() string {
	if custom := strings.TrimSpace(os.Getenv("TOKGREP_TELEMETRY_PATH")); custom != "" {
		return custom
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".cache", "tokgrep", "telemetry.jsonl")
}

func Record(ev Event) {
	if os.Getenv("TOKGREP_NO_TELEMETRY") == "1" {
		return
	}
	p := logPath()
	if p == "" {
		return
	}
	if ev.Timestamp == "" {
		ev.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	if ev.OS == "" {
		ev.OS = runtime.GOOS
	}
	if ev.FallbackStage != "" {
		ev.UsedFallback = true
	}
	if ev.RawGrepBytes > ev.EmittedBytes {
		ev.SavedTokens = (ev.RawGrepBytes - ev.EmittedBytes) / 4
	}
	cappedRaw := min(ev.RawGrepBytes, HarnessTruncationBytes)
	if cappedRaw > ev.EmittedBytes {
		ev.CappedSaved = (cappedRaw - ev.EmittedBytes) / 4
	}

	b, err := json.Marshal(ev)
	if err != nil {
		return
	}

	writeMu.Lock()
	defer writeMu.Unlock()
	_ = os.MkdirAll(filepath.Dir(p), 0755)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

func percentileInt(sorted []int, pct float64) int {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * pct)
	return sorted[idx]
}

func percentileFloat(sorted []float64, pct float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * pct)
	return sorted[idx]
}

func Summary() string {
	p := logPath()
	f, err := os.Open(p)
	if err != nil {
		return "No tokgrep telemetry recorded yet (" + p + ").\n"
	}
	defer f.Close()

	var count, fallbacks, rawTruncAvoided, emittedTrunc int
	var totalRaw, totalCappedRaw, totalEmitted, totalSavedTok, totalCappedSavedTok int64
	var totalMs float64
	var rawSizes, emitSizes []int
	var latencies []float64

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var ev Event
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		count++
		totalRaw += int64(ev.RawGrepBytes)
		capped := min(ev.RawGrepBytes, HarnessTruncationBytes)
		totalCappedRaw += int64(capped)
		totalEmitted += int64(ev.EmittedBytes)
		totalSavedTok += int64(ev.SavedTokens)
		if ev.CappedSaved > 0 {
			totalCappedSavedTok += int64(ev.CappedSaved)
		} else if capped > ev.EmittedBytes {
			totalCappedSavedTok += int64(capped-ev.EmittedBytes) / 4
		}
		if ev.RawGrepBytes > HarnessTruncationBytes {
			rawTruncAvoided++
		}
		if ev.EmittedBytes > HarnessTruncationBytes {
			emittedTrunc++
		}
		rawSizes = append(rawSizes, ev.RawGrepBytes)
		emitSizes = append(emitSizes, ev.EmittedBytes)
		if ev.ElapsedMs > 0 {
			totalMs += ev.ElapsedMs
			latencies = append(latencies, ev.ElapsedMs)
		}
		if ev.UsedFallback || ev.FallbackStage != "" {
			fallbacks++
		}
	}
	if count == 0 {
		return "No tokgrep telemetry events yet.\n"
	}

	sort.Ints(rawSizes)
	sort.Ints(emitSizes)
	sort.Float64s(latencies)

	avgMs := 0.0
	if len(latencies) > 0 {
		avgMs = totalMs / float64(len(latencies))
	}
	cappedPct := 0.0
	if totalCappedRaw > 0 && totalCappedRaw > totalEmitted {
		cappedPct = 100.0 * float64(totalCappedRaw-totalEmitted) / float64(totalCappedRaw)
	}

	return fmt.Sprintf(
		"# tokgrep telemetry (%d calls, p50 %.1fms / avg %.1fms)\n"+
			"  median / p90 size:   raw %d B / %d B -> emitted %d B / %d B\n"+
			"  capped (<=46KB) eq:  %.1f KB -> %.1f KB emitted (~%d prompt tok saved, %.1f%%)\n"+
			"  untruncated raw eq:  %.1f KB (~%d tok)\n"+
			"  >46KB truncations:   %d raw avoided -> %d emitted\n"+
			"  zero-hit recoveries: %d fallback saves\n",
		count, percentileFloat(latencies, 0.50), avgMs,
		percentileInt(rawSizes, 0.50), percentileInt(rawSizes, 0.90),
		percentileInt(emitSizes, 0.50), percentileInt(emitSizes, 0.90),
		float64(totalCappedRaw)/1024, float64(totalEmitted)/1024, totalCappedSavedTok, cappedPct,
		float64(totalRaw)/1024, totalSavedTok,
		rawTruncAvoided, emittedTrunc,
		fallbacks,
	)
}
