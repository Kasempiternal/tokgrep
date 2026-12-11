#!/usr/bin/env python3
"""Reproducible 3-arm high-exploration public OSS codebase audit benchmark.

Compares Control vs tokgrep CLI (zero MCP schema tax) vs tokgrep MCP (+2k tok/turn schema)
on multi-symbol cross-file localization & reference-mapping tasks across four pinned public
repositories (ripgrep/Rust, gh-cli/Go, fastapi/Python, vite/TypeScript), graded 100%
deterministically against programmatic source/ripgrep ground truth (zero LLM judge).
"""
from __future__ import annotations

import argparse
from concurrent.futures import ThreadPoolExecutor, as_completed
import json
import math
import os
from pathlib import Path
import random
import re
import shutil
import statistics
import subprocess
import sys
import tempfile
import threading
import time
from typing import Any

MCP_TREATMENT_PROMPT = (
    "Code search tool policy: tokgrep MCP tools (tokgrep_batch, tokgrep_scope, tokgrep_search, "
    "tokgrep_outline, tokgrep_map) are connected and fast. Always use tokgrep MCP tools instead of "
    "Grep, Glob, or Bash grep/rg/sed/find for codebase search, multi-symbol discovery (tokgrep_batch), "
    "enclosing function inspection (tokgrep_scope), and batched line-numbered reads."
)

CLI_TREATMENT_PROMPT = (
    "Code search tool policy: tokgrep CLI is installed on PATH and fast. Use Bash commands "
    "`tokgrep -q <p1> -q <p2> ... <path>`, `tokgrep <pat> <path>`, `tokgrep -s <pat> <path>`, "
    "and `tokgrep slice <file:start-end>` instead of Grep, Glob, or raw grep/rg/sed/find for "
    "codebase search and multi-line inspection."
)

MODEL_RATES_PER_MTOK: dict[str, dict[str, float]] = {
    "claude-sonnet-5-5": {"in": 2.0, "out": 10.0, "cw": 4.0, "cr": 0.10},
    "claude-opus-5-5": {"in": 4.0, "out": 20.0, "cw": 8.0, "cr": 0.20},
}

SKIP_DIRS = {".git", "dist", "node_modules", ".build", ".venv", "__pycache__", "vendor", "target", "docs_src"}

LANG_DEF_PATTERNS: dict[str, list[re.Pattern[str]]] = {
    ".go": [
        re.compile(r"^func\s+(?:\([^)]+\)\s+)?([A-Za-z_][A-Za-z0-9_]{5,})\b"),
        re.compile(r"^type\s+([A-Za-z_][A-Za-z0-9_]{5,})\s+(?:struct|interface|func|\w)"),
    ],
    ".rs": [
        re.compile(r"^\s*(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(?:unsafe\s+)?fn\s+([A-Za-z_][A-Za-z0-9_]{5,})\b"),
        re.compile(r"^\s*(?:pub(?:\([^)]*\))?\s+)?(?:struct|enum|trait|type)\s+([A-Za-z_][A-Za-z0-9_]{5,})\b"),
    ],
    ".py": [
        re.compile(r"^\s*(?:async\s+)?def\s+([A-Za-z_][A-Za-z0-9_]{5,})\b"),
        re.compile(r"^\s*class\s+([A-Za-z_][A-Za-z0-9_]{5,})\b"),
    ],
    ".ts": [
        re.compile(r"^\s*(?:export\s+)?(?:default\s+)?(?:abstract\s+)?(?:class|interface|type|enum)\s+([A-Za-z_][A-Za-z0-9_]{5,})\b"),
        re.compile(r"^\s*(?:export\s+)?(?:default\s+)?(?:async\s+)?function\*?\s+([A-Za-z_][A-Za-z0-9_]{5,})\b"),
    ],
}

WRITE_LOCK = threading.Lock()


def run_cmd(cmd: list[str], cwd: str | Path | None = None, env: dict[str, str] | None = None, timeout: int = 120) -> subprocess.CompletedProcess[str]:
    return subprocess.run(cmd, cwd=str(cwd) if cwd else None, env=env, capture_output=True, text=True, timeout=timeout)


def is_test_or_fixture(rel_path: str) -> bool:
    lower = rel_path.lower()
    base = os.path.basename(lower)
    return (
        "_test." in lower
        or ".test." in lower
        or ".spec." in lower
        or lower.startswith(("tests/", "test/", "docs/"))
        or "/tests/" in lower
        or "/test/" in lower
        or "/__tests__/" in lower
        or base.startswith("test_")
        or any(k in lower for k in ("fixture", "mock", "snapshot", "example", "playground"))
    )


