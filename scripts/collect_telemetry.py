#!/usr/bin/env python3
"""Aggregate anonymized tokgrep telemetry and 24h cross-harness session search diagnostics."""
from __future__ import annotations

import argparse
import datetime as dt
import glob
import importlib.util
import json
import os
import pathlib
import re
import sys
from collections import Counter, defaultdict
from zoneinfo import ZoneInfo

HARNESS_TRUNCATION_BYTES = 46080
REPO_ROOT = pathlib.Path(__file__).resolve().parent.parent
SNAPSHOT_DIR = REPO_ROOT / "benchmarks" / "telemetry_snapshots"

SHELL_SEARCH_RE = re.compile(r"(?:^|[;&|]\s*)(?:sudo\s+)?(?:rg|grep|egrep|fgrep|find)\b")
STANDALONE_LOCAL_SEARCH_RE = re.compile(r"(?:^|&&|\|\||;|\$\()\s*(?:sudo\s+)?(?:rg|grep|egrep|fgrep|find)\b")
REMOTE_EXEC_PREFIX_RE = re.compile(r"^\s*(?:kubectl|tsh|ssh|docker\s+(?:exec|logs)|sky\s+(?:exec|logs))\b")
TOKGREP_CLI_RE = re.compile(r"(?:^|[;&|]\s*)(?:[\w./~-]+/)?(?:tokgrep|agrep)\b")
MCP_UNKNOWN_ARG_RE = re.compile(r'(?:^|\n)(?:error: )?unknown argument "[A-Za-z0-9_-]+" for (?:tokgrep|agrep)_[a-z]+')
CLI_UNKNOWN_FLAG_RE = re.compile(r'(?:^|\n)tokgrep error: unknown (?:(?:map|slice|mac|outline) )?flag (?:"-[A-Za-z0-9_-]+"|-[A-Za-z0-9_-]+)')
ROOT_WALK_ERR_RE = re.compile(r'(?:^|\n)(?:tokgrep )?error: refusing to walk (?:filesystem root|bare home directory)')


def is_out_of_scope_shell_grep(cmd: str) -> bool:
    if REMOTE_EXEC_PREFIX_RE.search(cmd):
        return True
    if not STANDALONE_LOCAL_SEARCH_RE.search(cmd) and re.search(r"\|\s*(?:grep|egrep|fgrep|rg)\b", cmd):
        return True
    return False


def pct(sorted_vals: list[float], q: float) -> float:
    if not sorted_vals:
        return 0.0
    idx = int((len(sorted_vals) - 1) * q)
    return round(float(sorted_vals[idx]), 2)


def normalize_cmd(cmd: str) -> tuple[str, str]:
    raw = (cmd or "unknown").strip()
    surface = "mcp" if raw.startswith("mcp:") else "cli"
    op = raw.split(":", 1)[-1]
    for prefix in ("tokgrep_", "agrep_"):
        if op.startswith(prefix):
            op = op[len(prefix):]
    return surface, f"{surface}:{op}"


def parse_ts(ts_str: str) -> dt.datetime | None:
    if not ts_str:
        return None
    try:
        s = ts_str.replace("Z", "+00:00")
        parsed = dt.datetime.fromisoformat(s)
        return parsed if parsed.tzinfo else parsed.replace(tzinfo=dt.timezone.utc)
    except ValueError:
        return None


def load_deduped_events(paths: list[pathlib.Path]) -> list[dict]:
    seen: set[tuple] = set()
    events: list[dict] = []
    for p in paths:
        if not p.is_file():
            continue
        with p.open("r", encoding="utf-8", errors="ignore") as fh:
            for line in fh:
                line = line.strip()
                if not line:
                    continue
                try:
                    ev = json.loads(line)
                except json.JSONDecodeError:
                    continue
                if not isinstance(ev, dict):
                    continue
                surface, norm_cmd = normalize_cmd(str(ev.get("cmd", "")))
                key = (
                    str(ev.get("ts", "")),
                    norm_cmd,
                    str(ev.get("repo_id", "")),
                    int(ev.get("raw_bytes", 0) or 0),
                    int(ev.get("emitted_bytes", 0) or 0),
                    int(ev.get("files_matched", 0) or 0),
                )
                if key in seen:
                    continue
                seen.add(key)
                ev["_surface"] = surface
                ev["_norm_cmd"] = norm_cmd
                ev["_dt"] = parse_ts(str(ev.get("ts", "")))
                events.append(ev)
    events.sort(key=lambda e: e["_dt"] or dt.datetime.min.replace(tzinfo=dt.timezone.utc))
    return events


