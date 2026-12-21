# `tokgrep`: Token-Budgeted, Scope-Aware Search Engine for AI Coding Agents

[![CI](https://github.com/Kasempiternal/tokgrep/actions/workflows/ci.yml/badge.svg)](https://github.com/Kasempiternal/tokgrep/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-emerald.svg)](LICENSE)
[![DOI](https://zenodo.org/badge/DOI/10.5281/zenodo.24691484.svg)](https://doi.org/10.5281/zenodo.24691484)

`tokgrep` is a zero-dependency (`CGO_ENABLED=0` Go) search CLI and stdio MCP server designed around the **Agent-Computer Interface (ACI)** constraints of AI coding agents across macOS, Linux, and Windows.

Read the accompanying technical paper: [`paper/tokgrep-preprint.pdf`](paper/tokgrep-preprint.pdf) (arXiv-ready LaTeX source in [`paper/main.tex`](paper/main.tex)).

---

## Why `tokgrep` Exists (3,295-Session Empirical Study)

An audit of **3,295 real coding-agent sessions** (`315,624` tool calls, `705.6 MB` / `~176.4M` tokens of tool output across Claude Code, Codex, and Gemini CLI/IDE) revealed that POSIX search tools (`grep`, `find`, `rg`) are a primary driver of agent quota waste and multi-turn latency:

- **38.1%** of all tool calls and **34.9%** of tool output (`~61.5M` tokens) were search operations.
- **87.9%** of cross-harness shell searches used manual defensive piping (`| head`, `| tail`, `| awk`, `| cut`), while **20.1%-24.6%** of raw local searches hit silent output truncation walls (`45 KiB` / `46,080 B`).
- **89.1%** of zero-hit searches triggered immediate retry turns, frequently caused by macOS BSD `grep` dialect mismatches (`|`, `-P`) or `camelCase`/`snake_case` queries.
- Across `197` detailed billing traces (`11,121` turns, `2.665B` context tokens), each local search had a mean of **38.5 remaining turns** in the epoch, compounding unbudgeted search bloat across every subsequent LLM turn.

---

## Key Measured Results

1. **Public Multi-Language Recall, Ablation, and Proxy `tiktoken` Calibration ([`benchmarks/public_results/v150_public_suite.json`](benchmarks/public_results/v150_public_suite.json)):**
   - Across four pinned public repositories run from `cwd=repo` with identical repo-relative paths (`ripgrep`/Rust `3e85c6c`, `gh-cli`/Go `402901d`, `fastapi`/Python `db70c3c`, `vite`/TypeScript `38cc8c9`; `2,615` `rg`-visible symbols `>=10` hits, `968` clipped `>4,800 B`), `tokgrep v1.5.0 --budget 1200` lifts clipped definition recall from **45.1%** (`rg`) and **48.1%** (skilled `rg -n -m 3`) to **91.2%** (`467` vs `21` vs `rg`, exact McNemar `p = 9.5e-111`; `433` vs `16` vs `rg -m 3`, `p = 1.4e-106`), identical (`883/968`) even when `tokgrep` is hard-truncated at exact `4,800 B`. Pooled across all `2,615` symbols: **96.2%** vs `79.7%` (`rg`) and `70.9%` (`rg -m 3`, `p = 2.2e-167`). (On private 436-file Swift Repo A: `98.6%` vs `87.3%` across `1,561` symbols, `97.3%` vs `75.8%` on `>=10` hits, `p = 1.0e-53`.)
   - 8-variant Equation 4 component ablation over the exact `N = 968` clipped public symbols: `A0` path order `50.9%` (`Top-1 9.5%`, `FileCov 48.3%`) -> `A1` +5-hit cap `63.7%` (peak `FileCov 61.7%`) -> `A3` path priors `88.2%` (`Top-1 39.0%`) -> `A5` lexical `def_word` `99.8%` (`Top-1 91.7%`, `MRR 0.954`) -> `A7` full Eq. 4 **99.9%** (`Top-1 96.0%`, `MRR 0.977`, `FileCov 57.8%`).
   - Proxy BPE calibration (`cl100k_base` / `o200k_base`, `N = 968`, repo-relative paths): `rg` averages `3.79 B/tok` (`1,275.9` mean `cl100k` tokens per `4,800 B`, `7.2%` MAPE), whereas `tokgrep` averages `3.50 B/tok` (`1,270.6` mean `cl100k` tokens, `12.7%` MAPE), delivering **+46.1 pp higher definition recall at equal mean proxy BPE tokens (`-0.4%`)**.
2. **Public Reproducible `W1-W7` Microbenchmarks (`gh-cli`, `vite`, `fastapi`, repo-relative `cwd`, 9 warm iterations, exact `cl100k_base` proxy BPE tokens):**
   - Cuts proxy BPE tokens by **66.9%-92.3%** vs skilled `git grep -n -W` (`W3`), **19.2%-52.5%** vs single-process `rg -n -e` (`W4`), **37.1%-67.2%** vs naive `rg` on high-hit `W2` (`19.6%-30.4%` vs skilled `rg -m 3` on `gh-cli`/`vite`, vs `+18.7%` on `fastapi`), **87.3%-92.7%** vs `cat` on outlines (`W6`), and **90.4%-95.9%** vs naive `rg --files` (`W7`). On moderate unclipped `W1`, skilled `rg -m 3` emits fewer tokens (`+29.1%` to `+71.1%` for `tokgrep`), and on `W5`, line-numbered `tokgrep slice` cuts `cat` `86.0%-97.8%` while unnumbered `5x sed` emits `36%-45%` fewer tokens. Persistent `tokgrep` MCP beats every skilled baseline on latency across **`W1-W5`** (and `cat` on `W6`) on all 3 repos.
3. **156 Controlled Multi-Arm End-to-End Agent Trajectories ([`swebench_v150_1v1.json`](benchmarks/public_results/swebench_v150_1v1.json), [`oss_exploration_v150_3arm.json`](benchmarks/public_results/oss_exploration_v150_3arm.json)):**
   - **108 `SWE-bench_Verified` runs** (8 verified tasks across `django`, `sympy`, `sphinx`, `pylint`; 72 interleaved Control/MCP + 36 post-hoc zero-schema CLI across `claude-sonnet-5-5` & `claude-opus-5-5`, identical 6 built-in tools, automated `test_patch` oracles, 0 Control leaks): post-hoc zero-schema **`tokgrep` CLI** showed no significant resolve difference (`91.7%` vs `94.4%`, `n=36`, McNemar `p = 1.0`; Opus 5.5 `100%` across all arms) and lowered **output tokens by -13.2%** (rep `p = 0.006`, **nominal task-clustered `p = 0.039`**; Sonnet `-19.1%`, task `p = 0.023`; neither survives Holm correction across 7 endpoints and CLI shifted the `Bash`/`Read`/`Grep`/`Edit` tool mix) at cost parity (`+0.2%`, task `p = 0.74`), while raising tool payload bytes `+33.1%` vs MCP (task `p = 0.008`). Eager 6-tool **`tokgrep` MCP** imposes a `+1,811` to `+1,812` tok/turn schema tax that outweighs payload savings on narrow `4.9 KiB` fixes (`+6.9%` ctx, task `p = 0.31`; `+0.9%` USD) and trims `-31.9%` context / `-28.0%` cost on high-exploration `sphinx-10673` (`2/3` resolved vs `3/3` for Control and CLI, where CLI cut context `-23.9%` at `3/3` resolve).
   - **48 4-Arm Public OSS Multi-Symbol Audits** (36 Latin-square Control/CLI/Uncapped MCP + 12 post-hoc server-capped `MCP-4K` [`TOKGREP_MCP_MAX_BUDGET=4000`] runs across `ripgrep`, `gh-cli`, `fastapi`, `vite`, deterministic ground truth; uncorrected replicate `p`-values over 4 repos where repo-clustered `N=4` has floor `p=0.125`): uncapped MCP lowered live `caller_acc` in **4/4 repos** (`-5.6%`, `97.3% -> 91.9%`, replicate `p = 0.014`) and saw Sonnet 5.5 request `budget_tokens >= 6000` in **17/24 MCP runs** (`12,000` on `5/6` `gh-cli` runs, `48.3 KB` uncapped response). Zero-schema **`tokgrep` CLI** (1 call/run, 12/94 Bash calls) stayed near Control (`93.2%` vs `94.3%`, `p = 0.64`) and beat uncapped MCP in **4/4 repos** (**-27.2% context, replicate `p = 0.021`; -17.4% cost, replicate `p = 0.016`**). Post-hoc **`MCP-4K`** clamped `gh-cli` responses to `15.9-16.0 KiB` (`-22.9%` ctx `p = 0.75`, `-16.9%` cost `p = 0.50`, `n=3`), but pooled `MCP-4K` vs uncapped MCP was null (`-5.8%` ctx `p = 0.85`, `-5.0%` cost `p = 1.0`) and still trailed Control (`+39.3%` ctx, replicate `p = 0.009`) and CLI.
4. **Longitudinal Production Telemetry (`3,676` calls across `364` workspace hashes, 11 active days, `v1.0-v1.5`):**
   - `12.8ms` overall median (`18.0ms` compact), **0 / 3,676** outputs `>45 KiB` (`314` counterfactual overflows clipped), `6.6x` `p90` compression (`36.9 KB -> 5.6 KB`), and `66.8%` net capped savings (`5.24M` net / `5.66M` gross tokens saved), with `39.1%` of calls expanding bytes over raw grep due to scope bodies and headers.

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

Supports standard `grep` and `rg` muscle-memory flags (`-rn`, `-E`, `-w`, `-i`, `-F`, `-v`, `-l`, `-c`, `-t py`, `-tpy`, `-e pat`, `-p <path>`, `-m <N>` / `--max-count <N>`, `-C 3`, `-A 5`, `-B 2`, clustered `-rnC3`/`-nA5`/`-m5`, `--depth N`, `--max-lines N`, `--files-only`, `--no-ignore`, `--hidden`, `--include`, `--exclude-dir`), explicit `search`/`batch` subcommands, positional wildcard path expansion on Windows PowerShell (`dir\*.py`), and streaming FIFOs / process substitutions.

---

## MCP Setup (Zero-Fork Stdio Server)

Register `tokgrep mcp` once in your coding agent harness ([pre-built templates](integrations/)):

```json
{
  "mcpServers": {
    "tokgrep": {
      "command": "tokgrep",
      "args": ["mcp"],
      "env": {
        "TOKGREP_MCP_MAX_BUDGET": "4000"
      }
    }
  }
}
```

Ready-to-use integrations are included for:
- [Claude Code (`mcp.json` & optional non-blocking `tokgrep-nudge.py` hook)](integrations/claude-code/)
- [Cursor](integrations/cursor/mcp.json)
- [Codex CLI](integrations/codex/config.toml)
- [Antigravity (`mcp_config.json` & `SKILL.md`)](integrations/antigravity/)

Exposes 6 lean, strict schema-validated MCP tools (`~3.7 KB` total schema): `tokgrep_search` (with `depth`, `context_lines`, `before_lines`, `after_lines`), `tokgrep_scope` (pattern scopes, `file`+`line`, or batched line-numbered `slices: ["file:start-end", "file:line"]`), `tokgrep_batch` (with `depth`, `context_lines`, and `scope`), `tokgrep_outline`, `tokgrep_map` (with `depth`), and `tokgrep_mac`. Automatically expands `~`, prints `Lstart-Lend★` spans on definition hits (including single-hit micro output), handles multi-line Python signatures, supports `hidden: true` (including `.jsonl`/`.log` session logs) and `invert: true` (`-v`), normalizes common alias keys (`dir`/`cwd`/`repo`/`repo_root`/`workdir`, `pat`/`q`/`queries`, `budget`/`max_tokens`, `limit`/`max_results`, `max_count`, `before`/`after`/`context`) while failing closed on conflicts or unknown keys, blocks accidental root `/` and bare `$HOME` walks in `<1ms`, and skips cloud-synced placeholder folders. Set `TOKGREP_MCP_MAX_BUDGET=<positive-int>` (pre-set to `4000` in integration templates) to enforce a fail-closed server-side ceiling on per-call `budget_tokens` overrides from LLM tool calls (invalid or non-positive values fail closed at startup).

---

## Architecture

- **`internal/ignore`**: Fast walker skipping VCS, build artifacts, lockfiles, game-engine/3D/MSVC caches (`DerivedDataCache`, `Intermediate`, `.udd`/`.uasset`/`.umap`/`.pdb`), and OS/cloud-storage noise (`CloudStorage`, `Library`, `AppData`, `OneDrive`, `.Trash`, `node_modules`, `.build`, `DerivedData`) while guarding against accidental filesystem root (`/`, `C:\`) and bare `$HOME` traversal.
- **`internal/lang` & `internal/engine`**: Pure Go symbol/scope boundary extraction (`Go`, `Swift`, `TypeScript/JavaScript`, `Python`, `Rust`, `C/C++`, `Markdown`), definition-first salience scoring, POSIX BRE alternation normalization (`|`), and 5-stage automatic zero-hit recovery (`camelCase` ↔ `snake_case`, case-insensitive, filename match, token co-occurrence, and bounded edit-distance symbol suggestions).
- **`internal/budget`**: Hard deterministic token-budget packer (including single-file scope, compact+context, and slice line caps) ensuring outputs stay within requested budgets and agent truncation limits while collapsing small micro-queries (`<=8` hits, `<1KB`) into single-line output with `Lstart-Lend★` spans and zero banner overhead.
- **`internal/mcp`**: Zero-fork stdio JSON-RPC server rejecting malformed/unknown arguments fail-closed.
- **`internal/macos`**: Native `mdfind` Spotlight queries on macOS with bounded cross-platform filesystem fallback when `--in <dir>` is passed on Linux, Windows, or Spotlight-excluded paths.

---

## Reproduce Benchmarks & Run Full Checks

```bash
make bench   # runs 5-iteration CLI + MCP comparison on any repo (--repo /path/to/repo)
make check   # go vet, go test -race ./..., 5-OS cross-builds, and scripts/oss_audit.py
uv run --with tiktoken python3 benchmarks/bench_public_suite.py --repos-dir <dir> --out <json>
python3 benchmarks/bench_swebench_1v1.py --dataset <swe.json> --cache-dir <cache> --work-dir <work> --public-out <json> --include-cli-arm
python3 benchmarks/bench_oss_exploration.py --repos-dir <dir> --work-dir <work> --public-out <json> --include-capped-mcp
```

---

## Citation

If you reference `tokgrep` or the empirical search-interface findings in research or engineering reports:

```bibtex
@misc{cristobal2026tokgrep,
  title  = {tokgrep: Token-Budgeted, Scope-Aware Search for Coding Agents},
  author = {Izotz Cristobal Mota},
  year   = {2026},
  doi    = {10.5281/zenodo.24691484},
  url    = {https://github.com/Kasempiternal/tokgrep}
}
```

## License

[MIT](LICENSE)
