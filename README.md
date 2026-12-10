# `tokgrep` — Token-Budgeted, Scope-Aware Search Engine for AI Coding Agents

[![CI](https://github.com/Kasempiternal/tokgrep/actions/workflows/ci.yml/badge.svg)](https://github.com/Kasempiternal/tokgrep/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-emerald.svg)](LICENSE)
[![DOI](https://zenodo.org/badge/DOI/10.5281/zenodo.24691485.svg)](https://doi.org/10.5281/zenodo.24691485)

`tokgrep` is a zero-dependency (`CGO_ENABLED=0` Go) search CLI and stdio MCP server designed around the **Agent-Computer Interface (ACI)** constraints of AI coding agents across macOS, Linux, and Windows.

Read the accompanying technical paper: [`paper/tokgrep-preprint.pdf`](paper/tokgrep-preprint.pdf) (arXiv-ready LaTeX source in [`paper/main.tex`](paper/main.tex)).

---

## Why `tokgrep` Exists (3,295-Session Empirical Study)

An audit of **3,295 real coding-agent sessions** (`315,624` tool calls, `705.6 MB` / `~176.4M` tokens of tool output across Claude Code, Codex, and Gemini CLI/IDE) revealed that POSIX search tools (`grep`, `find`, `rg`) are a primary driver of agent quota waste and multi-turn latency:

- **38.1%** of all tool calls and **34.9%** of tool output (`~61.5M` tokens) were search operations.
- **87.9%** of cross-harness shell searches required manual defensive piping (`| head`, `| tail`, `| awk`, `| cut`), while **20.0%–24.6%** of raw local searches hit silent output truncation walls.
- **89.1%** of zero-hit searches triggered immediate retry turns—frequently caused by macOS BSD `grep` dialect mismatches (`|`, `-P`) or `camelCase`/`snake_case` queries.
- Across `197` detailed billing traces (`11,121` turns, `2.665B` context tokens), each local search had a mean of **38.5 remaining turns** in the epoch, compounding unbudgeted search bloat across every subsequent LLM turn.

---

## Key Measured Results

1. **Historical 53-Query Live Replay:**
   - **98.1% fewer output tokens** vs. unbudgeted `rg` (`9,040 KB` → `174 KB`, **52.0x smaller**, `0%` silent truncations).
   - **16/53 broken BSD `grep` queries recovered** automatically.
2. **Controlled Cross-Repo Benchmarks (`W1–W7` on Production Repositories A & B):**
   - **4.6x–55.9x faster** than `grep -rn --exclude-dir` (`17.4ms–88.5ms` via MCP vs. `315.9ms–1,996.0ms`; raw unexcluded `grep` timed out `>4,000ms`).
   - **3.5x faster** than `5x rg` on multi-query review batches (`35.7ms` / `0` process spawns vs. `125.3ms` / `5` spawns).
   - **98.5% token compression** on a `7,261`-line source file outline (`1,478` tokens vs. `100,620` tokens full read).
3. **Blackboxed Sandboxed 1v1 Agent Benchmark (`v1.3` / `v1.4`, Identical Frontier Model & Harness, Counterbalanced Across 2 Production Repos):**
   - **Cross-Stack Feature Implementation (`3,417`-file TS/Python monorepo):** Both arms passed `60/60` automated checks (`7/7` hidden ground-truth tests; `98/100` vs `99/100` blinded judge). `tokgrep` cut total context by **-26.1%** (`783K` vs `1,059K`), cut pre-edit exploration payload by **-59.3%**, eliminated Control's `26.4 KB` disk spillover, amortized MCP schema overhead by **Turn 4**, and cut warm-normalized cost by **-19.0%** (`$0.73` vs `$0.90`).
   - **6-Question Cross-Stack Audit (same `3,417`-file monorepo):** `tokgrep v1.4.0` (lean MCP schemas + `Lstart-Lend★` definition spans + multi-slice `tokgrep_scope`) beat Control on every axis: **98/100** vs **95/100** blinded factual audit (**10/10** vs **7/10** line citations), **-62.1%** API round-trips (`11` vs `29`), **-62.1%** total context (`465K` vs `1,227K`), **-38.9%** wall-clock time (`90.9s` vs `148.7s`), **10.0x** faster local tool I/O (`250ms` vs `2,502ms`), **-97.4%** `Read` bytes vs `v1.3.0` (`1.9 KB` vs `74.6 KB`), and **-29.4%** warm-normalized cost (`$0.75` vs `$1.06`).
   - **5-Question Swift Audit (`439`-file Swift app incl. `7,261`-line state module):** `tokgrep v1.4.0` scored **100/100** (`0` errors, `10/10` citations) vs Control **95/100**, while running **-20.3%** faster (`86.6s` vs `108.6s`), cutting read bytes **-52.5%**, and cutting warm-normalized cost **-14.3%** (`$0.53` vs `$0.62`).
4. **Live Multi-Agent Code Review A/B (`n=4` `tokgrep` vs. `n=3` raw `rg`/`bash`):**
   - **-48.4%** uncached fresh `input_tokens` (`554K` → `286K` per subagent)
   - **-24.0%** total context tokens (`4.18M` → `3.18M`)
   - **-37.6%** steps to completion (`107.0` → `66.8`)
   - **-84.9%** truncation events (`5.3` → `0.8`)
   - **1,192 live production invocations across 58+ repositories:** `19.4ms` median latency, **0 / 1,192** outputs `>46KB` (`78` raw `>46KB` overflows avoided), `5.2x` `p90` byte compression, and `36` automatic zero-hit dialect/casing recoveries (works standalone via CLI/MCP or inside programmatic "Code Mode" sandboxes).

---

## Install

```bash
go install github.com/kasempiternal/tokgrep/cmd/tokgrep@latest
```

Or build from source:

```bash
git clone https://github.com/Kasempiternal/tokgrep.git
cd tokgrep
make install   # installs ~/.local/bin/tokgrep (and ad-hoc signs on macOS)
```

---

## Quickstart CLI

```bash
tokgrep <pattern> [path...]                 # Token-budgeted ranked search with Lstart-Lend★ spans (default 1200 tok)
tokgrep -s <pattern> [path...]              # Scope mode: complete enclosing func/class/section in 1 turn
tokgrep -q <p1> -q <p2> ... [path...]       # Single-pass multi-query batch search (-e also supported)
tokgrep slice <file:start-end|file:line>... # Batch line-numbered slices or enclosing-function anchors in 1 call
tokgrep sym <name> [path...]                # Symbol definitions ranked first
tokgrep outline <file...>                   # Structural skeleton with Lstart-Lend ranges
tokgrep map [path] [--depth N]              # Token-budgeted repository architecture map
tokgrep mac [query] [--in <dir>] [--recent 15m]  # macOS Spotlight + cross-platform bounded fs walk
tokgrep mcp                                 # Stdio JSON-RPC MCP server
tokgrep stats                               # Cumulative token savings telemetry
```

Supports standard `grep` and `rg` muscle-memory flags (`-rn`, `-E`, `-w`, `-i`, `-F`, `-v`, `-l`, `-c`, `-t py`, `-e pat`, `-p <path>`, `-C 3`, `-A 5`, `-B 2`, `--depth N`, `--max-lines N`, `--files-only`, `--no-ignore`, `--hidden`, `--include`, `--exclude-dir`), explicit `search`/`batch` subcommands, and streaming FIFOs / process substitutions.

---

## MCP Setup (Zero-Fork Stdio Server)

Register `tokgrep mcp` once in your coding agent harness ([pre-built templates](integrations/)):

```json
{
  "mcpServers": {
    "tokgrep": {
      "command": "tokgrep",
      "args": ["mcp"]
    }
  }
}
```

Ready-to-use integrations are included for:
- [Claude Code](integrations/claude-code/mcp.json)
- [Cursor](integrations/cursor/mcp.json)
- [Codex CLI](integrations/codex/config.toml)
- [Antigravity (`mcp_config.json` & `SKILL.md`)](integrations/antigravity/)

Exposes 6 lean, strict schema-validated MCP tools (`~3.6 KB` total schema): `tokgrep_search` (with `depth`), `tokgrep_scope` (pattern scopes, `file`+`line`, or batched line-numbered `slices: ["file:start-end", "file:line"]`), `tokgrep_batch`, `tokgrep_outline`, `tokgrep_map` (with `depth`), and `tokgrep_mac`. Automatically expands `~`, prints `Lstart-Lend★` spans on definition hits, handles multi-line Python signatures, supports `hidden: true` (including `.jsonl`/`.log` session logs) and `invert: true` (`-v`), normalizes common alias keys (`dir`/`cwd`, `pat`/`queries`, `budget`, `limit`), blocks accidental root `/` and bare `$HOME` walks in `<1ms`, and skips cloud-synced placeholder folders.

---

## Architecture

- **`internal/ignore`**: Fast walker skipping VCS, build artifacts, lockfiles, and cloud-storage mounts (`CloudStorage`, `Library`, `.Trash`, `node_modules`, `.build`, `DerivedData`) while guarding against accidental root `/` and bare `$HOME` traversal.
- **`internal/lang` & `internal/engine`**: Pure Go symbol/scope boundary extraction (`Go`, `Swift`, `TypeScript/JavaScript`, `Python`, `Rust`, `C/C++`, `Markdown`), definition-first salience scoring, POSIX BRE alternation normalization (`|`), and 5-stage automatic zero-hit recovery (`camelCase` ↔ `snake_case`, case-insensitive, filename match, token co-occurrence, and bounded edit-distance symbol suggestions).
- **`internal/budget`**: Hard deterministic token-budget packer ensuring outputs never exceed agent truncation limits while collapsing 1–3 hit micro-queries (`<512B`) into single-line output with zero banner overhead.
- **`internal/mcp`**: Zero-fork stdio JSON-RPC server rejecting malformed/unknown arguments fail-closed.
- **`internal/macos`**: Native `mdfind` Spotlight queries on macOS with bounded cross-platform filesystem fallback when `--in <dir>` is passed on Linux, Windows, or Spotlight-excluded paths.

---

## Reproduce Benchmarks & Run Full Checks

```bash
make bench   # runs 5-iteration CLI + MCP comparison on any repo (--repo /path/to/repo)
make check   # go vet, go test -race ./..., 5-OS cross-builds, and scripts/oss_audit.py
python3 benchmarks/bench_1v1_agent.py --repo /path/to/repo --prompt "..."  # blackboxed Claude Code 1v1
```

---

## Citation

If you reference `tokgrep` or the empirical search-interface findings in research or engineering reports:

```bibtex
@misc{cristobal2026tokgrep,
  title  = {tokgrep: Token-Budgeted, Scope-Aware Search for Coding Agents},
  author = {Izotz Cristobal Mota},
  year   = {2026},
  doi    = {10.5281/zenodo.24691485},
  url    = {https://github.com/Kasempiternal/tokgrep}
}
```

## License

[MIT](LICENSE)