def summarize_events(events: list[dict]) -> dict:
    by_mode_events: dict[str, list[dict]] = defaultdict(list)
    for ev in events:
        mode = str(ev.get("mode") or "unknown")
        by_mode_events[mode].append(ev)

    mode_rollups: dict[str, dict] = {}
    for mode, grp in sorted(by_mode_events.items()):
        lats = sorted(float(e.get("elapsed_ms", 0.0) or 0.0) for e in grp if (e.get("elapsed_ms") or 0) > 0)
        raw_sum = sum(int(e.get("raw_bytes", 0) or 0) for e in grp)
        capped_sum = sum(min(int(e.get("raw_bytes", 0) or 0), HARNESS_TRUNCATION_BYTES) for e in grp)
        emit_sum = sum(int(e.get("emitted_bytes", 0) or 0) for e in grp)
        saved_uncapped = sum(max(0, int(e.get("raw_bytes", 0) or 0) - int(e.get("emitted_bytes", 0) or 0)) // 4 for e in grp)
        saved_capped = sum(max(0, min(int(e.get("raw_bytes", 0) or 0), HARNESS_TRUNCATION_BYTES) - int(e.get("emitted_bytes", 0) or 0)) // 4 for e in grp)
        zero_unrec = sum(
            1 for e in grp
            if int(e.get("files_matched", 0) or 0) == 0 and not (e.get("fallback") or e.get("fallback_stage"))
        )
        recovered = sum(1 for e in grp if e.get("fallback") or e.get("fallback_stage"))
        tiny_overhead = sum(
            1 for e in grp
            if 0 < int(e.get("raw_bytes", 0) or 0) < int(e.get("emitted_bytes", 0) or 0)
        )
        mode_rollups[mode] = {
            "calls": len(grp),
            "mcp_calls": sum(1 for e in grp if e["_surface"] == "mcp"),
            "cli_calls": sum(1 for e in grp if e["_surface"] == "cli"),
            "p50_ms": pct(lats, 0.50),
            "p90_ms": pct(lats, 0.90),
            "p99_ms": pct(lats, 0.99),
            "slow_gt_250ms": sum(1 for x in lats if x > 250.0),
            "raw_bytes": raw_sum,
            "capped_raw_bytes": capped_sum,
            "emitted_bytes": emit_sum,
            "saved_tokens_uncapped": saved_uncapped,
            "saved_tokens_capped": saved_capped,
            "raw_overflows_gt_46kb": sum(1 for e in grp if int(e.get("raw_bytes", 0) or 0) > HARNESS_TRUNCATION_BYTES),
            "emitted_overflows_gt_46kb": sum(1 for e in grp if int(e.get("emitted_bytes", 0) or 0) > HARNESS_TRUNCATION_BYTES),
            "zero_hit_unrecovered": zero_unrec,
            "fallback_recovered": recovered,
            "tiny_result_overhead_calls": tiny_overhead,
        }

    total_calls = sum(m["calls"] for m in mode_rollups.values())
    assert total_calls == len(events), f"Bottom-up mismatch: {total_calls} != {len(events)}"

    all_lats = sorted(float(e.get("elapsed_ms", 0.0) or 0.0) for e in events if (e.get("elapsed_ms") or 0) > 0)
    raw_sizes = sorted(int(e.get("raw_bytes", 0) or 0) for e in events)
    emit_sizes = sorted(int(e.get("emitted_bytes", 0) or 0) for e in events)
    repos = {str(e.get("repo_id")) for e in events if e.get("repo_id")}
    stages = Counter(str(e.get("fallback_stage") or "unspecified") for e in events if e.get("fallback") or e.get("fallback_stage"))

    large_events = [e for e in events if int(e.get("raw_bytes", 0) or 0) >= 4096]
    large_raw = sum(int(e.get("raw_bytes", 0) or 0) for e in large_events)
    large_emit = sum(int(e.get("emitted_bytes", 0) or 0) for e in large_events)

    total_raw = sum(m["raw_bytes"] for m in mode_rollups.values())
    total_capped = sum(m["capped_raw_bytes"] for m in mode_rollups.values())
    total_emit = sum(m["emitted_bytes"] for m in mode_rollups.values())

    return {
        "calls": total_calls,
        "mcp_calls": sum(m["mcp_calls"] for m in mode_rollups.values()),
        "cli_calls": sum(m["cli_calls"] for m in mode_rollups.values()),
        "unique_anonymized_repos": len(repos),
        "p50_ms": pct(all_lats, 0.50),
        "p90_ms": pct(all_lats, 0.90),
        "p99_ms": pct(all_lats, 0.99),
        "max_ms": round(max(all_lats), 2) if all_lats else 0.0,
        "slow_gt_250ms": sum(m["slow_gt_250ms"] for m in mode_rollups.values()),
        "p50_raw_bytes": int(pct([float(x) for x in raw_sizes], 0.50)),
        "p90_raw_bytes": int(pct([float(x) for x in raw_sizes], 0.90)),
        "p50_emitted_bytes": int(pct([float(x) for x in emit_sizes], 0.50)),
        "p90_emitted_bytes": int(pct([float(x) for x in emit_sizes], 0.90)),
        "raw_bytes": total_raw,
        "capped_raw_bytes": total_capped,
        "emitted_bytes": total_emit,
        "saved_tokens_uncapped": sum(m["saved_tokens_uncapped"] for m in mode_rollups.values()),
        "saved_tokens_capped": sum(m["saved_tokens_capped"] for m in mode_rollups.values()),
        "capped_compression_pct": round(100.0 * max(0, total_capped - total_emit) / total_capped, 2) if total_capped else 0.0,
        "large_query_compression_x": round(large_raw / large_emit, 2) if large_emit else 0.0,
        "raw_overflows_gt_46kb": sum(m["raw_overflows_gt_46kb"] for m in mode_rollups.values()),
        "emitted_overflows_gt_46kb": sum(m["emitted_overflows_gt_46kb"] for m in mode_rollups.values()),
        "zero_hit_unrecovered": sum(m["zero_hit_unrecovered"] for m in mode_rollups.values()),
        "fallback_recovered": sum(m["fallback_recovered"] for m in mode_rollups.values()),
        "tiny_result_overhead_calls": sum(m["tiny_result_overhead_calls"] for m in mode_rollups.values()),
        "recovery_stages": dict(sorted(stages.items())),
        "by_mode": mode_rollups,
    }


def classify_shell_bypass(cmd: str) -> str:
    if re.search(r"\.(?:jsonl|log)\b|/logs?/|/--hidden|\s-u+\b|\s-a\b", cmd):
        return "logs_binary_or_hidden_dotdir"
    if re.search(r"\bfind\b.*-(?:exec|delete|maxdepth|mtime|perm)\b|\bxargs\b", cmd):
        return "find_mutation_or_stat_filter"
    if re.search(r"\s-[CAB]\s*\d+|\s--context\b", cmd):
        return "context_window_flags_CAB"
    if re.search(r"\s-v\b|\s--invert-match\b", cmd):
        return "invert_match_flag_v"
    if re.search(r"\s--files\b|\s-l\b|\s--files-with-matches\b", cmd):
        return "files_only_listing"
    if re.search(r"\s-U\b|\s--multiline\b|\s-P\b", cmd):
        return "multiline_or_pcre_flag"
    if re.search(r"\|\s*(?:head|tail|wc|sort|sed|awk)\b", cmd):
        return "manual_pipe_truncation"
    return "habitual_unflagged_bypass"


def unwrap_maybe_json_str(val: object) -> str:
    if not isinstance(val, str):
        return ""
    s = val.strip()
    if len(s) >= 2 and s[0] == '"' and s[-1] == '"':
        try:
            inner = json.loads(s)
            return inner if isinstance(inner, str) else s
        except json.JSONDecodeError:
            return s
    return s


def _line_in_window(obj: dict, cutoff_dt: dt.datetime | None) -> bool:
    if cutoff_dt is None:
        return True
    raw_ts = str(obj.get("timestamp") or obj.get("created_at") or obj.get("time") or "")
    if not raw_ts:
        return True
    parsed = parse_ts(raw_ts)
    return parsed is None or parsed >= cutoff_dt


def _classify_shell_cmd(cmd: str) -> str:
    if TOKGREP_CLI_RE.search(cmd):
        is_scope = " -s " in f" {cmd} " or " --scope" in f" {cmd} " or bool(re.search(r"\b(?:tokgrep|agrep)\s+scope\b", cmd))
        return "tokgrep_scope" if is_scope else "tokgrep_cli"
    if SHELL_SEARCH_RE.search(cmd):
        if is_out_of_scope_shell_grep(cmd):
            return "out_of_scope_shell"
        return f"shell_bypass:{classify_shell_bypass(cmd)}"
    return "other"


def extract_turn_actions_claude(filepath: str, cutoff_dt: dt.datetime | None = None) -> list[list[str]]:
    turns: list[list[str]] = []
    with open(filepath, "r", encoding="utf-8", errors="ignore") as fh:
        for line in fh:
            try:
                obj = json.loads(line)
            except json.JSONDecodeError:
                continue
            if not isinstance(obj, dict) or not _line_in_window(obj, cutoff_dt):
                continue
            content = (obj.get("message") or {}).get("content")
            if not isinstance(content, list):
                continue
            turn_acts: list[str] = []
            for blk in content:
                if not isinstance(blk, dict) or blk.get("type") != "tool_use":
                    continue
                name = str(blk.get("name") or "")
                inp = blk.get("input") if isinstance(blk.get("input"), dict) else {}
                if name == "Read":
                    turn_acts.append("read")
                elif name in ("Grep", "Glob"):
                    turn_acts.append("native_search")
                elif name.startswith("mcp__") and ("tokgrep" in name or "agrep" in name):
                    turn_acts.append("tokgrep_scope" if "scope" in name else "tokgrep_mcp")
                elif name == "Bash":
                    turn_acts.append(_classify_shell_cmd(str(inp.get("command") or "")))
                else:
                    turn_acts.append("other")
            if turn_acts:
                turns.append(turn_acts)
    return turns


def extract_turn_actions_agy(filepath: str, cutoff_dt: dt.datetime | None = None) -> list[list[str]]:
    turns: list[list[str]] = []
    with open(filepath, "r", encoding="utf-8", errors="ignore") as fh:
        for line in fh:
            try:
                obj = json.loads(line)
            except json.JSONDecodeError:
                continue
            if not isinstance(obj, dict) or not _line_in_window(obj, cutoff_dt):
                continue
            tcalls = obj.get("tool_calls") or []
            if not tcalls:
                continue
            turn_acts: list[str] = []
            for tc in tcalls:
                if not isinstance(tc, dict):
                    continue
                name = str(tc.get("name") or "")
                args = tc.get("args") if isinstance(tc.get("args"), dict) else {}
                if name in ("read_file", "view_file"):
                    turn_acts.append("read")
                elif name in ("grep_search", "find_by_name"):
                    turn_acts.append("native_search")
                elif name == "call_mcp_tool":
                    srv = unwrap_maybe_json_str(args.get("ServerName", ""))
                    tname = unwrap_maybe_json_str(args.get("ToolName", ""))
                    if srv in ("agrep", "tokgrep"):
                        turn_acts.append("tokgrep_scope" if "scope" in tname else "tokgrep_mcp")
                    else:
                        turn_acts.append("other")
                elif name == "run_command":
                    turn_acts.append(_classify_shell_cmd(unwrap_maybe_json_str(args.get("CommandLine", ""))))
                else:
                    turn_acts.append("other")
            if turn_acts:
                turns.append(turn_acts)
    return turns


def extract_turn_actions_codex(filepath: str, cutoff_dt: dt.datetime | None = None) -> list[list[str]]:
    turns: list[list[str]] = []
    with open(filepath, "r", encoding="utf-8", errors="ignore") as fh:
        for line in fh:
            try:
                obj = json.loads(line)
            except json.JSONDecodeError:
                continue
            if not isinstance(obj, dict) or not _line_in_window(obj, cutoff_dt):
                continue
            payload = obj.get("payload") if isinstance(obj.get("payload"), dict) else obj
            if payload.get("type") != "function_call":
                continue
            name = str(payload.get("name") or "")
            raw_args = payload.get("arguments")
            args: dict = {}
            if isinstance(raw_args, str):
                try:
                    parsed = json.loads(raw_args)
                    if isinstance(parsed, dict):
                        args = parsed
                except json.JSONDecodeError:
                    args = {}
            elif isinstance(raw_args, dict):
                args = raw_args
            if "tokgrep" in name or "agrep" in name:
                turns.append(["tokgrep_scope" if "scope" in name else "tokgrep_mcp"])
            elif "read" in name:
                turns.append(["read"])
            elif name in ("shell", "exec_command", "container.exec"):
                cmd_val = args.get("cmd") or args.get("command") or ""
                cmd = " ".join(cmd_val) if isinstance(cmd_val, list) else str(cmd_val)
                turns.append([_classify_shell_cmd(cmd)])
            else:
                turns.append(["other"])
    return turns


def _extract_tool_error_texts(obj: dict, harness: str) -> list[str]:
    texts: list[str] = []
    if harness == "claude_code":
        content = (obj.get("message") or {}).get("content")
        if isinstance(content, list):
            for blk in content:
                if isinstance(blk, dict) and blk.get("type") == "tool_result":
                    raw = blk.get("content")
                    if isinstance(raw, str):
                        texts.append(raw)
                    elif isinstance(raw, list):
                        for item in raw:
                            if isinstance(item, dict) and isinstance(item.get("text"), str):
                                texts.append(item["text"])
    elif harness == "codex":
        payload = obj.get("payload") if isinstance(obj.get("payload"), dict) else obj
        if payload.get("type") == "function_call_output" and isinstance(payload.get("output"), str):
            texts.append(payload["output"])
    elif harness == "antigravity":
        if obj.get("type") != "GENERIC":
            return texts
        err = obj.get("error")
        if isinstance(err, str) and err:
            texts.append(err)
            return texts
        content = obj.get("content")
        if isinstance(content, str) and "Command exited with code " in content and "Command exited with code 0." not in content and "Command output:" in content:
            _, _, cmd_out = content.partition("Command output:")
            texts.append(cmd_out.lstrip("\r\n"))
    return texts


def count_tokgrep_errors(filepath: str, harness: str, cutoff_dt: dt.datetime | None = None) -> Counter[str]:
    errs: Counter[str] = Counter()
    with open(filepath, "r", encoding="utf-8", errors="ignore") as fh:
        for line in fh:
            if "unknown argument" not in line and "tokgrep error:" not in line and "refusing to walk" not in line:
                continue
            try:
                obj = json.loads(line)
            except json.JSONDecodeError:
                continue
            if not isinstance(obj, dict) or not _line_in_window(obj, cutoff_dt):
                continue
            for text in _extract_tool_error_texts(obj, harness):
                clean = text.replace("\r\n", "\n").replace("\r", "\n")
                if MCP_UNKNOWN_ARG_RE.search(clean):
                    errs["mcp_unknown_arg"] += 1
                if CLI_UNKNOWN_FLAG_RE.search(clean):
                    errs["cli_unknown_flag"] += 1
                if ROOT_WALK_ERR_RE.search(clean):
                    errs["root_walk_blocked"] += 1
    return errs


def audit_recent_sessions(hours: float, now_ts: float, home: pathlib.Path | None = None) -> dict:
    base = home or pathlib.Path.home()
    cutoff = now_ts - (hours * 3600.0)
    cutoff_dt = dt.datetime.fromtimestamp(cutoff, tz=dt.timezone.utc)
    sources = [
        ("claude_code", str(base / ".claude" / "projects" / "**" / "*.jsonl"), extract_turn_actions_claude),
        ("antigravity", str(base / ".gemini" / "antigravity" / "brain" / "*" / ".system_generated" / "logs" / "transcript.jsonl"), extract_turn_actions_agy),
        ("codex", str(base / ".codex" / "sessions" / "**" / "*.jsonl"), extract_turn_actions_codex),
    ]

    by_harness: dict[str, dict] = {}
    bypass_reasons: Counter[str] = Counter()
    error_turns: Counter[str] = Counter()
    chain_denom: Counter[str] = Counter()
    chain_numer: Counter[str] = Counter()

    for harness, pattern, extractor in sources:
        matched_files = [f for f in glob.glob(pattern, recursive=True) if os.path.isfile(f) and os.path.getmtime(f) >= cutoff]
        counts = Counter()
        active_sessions = 0
        for fpath in matched_files:
            error_turns.update(count_tokgrep_errors(fpath, harness, cutoff_dt=cutoff_dt))
            turns = extractor(fpath, cutoff_dt=cutoff_dt)
            if turns:
                active_sessions += 1
            for t_idx, turn_acts in enumerate(turns):
                nxt_has_read = (t_idx + 1 < len(turns)) and ("read" in turns[t_idx + 1])
                turn_buckets: set[str] = set()
                for act in turn_acts:
                    if act == "out_of_scope_shell":
                        counts["excluded_remote_or_pipe_grep"] += 1
                    elif act.startswith("shell_bypass:"):
                        reason = act.split(":", 1)[1]
                        counts["raw_shell_search"] += 1
                        bypass_reasons[reason] += 1
                        turn_buckets.add("raw_or_native")
                    elif act == "native_search":
                        counts["native_search"] += 1
                        turn_buckets.add("raw_or_native")
                    elif act in ("tokgrep_mcp", "tokgrep_cli", "tokgrep_scope"):
                        if act == "tokgrep_cli":
                            counts["tokgrep_cli"] += 1
                        else:
                            counts["tokgrep_mcp"] += 1
                        turn_buckets.add("tokgrep_scope" if act == "tokgrep_scope" else "tokgrep_non_scope")
                for b in turn_buckets:
                    chain_denom[b] += 1
                    if nxt_has_read:
                        chain_numer[b] += 1

        search_total = counts["tokgrep_mcp"] + counts["tokgrep_cli"] + counts["native_search"] + counts["raw_shell_search"]
        tok_total = counts["tokgrep_mcp"] + counts["tokgrep_cli"]
        by_harness[harness] = {
            "sessions_modified": active_sessions,
            "search_actions": search_total,
            "tokgrep_mcp": counts["tokgrep_mcp"],
            "tokgrep_cli": counts["tokgrep_cli"],
            "native_search": counts["native_search"],
            "raw_shell_search": counts["raw_shell_search"],
            "excluded_remote_or_pipe_grep": counts["excluded_remote_or_pipe_grep"],
            "tokgrep_share_pct": round(100.0 * tok_total / search_total, 2) if search_total else 0.0,
        }

    tot_sessions = sum(h["sessions_modified"] for h in by_harness.values())
    tot_searches = sum(h["search_actions"] for h in by_harness.values())
    tot_tok = sum(h["tokgrep_mcp"] + h["tokgrep_cli"] for h in by_harness.values())
    tot_excluded = sum(h["excluded_remote_or_pipe_grep"] for h in by_harness.values())

    chaining = {}
    for k in ("tokgrep_scope", "tokgrep_non_scope", "raw_or_native"):
        d = chain_denom[k]
        n = chain_numer[k]
        chaining[k] = {
            "searches": d,
            "followed_by_read": n,
            "follow_up_read_pct": round(100.0 * n / d, 2) if d else 0.0,
        }

    return {
        "window_hours": hours,
        "sessions_modified": tot_sessions,
        "search_actions": tot_searches,
        "tokgrep_actions": tot_tok,
        "excluded_remote_or_pipe_grep": tot_excluded,
        "tokgrep_adoption_pct": round(100.0 * tot_tok / tot_searches, 2) if tot_searches else 0.0,
        "tokgrep_error_turns": dict(error_turns.most_common()),
        "shell_bypass_reasons": dict(bypass_reasons.most_common()),
        "search_to_read_chaining": chaining,
        "by_harness": by_harness,
    }


def _fmt_hours(hours: float) -> str:
    return f"{int(hours)}h" if float(hours).is_integer() else f"{hours:g}h"


def derive_recommendations(cum: dict, last24: dict, sess: dict) -> list[str]:
    recs: list[str] = []
    w_lbl = _fmt_hours(float(sess.get("window_hours", 24.0)))
    w_compact = last24.get("by_mode", {}).get("compact") or cum.get("by_mode", {}).get("compact") or {}
    c_calls = max(1, int(w_compact.get("calls", 0) or 0))
    c_over = int(w_compact.get("tiny_result_overhead_calls", 0) or 0)
    tiny_pct = 100.0 * c_over / c_calls if w_compact else 0.0
    if tiny_pct >= 20.0:
        recs.append(
            f"Compact banner/context overhead ({w_lbl}): {c_over}/{c_calls} ({tiny_pct:.1f}%) compact calls emitted more bytes than raw grep (includes -C/-A/-B context expansions and multi-file headers)."
        )
    w_calls = max(1, int(last24.get("calls", 0) or cum["calls"]))
    w_unrec = int(last24.get("zero_hit_unrecovered", 0) if last24.get("calls") else cum["zero_hit_unrecovered"])
    w_rec = int(last24.get("fallback_recovered", 0) if last24.get("calls") else cum["fallback_recovered"])
    if w_unrec > 0:
        recs.append(
            f"Zero-hit queries ({w_lbl}): {w_rec} auto-recovered vs {w_unrec} unrecovered ({100.0 * w_unrec / w_calls:.1f}% of calls, including genuine absence checks)."
        )
    bypasses = sess.get("shell_bypass_reasons") or {}
    if bypasses:
        top_reason, top_cnt = next(iter(bypasses.items()))
        recs.append(
            f"Top {w_lbl} local shell-search bypass: '{top_reason}' ({top_cnt} local rg/grep/find calls across {sess['sessions_modified']} active transcripts; true local tokgrep share {sess['tokgrep_adoption_pct']:.1f}%, excluding {sess.get('excluded_remote_or_pipe_grep', 0)} remote/pipe greps)."
        )
    err_turns = sess.get("tokgrep_error_turns") or {}
    if err_turns:
        tot_errs = sum(err_turns.values())
        breakdown = ", ".join(f"{k}={v}" for k, v in err_turns.items())
        recs.append(
            f"CLI/MCP argument friction ({w_lbl}): {tot_errs} error turns detected ({breakdown})."
        )
    w_slow = int(last24.get("slow_gt_250ms", 0) if last24.get("calls") else cum["slow_gt_250ms"])
    if w_slow > 0:
        recs.append(
            f"{w_lbl} tail latency: {w_slow} calls exceeded 250ms ({w_lbl} p99={last24['p99_ms']}ms, max={last24['max_ms']}ms vs cumulative p99={cum['p99_ms']}ms)."
        )
    return recs


def build_daily_rows(events: list[dict], tz: ZoneInfo) -> list[dict]:
    by_day: dict[str, list[dict]] = defaultdict(list)
    for ev in events:
        dt_obj = ev.get("_dt")
        day_key = dt_obj.astimezone(tz).strftime("%Y-%m-%d") if dt_obj else "unknown"
        by_day[day_key].append(ev)

    rows: list[dict] = []
    for day_key in sorted(by_day.keys()):
        s = summarize_events(by_day[day_key])
        rows.append({
            "date": day_key,
            "calls": s["calls"],
            "mcp_calls": s["mcp_calls"],
            "cli_calls": s["cli_calls"],
            "unique_anonymized_repos": s["unique_anonymized_repos"],
            "p50_ms": s["p50_ms"],
            "p90_ms": s["p90_ms"],
            "p99_ms": s["p99_ms"],
            "raw_bytes": s["raw_bytes"],
            "capped_raw_bytes": s["capped_raw_bytes"],
            "emitted_bytes": s["emitted_bytes"],
            "saved_tokens_capped": s["saved_tokens_capped"],
            "saved_tokens_uncapped": s["saved_tokens_uncapped"],
            "raw_overflows_gt_46kb": s["raw_overflows_gt_46kb"],
            "emitted_overflows_gt_46kb": s["emitted_overflows_gt_46kb"],
            "fallback_recovered": s["fallback_recovered"],
            "zero_hit_unrecovered": s["zero_hit_unrecovered"],
            "tiny_result_overhead_calls": s["tiny_result_overhead_calls"],
        })
    assert sum(r["calls"] for r in rows) == len(events), "Daily rows failed bottom-up total check"
    return rows


def render_markdown(payload: dict) -> str:
    cum = payload["cumulative_telemetry"]
    w24 = payload["window_telemetry"]
    sess = payload["session_audit"]
    w_lbl = _fmt_hours(float(payload["window_hours"]))
    lines = [
        f"# tokgrep Telemetry & Session Digest ({payload['generated_at_local'][:16]} {payload['timezone']})",
        "",
        f"## 1. Deduplicated Telemetry (Last {w_lbl} vs Cumulative)",
        f"- **Invocations:** `{w24['calls']}` in last {w_lbl} (`{cum['calls']}` cumulative across `{cum['unique_anonymized_repos']}` anonymized repos; `{cum['mcp_calls']}` MCP / `{cum['cli_calls']}` CLI)",
        f"- **Latency:** {w_lbl} `p50={w24['p50_ms']}ms` / `p90={w24['p90_ms']}ms` / `p99={w24['p99_ms']}ms` | Cumulative `p50={cum['p50_ms']}ms` / `p90={cum['p90_ms']}ms` / `p99={cum['p99_ms']}ms`",
        f"- **Token Compression:** `{cum['saved_tokens_capped']:,}` capped prompt tokens saved (`{cum['capped_compression_pct']}%` <=46KB reduction; `{cum['large_query_compression_x']}x` compression on >=4KB results; `{cum['saved_tokens_uncapped']:,}` uncapped tokens saved)",
        f"- **Safety & Recovery:** `{cum['raw_overflows_gt_46kb']}` raw >46KB overflows avoided -> `{cum['emitted_overflows_gt_46kb']}` emitted | `{cum['fallback_recovered']}` zero-hit recoveries (`{cum['zero_hit_unrecovered']}` unrecovered 0-hit calls)",
        "",
        f"## 2. Cross-Harness Session Search Audit (Last {w_lbl})",
        f"- **Active Transcripts Scanned:** `{sess['sessions_modified']}` (`tokgrep` adoption: `{sess['tokgrep_actions']}/{sess['search_actions']}` = **`{sess['tokgrep_adoption_pct']}%`**)",
    ]
    for hname, hstat in sess["by_harness"].items():
        if hstat["sessions_modified"] > 0 or hstat["search_actions"] > 0:
            lines.append(
                f"  - `{hname}`: `{hstat['sessions_modified']}` transcripts, `{hstat['tokgrep_mcp'] + hstat['tokgrep_cli']}/{hstat['search_actions']}` tokgrep (`{hstat['tokgrep_share_pct']}%`), `{hstat['raw_shell_search']}` raw shell, `{hstat['native_search']}` built-in"
            )
    ch = sess["search_to_read_chaining"]
    lines.append(
        f"- **Search -> Immediate Read Follow-Up Rate:** `tokgrep_scope` `{ch['tokgrep_scope']['follow_up_read_pct']}%` (`{ch['tokgrep_scope']['followed_by_read']}/{ch['tokgrep_scope']['searches']}`) vs `tokgrep_search/other` `{ch['tokgrep_non_scope']['follow_up_read_pct']}%` vs `raw/native` `{ch['raw_or_native']['follow_up_read_pct']}%`"
    )
    if sess.get("tokgrep_error_turns"):
        errs = ", ".join(f"`{k}`={v}" for k, v in sess["tokgrep_error_turns"].items())
        lines.append(f"- **tokgrep Error Turns:** {errs}")
    if sess["shell_bypass_reasons"]:
        byp = ", ".join(f"`{k}`={v}" for k, v in sess["shell_bypass_reasons"].items())
        lines.append(f"- **Shell Bypass Classes:** {byp}")
    lines.extend(["", "## 3. Data-Backed Improvement Signals"])
    for rec in payload["recommendations"]:
        lines.append(f"- {rec}")
    return "\n".join(lines) + "\n"


def run_oss_audit_gate() -> list[str]:
    audit_path = REPO_ROOT / "scripts" / "oss_audit.py"
    spec = importlib.util.spec_from_file_location("oss_audit", audit_path)
    if spec is None or spec.loader is None:
        return ["failed to load scripts/oss_audit.py"]
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return list(mod.audit_repo(str(REPO_ROOT)))


def collect(
    hours: float = 24.0,
    tz_name: str = "Europe/Madrid",
    telemetry_paths: list[pathlib.Path] | None = None,
    home_dir: pathlib.Path | None = None,
    now_utc: dt.datetime | None = None,
) -> tuple[dict, list[dict]]:
    tz = ZoneInfo(tz_name)
    now = now_utc or dt.datetime.now(dt.timezone.utc)
    cutoff_dt = now - dt.timedelta(hours=hours)
    base = home_dir or pathlib.Path.home()
    tpaths = telemetry_paths if telemetry_paths is not None else [
        base / ".cache" / "tokgrep" / "telemetry.jsonl",
        base / ".cache" / "agrep" / "telemetry.jsonl",
    ]

    events = load_deduped_events(tpaths)
    recent_events = [e for e in events if e["_dt"] is not None and e["_dt"] >= cutoff_dt]
    cum = summarize_events(events)
    w24 = summarize_events(recent_events)
    daily_rows = build_daily_rows(events, tz)
    sess = audit_recent_sessions(hours=hours, now_ts=now.timestamp(), home=base)
    recs = derive_recommendations(cum, w24, sess)

    payload = {
        "schema_version": 1,
        "generated_at_utc": now.strftime("%Y-%m-%dT%H:%M:%SZ"),
        "generated_at_local": now.astimezone(tz).isoformat(),
        "timezone": tz_name,
        "window_hours": hours,
        "window_start_utc": cutoff_dt.strftime("%Y-%m-%dT%H:%M:%SZ"),
        "window_end_utc": now.strftime("%Y-%m-%dT%H:%M:%SZ"),
        "counting_notes": {
            "dedup_key": ["ts", "normalized_cmd", "repo_id", "raw_bytes", "emitted_bytes", "files_matched"],
            "truncation_ceiling_bytes": HARNESS_TRUNCATION_BYTES,
            "privacy_policy": "Anonymized aggregate distributions only; zero repo names, paths, queries, or identifiers.",
        },
        "cumulative_telemetry": cum,
        "window_telemetry": w24,
        "session_audit": sess,
        "recommendations": recs,
    }
    return payload, daily_rows


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--hours", type=float, default=24.0)
    ap.add_argument("--tz", default="Europe/Madrid")
    ap.add_argument("--write", action="store_true", help="Write anonymized snapshots and verify oss_audit.py")
    args = ap.parse_args()

    payload, daily_rows = collect(hours=args.hours, tz_name=args.tz)
    if args.write:
        SNAPSHOT_DIR.mkdir(parents=True, exist_ok=True)
        latest_path = SNAPSHOT_DIR / "latest.json"
        daily_path = SNAPSHOT_DIR / "daily_rollup.jsonl"
        latest_path.write_text(json.dumps(payload, indent=2) + "\n", encoding="utf-8")
        with daily_path.open("w", encoding="utf-8") as fh:
            for row in daily_rows:
                fh.write(json.dumps(row) + "\n")

        findings = run_oss_audit_gate()
        if findings:
            sys.stderr.write("OSS_AUDIT_FAIL after snapshot write:\n" + "\n".join(findings) + "\n")
            return 1

    sys.stdout.write(render_markdown(payload))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
