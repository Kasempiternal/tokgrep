package telemetry

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type Event struct {
	Timestamp     string  `json:"ts"`
	Command       string  `json:"cmd"`
	Mode          string  `json:"mode"`
	RawGrepBytes  int     `json:"raw_bytes"`
	EmittedBytes  int     `json:"emitted_bytes"`
	SavedTokens   int     `json:"saved_tokens"`
	ElapsedMs     float64 `json:"elapsed_ms"`
	FilesMatched  int     `json:"files_matched"`
	UsedFallback  bool    `json:"fallback,omitempty"`
}

func logPath() string {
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
	_ = os.MkdirAll(filepath.Dir(p), 0755)
	if ev.Timestamp == "" {
		ev.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	if ev.RawGrepBytes > ev.EmittedBytes {
		ev.SavedTokens = (ev.RawGrepBytes - ev.EmittedBytes) / 4
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

func Summary() string {
	p := logPath()
	f, err := os.Open(p)
	if err != nil {
		return "No tokgrep telemetry recorded yet (" + p + ").\n"
	}
	defer f.Close()

	var count, fallbacks int
	var totalRaw, totalEmitted, totalSavedTok int64
	var totalMs float64

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var ev Event
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		count++
		totalRaw += int64(ev.RawGrepBytes)
		totalEmitted += int64(ev.EmittedBytes)
		totalSavedTok += int64(ev.SavedTokens)
		totalMs += ev.ElapsedMs
		if ev.UsedFallback {
			fallbacks++
		}
	}
	if count == 0 {
		return "No tokgrep telemetry events yet.\n"
	}
	pct := 0.0
	if totalRaw > 0 {
		pct = 100.0 * float64(totalRaw-totalEmitted) / float64(totalRaw)
	}
	return fmt.Sprintf(
		"# tokgrep telemetry (%d calls, avg %.1fms)\n  raw grep equiv: %.1f KB (~%d tok)\n  tokgrep emitted:  %.1f KB (~%d tok)\n  tokens saved:   ~%d tok (%.1f%% reduction)\n  zero-hit saves: %d fallback recoveries\n",
		count, totalMs/float64(count),
		float64(totalRaw)/1024, totalRaw/4,
		float64(totalEmitted)/1024, totalEmitted/4,
		totalSavedTok, pct, fallbacks,
	)
}
