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
| Context lines around matches (`-C`/`-A`/`-B`, `-m N`) | `tokgrep -C 3 -m 5 "<pat>" /abs/repo` | `tokgrep_search({"pattern": "...", "path": "/abs/repo", "before_lines": 2, "after_lines": 5})` |
| Full enclosing function/struct/class in 1 turn | `tokgrep -s "<pat>" /abs/repo` | `tokgrep_scope({"pattern": "...", "path": "/abs/repo"})` or `{"file": "a.go", "line": 42}` |
| Batch line-numbered slices or scope anchors in 1 call | `tokgrep slice a.py:55-66 b.ts:120` | `tokgrep_scope({"path": "/abs/repo", "slices": ["a.py:55-66", "b.ts:120"]})` |
| Single-pass multi-query audit (`-q`, not `-b`) | `tokgrep -q p1 -q p2 /abs/repo` | `tokgrep_batch({"patterns": ["p1", "p2"], "path": "/abs/repo"})` |
| File structural skeleton (`Lstart-Lend`) | `tokgrep outline /abs/file` | `tokgrep_outline({"path": "/abs/file"})` |
| Token-budgeted repo orientation (replaces `find -maxdepth`) | `tokgrep map /abs/repo --depth 2 -g '*.ts'` | `tokgrep_map({"path": "/abs/repo", "depth": 2, "globs": ["*.ts"]})` |
| Recent local files (Spotlight + fs fallback) | `tokgrep mac "<query>" --in /abs/dir --recent 15m` | `tokgrep_mac({"query": "...", "in_dir": "/abs/dir", "recent": "15m"})` |

## Rules
1. Always pass an explicit repository or subdirectory path (`Never walk /, C:\, or bare ~`).
2. Reach for `tokgrep -s` / `tokgrep_scope` when you need the body of a matched function, and use `tokgrep slice` / `tokgrep_scope(slices=['a.py:55-66', 'b.ts:120'])` to fetch multiple line-numbered ranges or enclosing-function anchors in 1 call instead of chaining `Read` or unnumbered `sed -n`.
3. Batch related audit patterns with `tokgrep -q ...` / `tokgrep_batch` in one turn rather than emitting sequential single-pattern searches (`-b` is `--budget`, never batch).
4. Never bypass to raw `rg`/`grep`/`find` or Windows PowerShell `Select-String`/`Get-ChildItem -Recurse`/`findstr` for `-C`/`-A`/`-B` context lines, `| head` truncation, or `find -maxdepth`: `tokgrep` natively supports `-C`/`-A`/`-B` (and MCP `context_lines`/`before_lines`/`after_lines`), `-m <N>` / `--max-count <N>` / `--limit <N>`, `--hidden` (`.jsonl`/`.log` and dotdirs), `--no-ignore`, `-v` (`"invert": true`), `-t<lang>`, positional globs (`dir\*.py`), and `tokgrep map --depth N -g '<glob>'` (`<=8` hits `<1KB` render in zero-banner micro format with `Lstart-Lend★` spans).
