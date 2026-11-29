# agrep - Token-Mindful, Scope-Aware Agent Search for macOS

`agrep` is a native Apple Silicon (`darwin/arm64`) Go search CLI and stdio MCP server designed empirically from a forensic audit of **3,295 real coding-agent sessions** (`315,624` tool calls, `705.6 MB` / `~176.4M` tokens of tool output).

## Empirical Design Drivers
From the transcript audit across Claude Code, Antigravity (Gemini), and Codex:
- **38.1%** of all tool calls and **34.9%** of all tool output (`~61.5M` tokens) were searches.
- **89.2%** of Claude shell searches (`87.9%` cross-harness) manually piped to `| head` / `tail` / `awk` / `cut`, and **24.6%** of Antigravity searches hit the `10 KB` hard truncation wall.
- **2.7x Search-to-Read amplification** in Antigravity (`22.5 MB` of immediate follow-up file reads after `8.3 MB` of searches).
- **77.4%** of searches occurred inside consecutive multi-turn search chains (up to `53` calls in a row).
- **89.1%** of zero-hit misses cross-harness (`89.4%` in Claude) triggered an immediate retry turn, frequently caused by macOS BSD `grep` dialect traps (`\|`, `\b`, `\s`) or `camelCase`/`snake_case` mismatches.

## Verified Historical Replay Results (53 live-repo queries)
- **98.1% fewer tokens** vs unbudgeted `rg` (`9,040 KB` -> `174 KB`, **52.0x smaller**), with **0% silent truncations**.
- **21.0% fewer output tokens** comparing single-turn `agrep -s` against historical multi-turn `Search + Read` chains while eliminating follow-up read turns.
- **664 ms p50** vs `rg` **706 ms p50** across the 53-query replay (`p90: 1005 ms` vs `rg 767 ms`; `max: 1903 ms` vs `rg 786 ms` on 52k-file monorepo multi-hit queries with AST/symbol extraction).
- **16/53 real historical queries recovered** where BSD `grep` (and `rg` on BRE `\|`) silently returned 0 hits.

## Build & Install
```bash
go test -race ./...
go build -ldflags="-s -w" -o ~/.local/bin/agrep ./cmd/agrep
```

## Usage
```bash
agrep <pattern> [path...]                 # Token-budgeted ranked search (default 1200 tok)
agrep -s <pattern> [path...]              # Scope mode: full enclosing func/class/section
agrep -q <p1> -q <p2> [path...]           # Single-pass multi-query batch (-e also supported)
agrep sym <name> [path...]                # Symbol definitions only
agrep outline <file...>                   # Structural skeleton with Lstart-Lend ranges
agrep map [path]                          # Token-budgeted repository map
agrep mac [query] [--recent 15m] [--in ~] # macOS Spotlight + auto fs fallback
agrep mcp                                 # Stdio MCP server
agrep stats                               # Cumulative token savings telemetry
```

Supports standard `grep` and `rg` muscle-memory flags out of the box (`-rn`, `-E`, `-w`, `-i`, `-F`, `-l`, `-c`, `-t py`, `-e pat`, `-C 3`, `-A 5`, `-B 2`, `--include`, `--exclude-dir`).

## MCP Registration
```json
{
  "mcpServers": {
    "agrep": {
      "command": "agrep",
      "args": ["mcp"]
    }
  }
}
```
