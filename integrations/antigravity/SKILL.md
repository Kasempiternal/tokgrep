---
name: tokgrep
description: Token-budgeted, scope-aware code & disk search (CLI + MCP). Use instead of raw grep/rg/find pipes on local repositories to eliminate >46KB truncation blind spots, Search->Read token blowups, BSD grep dialect traps, and multi-turn search chains.
---

# `tokgrep` Search Workflow

Prefer `tokgrep` over standalone `grep`, `rg`, or `find` whenever inspecting local codebases. Keep raw `grep`/`rg` only for stdout filtering (`cmd | grep ...`) or remote cluster commands (`ssh`, `kubectl`, `docker`).

## Core Commands & MCP Tools

| Goal | CLI | MCP Tool (`ServerName: tokgrep`) |
|---|---|---|
| Ranked symbol-tagged search (`Lstart-Lend★` spans) | `tokgrep "<pat>" /abs/repo` | `tokgrep_search({"pattern": "...", "path": "/abs/repo"})` |
| Full enclosing function/struct/class in 1 turn | `tokgrep -s "<pat>" /abs/repo` | `tokgrep_scope({"pattern": "...", "path": "/abs/repo"})` |
| Batch line-numbered slices or scope anchors in 1 call | `tokgrep slice a.py:55-66 b.ts:120` | `tokgrep_scope({"path": "/abs/repo", "slices": ["a.py:55-66", "b.ts:120"]})` |
| Single-pass multi-query audit | `tokgrep -q p1 -q p2 /abs/repo` | `tokgrep_batch({"patterns": ["p1", "p2"], "path": "/abs/repo"})` |
| File structural skeleton (`Lstart-Lend`) | `tokgrep outline /abs/file` | `tokgrep_outline({"path": "/abs/file"})` |
| Token-budgeted repo orientation | `tokgrep map /abs/repo` | `tokgrep_map({"path": "/abs/repo"})` |
| Recent local files (Spotlight + fs fallback) | `tokgrep mac "<query>" --in /abs/dir --recent 15m` | `tokgrep_mac({"query": "...", "in_dir": "/abs/dir", "recent": "15m"})` |

## Rules
1. Always pass an explicit repository or subdirectory path (`Never walk / or bare ~`).
2. Reach for `tokgrep -s` / `tokgrep_scope` when you need the body of a matched function, and use `tokgrep slice` / `tokgrep_scope(slices=['a.py:55-66', 'b.ts:120'])` to fetch multiple line-numbered ranges or enclosing-function anchors in 1 call instead of chaining `Read` or unnumbered `sed -n`.
3. Batch related audit patterns with `tokgrep -q ...` / `tokgrep_batch` in one turn rather than emitting sequential single-pattern searches.
4. Pass `--hidden` / `"hidden": true` when searching `.jsonl`/`.log` transcripts or dot-directories, and `-v` / `"invert": true` for inverted line matching.