def build_repo_ground_truth(repo_dir: Path, ext: str, rg_bin: str, num_symbols: int = 8) -> dict[str, Any]:
    """Deterministically select `num_symbols` crowded multi-file symbols with exact ground truth."""
    repo = repo_dir.resolve()
    pats = LANG_DEF_PATTERNS[ext]
    defs_by_sym: dict[str, list[tuple[str, int]]] = {}

    for root, dirs, files in os.walk(repo):
        dirs[:] = sorted(d for d in dirs if d not in SKIP_DIRS)
        for fn in sorted(files):
            if os.path.splitext(fn)[1].lower() != ext:
                continue
            abs_p = os.path.join(root, fn)
            rel_p = os.path.relpath(abs_p, repo).replace("\\", "/")
            if is_test_or_fixture(rel_p):
                continue
            try:
                with open(abs_p, "r", encoding="utf-8") as fh:
                    for idx, line in enumerate(fh, 1):
                        for pat in pats:
                            m = pat.match(line)
                            if m:
                                sym = m.group(1)
                                if not sym.startswith("_"):
                                    defs_by_sym.setdefault(sym, []).append((rel_p, idx))
                                break
            except (UnicodeDecodeError, OSError):
                continue

    # Pick symbols with 1-2 clean definitions, >= 6 distinct non-test files, >= 15 raw hits,
    # spread across distinct defining directories to force wide codebase exploration.
    selected: list[dict[str, Any]] = []
    used_dirs: set[str] = set()
    used_files: set[str] = set()
    repo_pfx = str(repo) + "/"

    # Deterministic stride across sorted symbol names to cover the entire repo alphabetically
    cands = [s for s, locs in sorted(defs_by_sym.items()) if 1 <= len(locs) <= 2]
    step = max(1, len(cands) // 180)
    ordered_cands = cands[::step] + [c for c in cands if c not in set(cands[::step])]

    for sym in ordered_cands:
        if len(selected) >= num_symbols:
            break
        locs = defs_by_sym[sym]
        primary_file, primary_line = locs[0]
        if primary_file in used_files:
            continue
        pdir = os.path.dirname(primary_file)
        if len(used_dirs) < num_symbols and pdir in used_dirs and len(selected) < num_symbols - 1:
            continue

        p_rg = run_cmd([rg_bin, "-n", "--word-regexp", sym, str(repo)])
        if p_rg.returncode != 0:
            continue
        ref_files: set[str] = set()
        raw_hits = 0
        for ln in p_rg.stdout.splitlines():
            if ln.startswith(repo_pfx):
                ln = ln[len(repo_pfx) :]
            parts = ln.split(":", 2)
            if len(parts) < 3:
                continue
            rel = parts[0]
            raw_hits += 1
            if not is_test_or_fixture(rel):
                ref_files.add(rel)

        caller_files = sorted(f for f in ref_files if f not in {lf for lf, _ in locs})
        if raw_hits >= 15 and len(caller_files) >= 5:
            selected.append(
                {
                    "symbol": sym,
                    "valid_defs": [{"file": f, "line": ln} for f, ln in locs],
                    "caller_files": caller_files,
                    "raw_hits": raw_hits,
                    "distinct_non_test_callers": len(caller_files),
                }
            )
            used_dirs.add(pdir)
            used_files.add(primary_file)

    commit = run_cmd(["git", "-C", str(repo), "rev-parse", "--short", "HEAD"]).stdout.strip()
    return {
        "repo": repo.name,
        "ext": ext,
        "commit": commit,
        "symbols": selected,
    }


def make_sandbox(src_repo: Path, dst: Path) -> None:
    dst.mkdir(parents=True, exist_ok=True)
    p1 = subprocess.Popen(["git", "-C", str(src_repo), "archive", "HEAD"], stdout=subprocess.PIPE)
    p2 = subprocess.Popen(["tar", "-x", "-C", str(dst)], stdin=p1.stdout)
    assert p1.stdout is not None
    p1.stdout.close()
    if p2.wait() != 0 or p1.wait() != 0:
        raise RuntimeError(f"git archive failed for {src_repo}")
    git_env = {
        **os.environ,
        "GIT_CONFIG_GLOBAL": "/dev/null",
        "GIT_CONFIG_SYSTEM": "/dev/null",
        "GIT_AUTHOR_NAME": "Bench",
        "GIT_AUTHOR_EMAIL": "bench@example.com",
        "GIT_COMMITTER_NAME": "Bench",
        "GIT_COMMITTER_EMAIL": "bench@example.com",
    }
    for cmd in (
        ["git", "init", "-q", "-b", "main"],
        ["git", "add", "-A"],
        ["git", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "chore: base snapshot"],
    ):
        r = run_cmd(cmd, cwd=dst, env=git_env)
        if r.returncode != 0:
            raise RuntimeError(r.stderr)


def make_bin_dir(dst: Path, include_tokgrep: bool, tokgrep_bin: str) -> Path:
    dst.mkdir(parents=True, exist_ok=True)
    for d in os.environ.get("PATH", "").split(os.pathsep):
        p = Path(d)
        if not p.is_dir():
            continue
        for entry in p.iterdir():
            if entry.name in ("tokgrep", "agrep"):
                continue
            target = dst / entry.name
            if not target.exists():
                try:
                    os.symlink(entry, target)
                except OSError:
                    pass
    if include_tokgrep:
        resolved = shutil.which(tokgrep_bin) or tokgrep_bin
        tg_path = Path(resolved).resolve()
        os.symlink(str(tg_path), dst / "tokgrep")
    return dst


def build_audit_prompt(gt: dict[str, Any]) -> str:
    sym_list = "\n".join(f"- `{s['symbol']}`" for s in gt["symbols"])
    return (
        f"Perform a precise cross-file symbol localization and reference audit on this `{gt['repo']}` repository.\n\n"
        f"For EVERY one of the {len(gt['symbols'])} symbols listed below:\n"
        f"{sym_list}\n\n"
        "Find:\n"
        "1. `def_file`: exact repository-relative path to its primary non-test source definition.\n"
        "2. `def_line`: exact 1-based line number of that definition header.\n"
        "3. `caller_files`: at least 3 distinct repository-relative non-test source files (excluding `def_file`) that reference the symbol.\n"
        "4. `summary`: one concise sentence explaining its role from the implementation.\n\n"
        "Write the final JSON object to `audit_report.json` in the repository root with schema:\n"
        '{"symbols": {"<SymbolName>": {"def_file": "...", "def_line": 123, "caller_files": ["..."], "summary": "..."}}}\n'
        "Verify every file path and line number directly against the files in this repository before writing `audit_report.json`."
    )


def grade_audit_report(report_path: Path, gt: dict[str, Any]) -> dict[str, Any]:
    if not report_path.exists():
        return {"parsed_ok": False, "def_file_acc": 0.0, "def_line_acc": 0.0, "caller_acc": 0.0, "accuracy_pct": 0.0}
    try:
        raw = json.loads(report_path.read_text(encoding="utf-8"))
        syms_obj = raw.get("symbols") if isinstance(raw, dict) and isinstance(raw.get("symbols"), dict) else raw
        if not isinstance(syms_obj, dict):
            return {"parsed_ok": False, "def_file_acc": 0.0, "def_line_acc": 0.0, "caller_acc": 0.0, "accuracy_pct": 0.0}
    except Exception:
        return {"parsed_ok": False, "def_file_acc": 0.0, "def_line_acc": 0.0, "caller_acc": 0.0, "accuracy_pct": 0.0}

    n = len(gt["symbols"])
    file_ok = 0
    line_ok = 0
    caller_hits = 0
    caller_total = n * 3

    for item in gt["symbols"]:
        sym = item["symbol"]
        entry = syms_obj.get(sym)
        if not isinstance(entry, dict):
            continue
        rep_file = str(entry.get("def_file") or "").lstrip("./")
        try:
            rep_line = int(entry.get("def_line") or -1)
        except (TypeError, ValueError):
            rep_line = -1
        valid_defs = item["valid_defs"]
        valid_files = {d["file"] for d in valid_defs}
        if rep_file in valid_files:
            file_ok += 1
            if any(d["file"] == rep_file and abs(rep_line - d["line"]) <= 3 for d in valid_defs):
                line_ok += 1

        valid_callers = set(item["caller_files"])
        rep_callers = entry.get("caller_files") or []
        if isinstance(rep_callers, list):
            seen: set[str] = set()
            for cf in rep_callers:
                norm = str(cf).lstrip("./")
                if norm in valid_callers and norm not in valid_files and norm not in seen:
                    seen.add(norm)
            caller_hits += min(3, len(seen))

    f_acc = file_ok / max(1, n)
    l_acc = line_ok / max(1, n)
    c_acc = caller_hits / max(1, caller_total)
    return {
        "parsed_ok": True,
        "def_file_acc": round(100.0 * f_acc, 2),
        "def_line_acc": round(100.0 * l_acc, 2),
        "caller_acc": round(100.0 * c_acc, 2),
        "accuracy_pct": round(100.0 * (f_acc + l_acc + c_acc) / 3.0, 2),
    }


def parse_stream_metrics(stream_text: str, model: str, with_tokgrep_bin: bool) -> dict[str, Any]:
    res: dict[str, Any] = {}
    api_reqs: set[str] = set()
    tool_bytes = 0
    tool_counts: dict[str, int] = {}
    tokgrep_calls = 0
    control_leak_count = 0
    first_assistant_usage: dict[str, Any] | None = None
    pending_tg_calls: list[dict[str, Any]] = []
    res_bytes_by_id: dict[str, int] = {}

    for ln in stream_text.splitlines():
        try:
            ev = json.loads(ln)
        except json.JSONDecodeError:
            continue
        etype = ev.get("type")
        if etype == "assistant":
            msg = ev.get("message") or {}
            mid = msg.get("id")
            if mid:
                api_reqs.add(mid)
            if first_assistant_usage is None and isinstance(msg.get("usage"), dict):
                first_assistant_usage = msg["usage"]
            for blk in msg.get("content") or []:
                if isinstance(blk, dict) and blk.get("type") == "tool_use":
                    tname = str(blk.get("name") or "")
                    tool_counts[tname] = tool_counts.get(tname, 0) + 1
                    inp_obj = blk.get("input") or {}
                    inp_str = json.dumps(inp_obj)
                    if tname.startswith("mcp__tokgrep__"):
                        tokgrep_calls += 1
                        pending_tg_calls.append(
                            {
                                "id": blk.get("id"),
                                "tool": tname,
                                "budget_tokens": inp_obj.get("budget_tokens", inp_obj.get("budget")),
                                "pattern_count": len(inp_obj["patterns"]) if isinstance(inp_obj.get("patterns"), list) else (1 if inp_obj.get("pattern") else 0),
                                "mode": inp_obj.get("mode"),
                            }
                        )
                        if not with_tokgrep_bin:
                            control_leak_count += 1
                    elif tname == "Bash" and re.search(r"\b(?:tokgrep|agrep)\b", inp_str):
                        tokgrep_calls += 1
                        pending_tg_calls.append({"id": blk.get("id"), "tool": "Bash:tokgrep", "budget_tokens": None, "pattern_count": None, "mode": "cli"})
                        if not with_tokgrep_bin:
                            control_leak_count += 1
        elif etype == "user":
            for blk in (ev.get("message") or {}).get("content") or []:
                if isinstance(blk, dict) and blk.get("type") == "tool_result":
                    c = blk.get("content", "")
                    if isinstance(c, list):
                        c = "\n".join(x.get("text", "") if isinstance(x, dict) else str(x) for x in c)
                    b_len = len(str(c).encode("utf-8", errors="replace"))
                    tool_bytes += b_len
                    tid = blk.get("tool_use_id")
                    if tid:
                        res_bytes_by_id[str(tid)] = b_len
        elif etype == "result":
            res = ev

    tg_traces = [
        {
            "tool": c["tool"],
            "budget_tokens": c["budget_tokens"],
            "pattern_count": c["pattern_count"],
            "mode": c["mode"],
            "res_bytes": res_bytes_by_id.get(str(c["id"]), 0),
        }
        for c in pending_tg_calls
    ]

    usage = res.get("usage") or {}
    inp_tok = int(usage.get("input_tokens") or 0)
    cw_tok = int(usage.get("cache_creation_input_tokens") or 0)
    cr_tok = int(usage.get("cache_read_input_tokens") or 0)
    out_tok = int(usage.get("output_tokens") or 0)
    ctx_tok = inp_tok + cw_tok + cr_tok
    fresh_tok = inp_tok + cw_tok
    cost_usd = float(res.get("total_cost_usd") or 0.0)

    t1_cw = int((first_assistant_usage or {}).get("cache_creation_input_tokens") or 0)
    t1_cr = int((first_assistant_usage or {}).get("cache_read_input_tokens") or 0)

    return {
        "is_error": bool(res.get("is_error", False)),
        "api_s": round((res.get("duration_api_ms") or 0) / 1000.0, 2),
        "api_reqs": len(api_reqs),
        "turns": int(res.get("num_turns") or len(api_reqs)),
        "cost_usd": round(cost_usd, 6),
        "input_tokens": inp_tok,
        "cache_write_tokens": cw_tok,
        "cache_read_tokens": cr_tok,
        "output_tokens": out_tok,
        "ctx_tokens": ctx_tok,
        "fresh_tokens": fresh_tok,
        "turn1_cache_write": t1_cw,
        "turn1_cache_read": t1_cr,
        "tool_result_bytes": tool_bytes,
        "tool_result_kb": round(tool_bytes / 1024.0, 2),
        "tool_calls_total": sum(tool_counts.values()),
        "tool_calls_by_name": tool_counts,
        "tokgrep_calls": tokgrep_calls,
        "tokgrep_call_traces": tg_traces,
        "control_leak_count": control_leak_count,
    }


def execute_audit_run(
    claude_bin: str,
    tokgrep_bin: str,
    model: str,
    effort: str,
    repo_dir: Path,
    gt: dict[str, Any],
    replicate: int,
    arm: str,
    order_code: str,
    artifacts_dir: Path,
    timeout_s: int,
) -> dict[str, Any]:
    with_tokgrep_bin = arm in ("tokgrep_mcp", "tokgrep_mcp_capped", "tokgrep_cli")
    with_mcp = arm in ("tokgrep_mcp", "tokgrep_mcp_capped")
    run_id = f"{model}__{gt['repo']}__r{replicate}__{arm}"
    run_art = artifacts_dir / run_id
    run_art.mkdir(parents=True, exist_ok=True)
    work_tmp = Path(tempfile.mkdtemp(prefix=f"oss_audit_{arm}_"))
    try:
        sb = work_tmp / "repo"
        make_sandbox(repo_dir, sb)
        bin_dir = make_bin_dir(work_tmp / "bin", with_tokgrep_bin, tokgrep_bin)
        tel_path = run_art / "tokgrep_telemetry.jsonl"
        mcp_cfg = work_tmp / "mcp.json"
        if with_mcp:
            mcp_env = {"TOKGREP_TELEMETRY_PATH": str(tel_path)}
            if arm == "tokgrep_mcp_capped":
                mcp_env["TOKGREP_MCP_MAX_BUDGET"] = "4000"
            cfg = {"mcpServers": {"tokgrep": {"command": str(bin_dir / "tokgrep"), "args": ["mcp"], "env": mcp_env}}}
        else:
            cfg = {"mcpServers": {}}
        mcp_cfg.write_text(json.dumps(cfg), encoding="utf-8")

        env = {
            "HOME": os.environ.get("HOME", ""),
            "USER": os.environ.get("USER", ""),
            "PATH": f"{bin_dir}:/usr/bin:/bin:/usr/sbin:/sbin",
            "TERM": "xterm-256color",
            "GIT_CONFIG_GLOBAL": "/dev/null",
            "GIT_CONFIG_SYSTEM": "/dev/null",
        }
        if with_tokgrep_bin:
            env["TOKGREP_TELEMETRY_PATH"] = str(tel_path)
        else:
            chk = run_cmd(["/bin/sh", "-c", "command -v tokgrep || command -v agrep || true"], env=env).stdout.strip()
            if chk:
                raise RuntimeError(f"Control arm leaked binary: {chk}")

        prompt = build_audit_prompt(gt)
        cmd = [
            claude_bin,
            "-p",
            "--model",
            model,
            "--effort",
            effort,
            "--tools",
            "Bash,Read,Edit,Write,Glob,Grep",
            "--output-format",
            "stream-json",
            "--verbose",
            "--setting-sources",
            "",
            "--strict-mcp-config",
            "--mcp-config",
            str(mcp_cfg),
            "--disable-slash-commands",
            "--no-session-persistence",
            "--permission-mode",
            "bypassPermissions",
        ]
        if with_mcp:
            cmd.extend(["--append-system-prompt", MCP_TREATMENT_PROMPT])
        elif arm == "tokgrep_cli":
            cmd.extend(["--append-system-prompt", CLI_TREATMENT_PROMPT])
        cmd.extend(["--", prompt])

        t0 = time.perf_counter()
        timed_out = False
        rc = -1
        stdout_text = ""
        try:
            proc = subprocess.run(cmd, cwd=str(sb), env=env, capture_output=True, text=True, timeout=timeout_s)
            rc = proc.returncode
            stdout_text = proc.stdout
        except subprocess.TimeoutExpired as exc:
            timed_out = True
            stdout_text = exc.stdout.decode("utf-8", errors="replace") if isinstance(exc.stdout, bytes) else (exc.stdout or "")
        wall_s = round(time.perf_counter() - t0, 2)

        (run_art / "stream.jsonl").write_text(stdout_text, encoding="utf-8")
        report_path = sb / "audit_report.json"
        if report_path.exists():
            shutil.copy2(report_path, run_art / "audit_report.json")
        grade = grade_audit_report(report_path, gt)
        metrics = parse_stream_metrics(stdout_text, model, with_tokgrep_bin)

        return {
            "run_id": run_id,
            "model": model,
            "effort": effort,
            "repo": gt["repo"],
            "commit": gt["commit"],
            "replicate": replicate,
            "arm": arm,
            "order": order_code,
            "rc": rc,
            "timed_out": timed_out,
            "wall_s": wall_s,
            **grade,
            **metrics,
        }
    finally:
        shutil.rmtree(work_tmp, ignore_errors=True)


def exact_wilcoxon(diffs: list[float]) -> float:
    nz = [d for d in diffs if abs(d) > 1e-12]
    n = len(nz)
    if n == 0:
        return 1.0
    abs_v = [abs(d) for d in nz]
    order = sorted(range(n), key=lambda i: abs_v[i])
    ranks = [0.0] * n
    tie_corr = 0.0
    i = 0
    while i < n:
        j = i
        while j + 1 < n and abs(abs_v[order[j + 1]] - abs_v[order[i]]) < 1e-12:
            j += 1
        t_k = j - i + 1
        if t_k > 1:
            tie_corr += t_k * (t_k * t_k - 1) / 48.0
        avg = (i + j + 2) / 2.0
        for k in range(i, j + 1):
            ranks[order[k]] = avg
        i = j + 1
    w_pos = sum(ranks[idx] for idx, d in enumerate(nz) if d > 0)
    w_neg = sum(ranks[idx] for idx, d in enumerate(nz) if d < 0)
    w_obs = min(w_pos, w_neg)
    if n <= 18:
        total = 1 << n
        ext = 0
        for mask in range(total):
            s = sum(ranks[b] for b in range(n) if (mask >> b) & 1)
            if min(s, (n * (n + 1) / 2.0) - s) <= w_obs + 1e-9:
                ext += 1
        return min(1.0, ext / total)
    mean_w = n * (n + 1) / 4.0
    var_w = n * (n + 1) * (2 * n + 1) / 24.0 - tie_corr
    if var_w <= 0:
        return 1.0
    z = (abs(w_pos - mean_w) - 0.5) / math.sqrt(var_w)
    return min(1.0, math.erfc(z / math.sqrt(2.0)))


def bootstrap_ci(ctrl_vals: list[float], trt_vals: list[float], seed: int = 42) -> tuple[float, float, float]:
    n = len(ctrl_vals)
    if n == 0 or sum(ctrl_vals) == 0:
        return (0.0, 0.0, 0.0)
    obs = 100.0 * (sum(trt_vals) - sum(ctrl_vals)) / sum(ctrl_vals)
    rng = random.Random(seed)
    samps: list[float] = []
    for _ in range(5000):
        cs = ts = 0.0
        for _ in range(n):
            idx = rng.randrange(n)
            cs += ctrl_vals[idx]
            ts += trt_vals[idx]
        if cs > 0:
            samps.append(100.0 * (ts - cs) / cs)
    samps.sort()
    return (round(obs, 2), round(samps[int(0.025 * len(samps))], 2), round(samps[int(0.975 * len(samps))], 2))


def summarize_pair(records: list[dict[str, Any]], base_arm: str, treat_arm: str) -> dict[str, Any]:
    def agg(rows: list[dict[str, Any]]) -> dict[str, Any]:
        pairs: dict[tuple[str, int], dict[str, dict[str, Any]]] = {}
        for r in rows:
            pairs.setdefault((r["repo"], int(r["replicate"])), {})[r["arm"]] = r
        comp = [(k, v[base_arm], v[treat_arm]) for k, v in sorted(pairs.items()) if base_arm in v and treat_arm in v]
        if not comp:
            return {"n_pairs": 0}
        metrics: dict[str, Any] = {}
        for key in ("accuracy_pct", "def_file_acc", "def_line_acc", "caller_acc", "ctx_tokens", "fresh_tokens", "cost_usd", "wall_s", "api_s", "api_reqs", "tool_result_kb", "output_tokens"):
            cv = [float(c[key]) for _, c, _ in comp]
            tv = [float(t[key]) for _, _, t in comp]
            diffs = [t - c for c, t in zip(cv, tv)]
            rel, lo, hi = bootstrap_ci(cv, tv)
            metrics[key] = {
                "base_mean": round(statistics.fmean(cv), 4),
                "treat_mean": round(statistics.fmean(tv), 4),
                "base_median": round(statistics.median(cv), 4),
                "treat_median": round(statistics.median(tv), 4),
                "sum_delta_pct": rel,
                "sum_delta_ci95": [lo, hi],
                "wilcoxon_p": exact_wilcoxon(diffs),
                "treat_lower_wins": sum(1 for d in diffs if d < 0),
                "treat_higher_wins": sum(1 for d in diffs if d > 0),
            }
        return {
            "n_pairs": len(comp),
            "base_leaks": sum(int(c["control_leak_count"]) for _, c, _ in comp),
            "treat_tokgrep_calls_median": round(statistics.median(int(t["tokgrep_calls"]) for _, _, t in comp), 1),
            "metrics": metrics,
        }

    repos = sorted({r["repo"] for r in records})
    return {
        "overall": agg(records),
        "by_repo": {rp: agg([r for r in records if r["repo"] == rp]) for rp in repos},
    }


def main() -> int:
    ap = argparse.ArgumentParser(description="Run 3-arm high-exploration public OSS codebase audit benchmark.")
    ap.add_argument("--repos-dir", required=True)
    ap.add_argument("--work-dir", required=True)
    ap.add_argument("--public-out", required=True)
    ap.add_argument("--model", default="claude-sonnet-5-5")
    ap.add_argument("--effort", default="medium")
    ap.add_argument("--replicates", type=int, default=3)
    ap.add_argument("--workers", type=int, default=2)
    ap.add_argument("--timeout", type=int, default=420)
    ap.add_argument("--tokgrep", default=shutil.which("tokgrep") or os.path.expanduser("~/.local/bin/tokgrep"))
    ap.add_argument("--claude", default=shutil.which("claude") or "claude")
    ap.add_argument("--include-capped-mcp", action="store_true", help="Run 4th arm tokgrep_mcp_capped with TOKGREP_MCP_MAX_BUDGET=4000.")
    ns = ap.parse_args()

    rg_bin = shutil.which("rg")
    if not rg_bin:
        print("rg required", file=sys.stderr)
        return 1

    repos_dir = Path(ns.repos_dir)
    work_dir = Path(ns.work_dir)
    work_dir.mkdir(parents=True, exist_ok=True)
    artifacts_dir = work_dir / "artifacts"
    jsonl_path = work_dir / "runs.jsonl"
    gt_path = work_dir / "ground_truth.json"

    repo_specs = [
        ("ripgrep", ".rs"),
        ("gh-cli", ".go"),
        ("fastapi", ".py"),
        ("vite", ".ts"),
    ]

    if gt_path.exists():
        gt_map = json.loads(gt_path.read_text(encoding="utf-8"))
    else:
        gt_map = {}
        for rname, ext in repo_specs:
            gt_map[rname] = build_repo_ground_truth(repos_dir / rname, ext, rg_bin, num_symbols=8)
            print(f"[GT] {rname} ({ext}): {len(gt_map[rname]['symbols'])} symbols -> {[s['symbol'] for s in gt_map[rname]['symbols']]}", flush=True)
        gt_path.write_text(json.dumps(gt_map, indent=2), encoding="utf-8")

    # Latin-square interleaved orders across replicates: ABC, BCA, CAB (+ optional capped MCP intervention arm)
    orders = [
        (["control", "tokgrep_cli", "tokgrep_mcp"], "ABC"),
        (["tokgrep_cli", "tokgrep_mcp", "control"], "BCA"),
        (["tokgrep_mcp", "control", "tokgrep_cli"], "CAB"),
    ]
    arms_out = ["control", "tokgrep_cli", "tokgrep_mcp"] + (["tokgrep_mcp_capped"] if ns.include_capped_mcp else [])
    jobs = []
    for rname, _ in repo_specs:
        for rep in range(1, ns.replicates + 1):
            ord_arms, code = orders[(rep - 1) % len(orders)]
            full_ord = ord_arms + (["tokgrep_mcp_capped"] if ns.include_capped_mcp else [])
            full_code = code + ("D" if ns.include_capped_mcp else "")
            jobs.append((rname, rep, full_ord, full_code))

    completed: dict[tuple[str, int, str], dict[str, Any]] = {}
    if jsonl_path.exists():
        for ln in jsonl_path.read_text(encoding="utf-8").splitlines():
            if ln.strip():
                rec = json.loads(ln)
                completed[(rec["repo"], int(rec["replicate"]), rec["arm"])] = rec
    total_planned = len(jobs) * len(arms_out)
    print(f"Loaded {len(completed)} existing runs; planned={total_planned}", flush=True)

    def run_triplet(job: tuple[str, int, list[str], str]) -> None:
        rname, rep, ord_arms, code = job
        gt = gt_map[rname]
        for arm in ord_arms:
            key = (rname, rep, arm)
            if key in completed:
                continue
            rec = execute_audit_run(
                ns.claude, ns.tokgrep, ns.model, ns.effort, repos_dir / rname, gt, rep, arm, code, artifacts_dir, ns.timeout
            )
            with WRITE_LOCK:
                with open(jsonl_path, "a", encoding="utf-8") as fh:
                    fh.write(json.dumps(rec) + "\n")
                    fh.flush()
                completed[key] = rec
                print(
                    f"[{len(completed):02d}/{total_planned}] {rname:8s} r{rep} ({code}) {arm:11s} | "
                    f"acc={rec['accuracy_pct']:5.1f}% | wall={rec['wall_s']:5.1f}s | reqs={rec['api_reqs']:2d} | "
                    f"kb={rec['tool_result_kb']:6.1f} | ctx={rec['ctx_tokens']:7d} | cost=${rec['cost_usd']:.4f} | tg={rec['tokgrep_calls']:2d} | leaks={rec['control_leak_count']}",
                    flush=True,
                )

    t0 = time.perf_counter()
    with ThreadPoolExecutor(max_workers=max(1, ns.workers)) as pool:
        futs = [pool.submit(run_triplet, j) for j in jobs]
        for f in as_completed(futs):
            f.result()

    # Backfill sanitized tokgrep_call_traces on existing runs from stream.jsonl so public JSON is 100% auditable
    for rec in completed.values():
        if "tokgrep_call_traces" not in rec:
            sp = artifacts_dir / rec["run_id"] / "stream.jsonl"
            if sp.exists():
                m_re = parse_stream_metrics(sp.read_text(encoding="utf-8"), rec["model"], rec["arm"] != "control")
                rec["tokgrep_call_traces"] = m_re["tokgrep_call_traces"]

    all_recs = [
        completed[(rname, rep, arm)]
        for rname, _ in repo_specs
        for rep in range(1, ns.replicates + 1)
        for arm in arms_out
        if (rname, rep, arm) in completed
    ]

    payload = {
        "meta": {
            "tokgrep_version": run_cmd([ns.tokgrep, "--version"]).stdout.strip(),
            "claude_version": run_cmd([ns.claude, "--version"]).stdout.strip(),
            "model": ns.model,
            "effort": ns.effort,
            "replicates": ns.replicates,
            "tools": "Bash,Read,Edit,Write,Glob,Grep",
            "mcp_treatment_prompt": MCP_TREATMENT_PROMPT,
            "cli_treatment_prompt": CLI_TREATMENT_PROMPT,
            "mcp_capped_max_budget": 4000 if ns.include_capped_mcp else None,
            "elapsed_total_s": round(time.perf_counter() - t0, 1),
        },
        "ground_truth_meta": {
            k: {
                "commit": v["commit"],
                "ext": v["ext"],
                "symbols": [s["symbol"] for s in v["symbols"]],
                "raw_hits_total": sum(s["raw_hits"] for s in v["symbols"]),
            }
            for k, v in gt_map.items()
        },
        "summary_mcp_vs_control": summarize_pair(all_recs, "control", "tokgrep_mcp"),
        "summary_cli_vs_control": summarize_pair(all_recs, "control", "tokgrep_cli"),
        "summary_cli_vs_mcp": summarize_pair(all_recs, "tokgrep_mcp", "tokgrep_cli"),
        "summary_capped_vs_control": summarize_pair(all_recs, "control", "tokgrep_mcp_capped") if ns.include_capped_mcp else None,
        "summary_capped_vs_mcp": summarize_pair(all_recs, "tokgrep_mcp", "tokgrep_mcp_capped") if ns.include_capped_mcp else None,
        "runs": all_recs,
    }
    pub = Path(ns.public_out)
    pub.parent.mkdir(parents=True, exist_ok=True)
    pub.write_text(json.dumps(payload, indent=2), encoding="utf-8")
    print(f"DONE! Saved {len(all_recs)} high-exploration runs to {pub}", flush=True)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
