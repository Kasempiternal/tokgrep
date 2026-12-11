#!/usr/bin/env python3
"""Reproducible public OSS benchmark suite for tokgrep.

Measures four conference-grade dimensions across public repositories:
  1. Multi-language primary definition recall, all-references recall, and
     distinct-file coverage @ 4,800 B (~1,200 tokens) with exact McNemar p-values.
  2. Exact Equation 4 scoring component ablation on held-out clipped symbols.
  3. Byte-to-token estimator calibration: ceil(bytes/4) vs exact tiktoken BPE
     (cl100k_base and o200k_base) across search, scope, batch, outline, map, and rg.
  4. Public W1-W7 latency & token microbenchmarks (cold first run + 9 warm runs
     with median and IQR) comparing naive and skilled rg/git-grep baselines against
     tokgrep CLI and persistent MCP.
"""
from __future__ import annotations

import argparse
from concurrent.futures import ThreadPoolExecutor
import importlib
import json
import math
import os
import re
import shutil
import statistics
import subprocess
import sys
import time
from typing import Any

BENCH_ENV = {**os.environ, "TOKGREP_NO_TELEMETRY": "1"}
SKIP_DIRS = {
    ".git",
    "dist",
    "node_modules",
    ".build",
    "DerivedData",
    ".venv",
    "__pycache__",
    "vendor",
    "target",
    "docs_src",
}

LANG_DEF_PATTERNS: dict[str, list[re.Pattern[str]]] = {
    ".go": [
        re.compile(r"^func\s+(?:\([^)]+\)\s+)?([A-Za-z_][A-Za-z0-9_]{3,})\b"),
        re.compile(r"^type\s+([A-Za-z_][A-Za-z0-9_]{3,})\s+(?:struct|interface|func|\w)"),
    ],
    ".rs": [
        re.compile(r"^\s*(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(?:unsafe\s+)?fn\s+([A-Za-z_][A-Za-z0-9_]{3,})\b"),
        re.compile(r"^\s*(?:pub(?:\([^)]*\))?\s+)?(?:struct|enum|trait|type)\s+([A-Za-z_][A-Za-z0-9_]{3,})\b"),
    ],
    ".py": [
        re.compile(r"^\s*(?:async\s+)?def\s+([A-Za-z_][A-Za-z0-9_]{3,})\b"),
        re.compile(r"^\s*class\s+([A-Za-z_][A-Za-z0-9_]{3,})\b"),
    ],
    ".ts": [
        re.compile(r"^\s*(?:export\s+)?(?:default\s+)?(?:abstract\s+)?(?:class|interface|type|enum)\s+([A-Za-z_][A-Za-z0-9_]{3,})\b"),
        re.compile(r"^\s*(?:export\s+)?(?:default\s+)?(?:async\s+)?function\*?\s+([A-Za-z_][A-Za-z0-9_]{3,})\b"),
    ],
    ".tsx": [
        re.compile(r"^\s*(?:export\s+)?(?:default\s+)?(?:abstract\s+)?(?:class|interface|type|enum)\s+([A-Za-z_][A-Za-z0-9_]{3,})\b"),
        re.compile(r"^\s*(?:export\s+)?(?:default\s+)?(?:async\s+)?function\*?\s+([A-Za-z_][A-Za-z0-9_]{3,})\b"),
    ],
    ".swift": [
        re.compile(r"^\s*(?:public|private|internal|fileprivate|open|final|actor|\s)*(?:class|struct|enum|protocol|actor)\s+([A-Za-z_][A-Za-z0-9_]{3,})\b"),
        re.compile(r"^\s*(?:public|private|internal|fileprivate|open|static|class|override|\s)*func\s+([A-Za-z_][A-Za-z0-9_]{3,})\b"),
    ],
}

RG_LINE_RE = re.compile(r"^([^:\n]+):(\d+):(.*)$")
TG_LINE_NUM_RE = re.compile(r"(?:^|[\s:])L(\d+)(?:-(\d+))?★?(?:\s+\[[^\]]+\])?:")


def est_tokens(text: str) -> int:
    return math.ceil(len(text.encode("utf-8", errors="replace")) / 4)


def load_tiktoken_encoders() -> dict[str, Any]:
    encoders: dict[str, Any] = {}
    try:
        tk = importlib.import_module("tiktoken")
    except ImportError:
        return encoders
    for name in ("cl100k_base", "o200k_base"):
        try:
            encoders[name] = tk.get_encoding(name)
        except Exception:
            continue
    return encoders


def count_bpe(text: str, enc: Any) -> int:
    return len(enc.encode(text, disallowed_special=()))


def is_test_path(rel_path: str) -> bool:
    lower = rel_path.lower()
    return (
        "_test." in lower
        or ".test." in lower
        or ".spec." in lower
        or lower.startswith(("tests/", "test/"))
        or "/tests/" in lower
        or "/__tests__/" in lower
        or lower.endswith("tests.swift")
        or os.path.basename(lower).startswith("test_")
    )


def is_src_path(rel_path: str) -> bool:
    lower = rel_path.lower()
    return (
        lower.startswith(("src/", "sources/", "internal/", "pkg/", "cmd/", "lib/", "app/"))
        or "/src/" in lower
        or "/crates/" in lower
    )


def is_src_path_exact_go(rel_path: str) -> bool:
    lower = rel_path.lower()
    return (
        lower.startswith(("src/", "sources/", "internal/", "pkg/", "cmd/", "lib/", "app/"))
        or "/src/" in lower
    )


def is_doc_path(rel_path: str) -> bool:
    ext = os.path.splitext(rel_path.lower())[1]
    return ext in {".md", ".txt", ".rst", ".json", ".yaml", ".yml", ".toml"}


def is_fixture_path(rel_path: str) -> bool:
    lower = rel_path.lower()
    return any(tok in lower for tok in ("fixture", "mock", "snapshot", "example"))


def is_def_line_for_sym(rel_path: str, line_text: str, sym: str) -> bool:
    ext = os.path.splitext(rel_path)[1].lower()
    pats = LANG_DEF_PATTERNS.get(ext)
    if not pats:
        return False
    for pat in pats:
        m = pat.match(line_text)
        if m and m.group(1) == sym:
            return True
    return False


def is_whole_word(line_text: str, sym: str) -> bool:
    return re.search(rf"(?<![A-Za-z0-9_]){re.escape(sym)}(?![A-Za-z0-9_])", line_text) is not None


def exact_mcnemar_p(b: int, c: int) -> float:
    disc = b + c
    if disc == 0:
        return 1.0
    k = min(b, c)
    return min(1.0, 2.0 * sum(math.comb(disc, i) for i in range(k + 1)) / (2**disc))


def quartiles(values: list[float]) -> dict[str, float]:
    if not values:
        return {"median": 0.0, "q1": 0.0, "q3": 0.0, "iqr": 0.0, "mean": 0.0}
    s = sorted(values)
    n = len(s)
    med = statistics.median(s)
    if n >= 4:
        qs = statistics.quantiles(s, n=4, method="inclusive")
        q1, q3 = qs[0], qs[2]
    else:
        q1, q3 = s[0], s[-1]
    return {
        "median": round(med, 3),
        "q1": round(q1, 3),
        "q3": round(q3, 3),
        "iqr": round(q3 - q1, 3),
        "mean": round(statistics.fmean(s), 3),
    }


def git_head_sha(repo: str) -> str:
    p = subprocess.run(["git", "-C", repo, "rev-parse", "--short", "HEAD"], capture_output=True, text=True)
    return p.stdout.strip() if p.returncode == 0 else "unknown"


def count_repo_files(repo: str) -> int:
    total = 0
    for root, dirs, files in os.walk(repo):
        dirs[:] = [d for d in dirs if d not in SKIP_DIRS]
        total += len(files)
    return total


def discover_definitions(repo: str, allowed_exts: set[str], rg_bin: str) -> list[tuple[str, list[tuple[str, int]]]]:
    """Discover non-test symbol definitions strictly across rg-visible (.gitignore-respecting) files."""
    p = subprocess.run([rg_bin, "--files", "--sort", "path"], capture_output=True, text=True, env=BENCH_ENV, cwd=repo)
    defs: dict[str, list[tuple[str, int]]] = {}
    for raw_path in p.stdout.splitlines():
        rel_p = raw_path[2:] if raw_path.startswith("./") else raw_path
        rel_p = rel_p.replace("\\", "/")
        parts = rel_p.split("/")
        if any(seg in SKIP_DIRS for seg in parts):
            continue
        ext = os.path.splitext(rel_p)[1].lower()
        if ext not in allowed_exts or is_test_path(rel_p) or is_fixture_path(rel_p):
            continue
        pats = LANG_DEF_PATTERNS.get(ext)
        if not pats:
            continue
        abs_p = os.path.join(repo, rel_p)
        try:
            with open(abs_p, "r", encoding="utf-8") as fh:
                for idx, line in enumerate(fh, 1):
                    for pat in pats:
                        m = pat.match(line)
                        if m:
                            sym = m.group(1)
                            if not sym.startswith("__"):
                                defs.setdefault(sym, []).append((rel_p, idx))
                            break
        except (UnicodeDecodeError, OSError):
            continue
    return sorted(defs.items())


def parse_rg_output(stdout: str, repo_prefix: str) -> list[tuple[str, int, str]]:
    rows: list[tuple[str, int, str]] = []
    for raw in stdout.splitlines():
        if raw.startswith(repo_prefix):
            raw = raw[len(repo_prefix) :]
        elif raw.startswith("./"):
            raw = raw[2:]
        m = RG_LINE_RE.match(raw)
        if not m:
            continue
        rows.append((m.group(1), int(m.group(2)), m.group(3)))
    return rows


def parse_tokgrep_lines(output: str) -> tuple[set[tuple[str, int]], set[str]]:
    refs: set[tuple[str, int]] = set()
    files: set[str] = set()
    cur_file: str | None = None
    for raw in output.splitlines():
        s = raw.strip()
        if not s or s.startswith("#") or s.startswith("---"):
            continue
        if not raw.startswith(" "):
            m_micro = re.match(r"^([^\s:]+?)\*?:L(\d+)(?:-(\d+))?★?(?:\s+\[[^\]]+\])?:", raw)
            if m_micro:
                rel = m_micro.group(1)
                ln = int(m_micro.group(2))
                files.add(rel)
                refs.add((rel, ln))
                cur_file = rel
                continue
            hdr = s.split(" (", 1)[0].rstrip(":").rstrip("*")
            if "/" in hdr or "." in hdr:
                cur_file = hdr
                files.add(hdr)
            continue
        if cur_file:
            m_ln = TG_LINE_NUM_RE.search(s)
            if m_ln:
                refs.add((cur_file, int(m_ln.group(1))))
    return refs, files


def tokgrep_contains_def(output: str, def_rel: str, def_ln: int) -> bool:
    line_re = re.compile(rf"(?:^|[\s:])L{def_ln}(?:-\d+)?★?(?:\s+\[[^\]]+\])?:")
    in_target_file = False
    for raw in output.splitlines():
        s = raw.strip()
        if not s or s.startswith("#") or s.startswith("---"):
            continue
        if not raw.startswith(" "):
            for pfx in (f"{def_rel}:", f"{def_rel}*:"):
                if raw.startswith(pfx) and line_re.search(raw[len(pfx) :]):
                    return True
            hdr = s.split(" (", 1)[0].rstrip(":").rstrip("*")
            in_target_file = hdr == def_rel
            continue
        if in_target_file and line_re.search(s):
            return True
    return False


def simulate_ablation_variant(
    sym: str,
    def_locs: list[tuple[str, int]],
    by_file: dict[str, list[tuple[int, str, bool, bool]]],
    variant: str,
    byte_cap: int,
) -> tuple[bool, bool, float, float]:
    """Return (def_found_at_cap, top1_is_def_file, mrr_def_file, file_coverage_at_cap)."""
    def_set = set(def_locs)
    def_files = {r for r, _ in def_locs}
    file_entries: list[tuple[int, int, str, list[tuple[int, str, bool, bool]]]] = []
    for rel, matches in by_file.items():
        def_word_cnt = sum(1 for _, _, is_d, is_w in matches if is_d and is_w)
        word_cnt = sum(1 for _, _, _, is_w in matches if is_w)
        hit_density = min(len(matches) * 3, 24)
        src_b = 30 if is_src_path_exact_go(rel) else 0
        test_p = -20 if is_test_path(rel) else 0
        doc_p = -25 if is_doc_path(rel) else 0
        fix_p = -20 if is_fixture_path(rel) else 0
        def_b = (100 + min(def_word_cnt * 15, 60)) if def_word_cnt > 0 else 0
        word_b = (45 + min(word_cnt * 4, 20)) if word_cnt > 0 else 0

        if variant in ("A0_rg_path_uncapped", "A1_path_plus_5hit_cap"):
            score = 0
        elif variant == "A2_hit_density":
            score = 50 + hit_density
        elif variant == "A3_path_priors":
            score = 50 + src_b + test_p + doc_p + fix_p + hit_density
        elif variant == "A4_whole_word":
            score = 50 + word_b + hit_density
        elif variant == "A5_def_word":
            score = 50 + def_b + hit_density
        elif variant == "A6_def_plus_word":
            score = 50 + def_b + word_b + hit_density
        elif variant == "A7_full_eq4":
            score = 50 + def_b + word_b + src_b + test_p + doc_p + fix_p + hit_density
        else:
            raise ValueError(f"Unknown variant: {variant}")
        file_entries.append((score, len(matches), rel, matches))

    if variant in ("A0_rg_path_uncapped", "A1_path_plus_5hit_cap"):
        file_entries.sort(key=lambda x: x[2])
    else:
        file_entries.sort(key=lambda x: (-x[0], -x[1], x[2]))

    top1 = bool(file_entries and file_entries[0][2] in def_files)
    mrr = 0.0
    for rank, (_, _, rel, _) in enumerate(file_entries, 1):
        if rel in def_files:
            mrr = 1.0 / rank
            break

    used_bytes = 48
    def_found = False
    surfaced_files: set[str] = set()
    cap_per_file = None if variant == "A0_rg_path_uncapped" else 5

    for _, total_hits, rel, matches in file_entries:
        hdr_bytes = len(rel.encode("utf-8")) + 14
        if used_bytes + hdr_bytes > byte_cap:
            break
        used_bytes += hdr_bytes
        surfaced_files.add(rel)

        if cap_per_file is None:
            ordered = matches
        else:
            prioritized = sorted(matches, key=lambda m: (not (m[2] and m[3]), not m[3], m[0]))
            ordered = sorted(prioritized[:cap_per_file], key=lambda m: m[0])

        for ln, text, is_d, _ in ordered:
            snippet = text.strip()[:140]
            line_b = len(f"  L{ln}{'★' if is_d else ''}: {snippet}\n".encode("utf-8"))
            if used_bytes + line_b > byte_cap:
                return (def_found, top1, mrr, len(surfaced_files) / max(1, len(by_file)))
            used_bytes += line_b
            if (rel, ln) in def_set:
                def_found = True

    return (def_found, top1, mrr, len(surfaced_files) / max(1, len(by_file)))


ABLATION_VARIANTS = [
    "A0_rg_path_uncapped",
    "A1_path_plus_5hit_cap",
    "A2_hit_density",
    "A3_path_priors",
    "A4_whole_word",
    "A5_def_word",
    "A6_def_plus_word",
    "A7_full_eq4",
]


def eval_repo_recall_and_ablation(
    repo_name: str,
    lang_label: str,
    repo_path: str,
    allowed_exts: set[str],
    tokgrep_bin: str,
    rg_bin: str,
    byte_cap: int,
    min_hits: int,
    workers: int,
    encoders: dict[str, Any],
) -> tuple[dict[str, Any], list[dict[str, Any]], list[dict[str, Any]]]:
    repo = os.path.realpath(repo_path)
    repo_prefix = repo + "/"
    candidates = discover_definitions(repo, allowed_exts, rg_bin)

    def eval_one(item: tuple[str, list[tuple[str, int]]]) -> dict[str, Any] | None:
        sym, def_locs = item
        p_rg = subprocess.run(
            [rg_bin, "-n", "--sort", "path", "--max-columns", "180", sym],
            capture_output=True,
            text=True,
            env=BENCH_ENV,
            cwd=repo,
        )
        raw_out = p_rg.stdout
        if raw_out.count("\n") < min_hits:
            return None
        full_rows = parse_rg_output(raw_out, repo_prefix)
        if len(full_rows) < min_hits:
            return None

        raw_b = raw_out.encode("utf-8", errors="replace")
        clipped = len(raw_b) > byte_cap
        rg_capped_str = raw_b[:byte_cap].decode("utf-8", errors="ignore")
        rg_capped_rows = parse_rg_output(rg_capped_str, repo_prefix)
        rg_capped_refs = {(r, l) for r, l, _ in rg_capped_rows}
        rg_capped_files = {r for r, _, _ in rg_capped_rows}
        rg_def_found = any((drel, dln) in rg_capped_refs for drel, dln in def_locs)

        # Skilled baseline: rg -n -m 3 --sort path --max-columns 180 | head -c 4800 (repo-relative cwd)
        p_rgm3 = subprocess.run(
            [rg_bin, "-n", "-m", "3", "--sort", "path", "--max-columns", "180", sym],
            capture_output=True,
            text=True,
            env=BENCH_ENV,
            cwd=repo,
        )
        rgm3_b = p_rgm3.stdout.encode("utf-8", errors="replace")[:byte_cap].decode("utf-8", errors="ignore")
        rgm3_rows = parse_rg_output(rgm3_b, repo_prefix)
        rgm3_refs = {(r, l) for r, l, _ in rgm3_rows}
        rgm3_files = {r for r, _, _ in rgm3_rows}
        rgm3_def_found = any((drel, dln) in rgm3_refs for drel, dln in def_locs)

        p_tg = subprocess.run(
            [tokgrep_bin, "--budget", str(byte_cap // 4), sym, "."],
            capture_output=True,
            text=True,
            env=BENCH_ENV,
            cwd=repo,
        )
        tg_out = p_tg.stdout
        tg_out_b = tg_out.encode("utf-8", errors="replace")
        tg_over_cap = len(tg_out_b) > byte_cap
        tg_hardcap_out = tg_out_b[:byte_cap].decode("utf-8", errors="ignore")
        tg_def_found = any(tokgrep_contains_def(tg_out, drel, dln) for drel, dln in def_locs)
        tg_hardcap_def_found = any(tokgrep_contains_def(tg_hardcap_out, drel, dln) for drel, dln in def_locs)
        tg_refs, tg_files = parse_tokgrep_lines(tg_out)
        tg_hc_refs, tg_hc_files = parse_tokgrep_lines(tg_hardcap_out)

        full_ref_set = {(r, l) for r, l, _ in full_rows}
        full_file_set = {r for r, _, _ in full_rows}

        rg_all_ref_rec = len(rg_capped_refs & full_ref_set) / max(1, len(full_ref_set))
        rgm3_all_ref_rec = len(rgm3_refs & full_ref_set) / max(1, len(full_ref_set))
        tg_all_ref_rec = len(tg_refs & full_ref_set) / max(1, len(full_ref_set))
        tg_hc_all_ref_rec = len(tg_hc_refs & full_ref_set) / max(1, len(full_ref_set))
        rg_file_cov = len(rg_capped_files & full_file_set) / max(1, len(full_file_set))
        rgm3_file_cov = len(rgm3_files & full_file_set) / max(1, len(full_file_set))
        tg_file_cov = len(tg_files & full_file_set) / max(1, len(full_file_set))
        tg_hc_file_cov = len(tg_hc_files & full_file_set) / max(1, len(full_file_set))

        ablation_res: dict[str, tuple[bool, bool, float, float]] | None = None
        if clipped:
            by_file: dict[str, list[tuple[int, str, bool, bool]]] = {}
            for rel, ln, txt in full_rows:
                is_d = is_def_line_for_sym(rel, txt, sym)
                is_w = is_whole_word(txt, sym)
                by_file.setdefault(rel, []).append((ln, txt, is_d, is_w))
            if any(drel in by_file for drel, _ in def_locs):
                ablation_res = {
                    v: simulate_ablation_variant(sym, def_locs, by_file, v, byte_cap)
                    for v in ABLATION_VARIANTS
                }

        tok_sample = None
        if encoders and clipped:
            tok_sample = {
                "repo": repo_name,
                "lang": lang_label,
                "sym": sym,
                "tg_bytes": len(tg_out.encode("utf-8", errors="replace")),
                "tg_est": est_tokens(tg_out),
                "tg_cl100k": count_bpe(tg_out, encoders["cl100k_base"]) if "cl100k_base" in encoders else None,
                "tg_o200k": count_bpe(tg_out, encoders["o200k_base"]) if "o200k_base" in encoders else None,
                "rg_bytes": len(rg_capped_str.encode("utf-8", errors="replace")),
                "rg_est": est_tokens(rg_capped_str),
                "rg_cl100k": count_bpe(rg_capped_str, encoders["cl100k_base"]) if "cl100k_base" in encoders else None,
                "rg_o200k": count_bpe(rg_capped_str, encoders["o200k_base"]) if "o200k_base" in encoders else None,
            }

        return {
            "sym": sym,
            "single_def": len(def_locs) == 1,
            "clipped": clipped,
            "total_hits": len(full_ref_set),
            "total_files": len(full_file_set),
            "rg_def": rg_def_found,
            "rgm3_def": rgm3_def_found,
            "tg_def": tg_def_found,
            "tg_hc_def": tg_hardcap_def_found,
            "tg_over_cap": tg_over_cap,
            "rg_ref_rec": rg_all_ref_rec,
            "rgm3_ref_rec": rgm3_all_ref_rec,
            "tg_ref_rec": tg_all_ref_rec,
            "tg_hc_ref_rec": tg_hc_all_ref_rec,
            "rg_file_cov": rg_file_cov,
            "rgm3_file_cov": rgm3_file_cov,
            "tg_file_cov": tg_file_cov,
            "tg_hc_file_cov": tg_hc_file_cov,
            "ablation": ablation_res,
            "tok_sample": tok_sample,
        }

    rows: list[dict[str, Any]] = []
    with ThreadPoolExecutor(max_workers=max(1, workers)) as pool:
        for res in pool.map(eval_one, candidates):
            if res is not None:
                rows.append(res)

    def summarize_subset(sub: list[dict[str, Any]]) -> dict[str, Any]:
        n = len(sub)
        if n == 0:
            return {"n": 0}
        rg_hits = sum(1 for r in sub if r["rg_def"])
        rgm3_hits = sum(1 for r in sub if r["rgm3_def"])
        tg_hits = sum(1 for r in sub if r["tg_def"])
        tg_hc_hits = sum(1 for r in sub if r["tg_hc_def"])
        tg_over_cap_cnt = sum(1 for r in sub if r["tg_over_cap"])
        tg_only = sum(1 for r in sub if r["tg_def"] and not r["rg_def"])
        rg_only = sum(1 for r in sub if r["rg_def"] and not r["tg_def"])
        tg_vs_m3_only = sum(1 for r in sub if r["tg_def"] and not r["rgm3_def"])
        m3_vs_tg_only = sum(1 for r in sub if r["rgm3_def"] and not r["tg_def"])
        tg_hc_only = sum(1 for r in sub if r["tg_hc_def"] and not r["rg_def"])
        rg_only_vs_hc = sum(1 for r in sub if r["rg_def"] and not r["tg_hc_def"])
        tg_hc_vs_m3_only = sum(1 for r in sub if r["tg_hc_def"] and not r["rgm3_def"])
        m3_vs_tg_hc_only = sum(1 for r in sub if r["rgm3_def"] and not r["tg_hc_def"])
        return {
            "n": n,
            "rg_def_hits": rg_hits,
            "rg_def_pct": round(100.0 * rg_hits / n, 2),
            "rgm3_def_hits": rgm3_hits,
            "rgm3_def_pct": round(100.0 * rgm3_hits / n, 2),
            "tg_def_hits": tg_hits,
            "tg_def_pct": round(100.0 * tg_hits / n, 2),
            "tg_hardcap_def_hits": tg_hc_hits,
            "tg_hardcap_def_pct": round(100.0 * tg_hc_hits / n, 2),
            "tg_over_cap_count": tg_over_cap_cnt,
            "tg_only": tg_only,
            "rg_only": rg_only,
            "mcnemar_p": exact_mcnemar_p(tg_only, rg_only),
            "tg_only_vs_rgm3": tg_vs_m3_only,
            "rgm3_only_vs_tg": m3_vs_tg_only,
            "mcnemar_p_vs_rgm3": exact_mcnemar_p(tg_vs_m3_only, m3_vs_tg_only),
            "tg_hc_only": tg_hc_only,
            "rg_only_vs_hc": rg_only_vs_hc,
            "mcnemar_p_hardcap": exact_mcnemar_p(tg_hc_only, rg_only_vs_hc),
            "tg_hc_only_vs_rgm3": tg_hc_vs_m3_only,
            "rgm3_only_vs_tg_hc": m3_vs_tg_hc_only,
            "mcnemar_p_hardcap_vs_rgm3": exact_mcnemar_p(tg_hc_vs_m3_only, m3_vs_tg_hc_only),
            "rg_all_ref_mean_pct": round(100.0 * statistics.fmean(r["rg_ref_rec"] for r in sub), 2),
            "rgm3_all_ref_mean_pct": round(100.0 * statistics.fmean(r["rgm3_ref_rec"] for r in sub), 2),
            "tg_all_ref_mean_pct": round(100.0 * statistics.fmean(r["tg_ref_rec"] for r in sub), 2),
            "tg_hardcap_all_ref_mean_pct": round(100.0 * statistics.fmean(r["tg_hc_ref_rec"] for r in sub), 2),
            "rg_file_cov_mean_pct": round(100.0 * statistics.fmean(r["rg_file_cov"] for r in sub), 2),
            "rgm3_file_cov_mean_pct": round(100.0 * statistics.fmean(r["rgm3_file_cov"] for r in sub), 2),
            "tg_file_cov_mean_pct": round(100.0 * statistics.fmean(r["tg_file_cov"] for r in sub), 2),
            "tg_hardcap_file_cov_mean_pct": round(100.0 * statistics.fmean(r["tg_hc_file_cov"] for r in sub), 2),
        }

    clipped_rows = [r for r in rows if r["clipped"]]
    ablation_rows = [r for r in clipped_rows if r["ablation"] is not None]
    tok_samples = [r["tok_sample"] for r in clipped_rows if r["tok_sample"] is not None]

    repo_summary = {
        "repo": repo_name,
        "language": lang_label,
        "commit": git_head_sha(repo),
        "file_count": count_repo_files(repo),
        "discovered_defs": len(candidates),
        "all_min_hits": summarize_subset(rows),
        "clipped_over_cap": summarize_subset(clipped_rows),
    }
    return repo_summary, ablation_rows, tok_samples


def aggregate_ablation(ablation_rows: list[dict[str, Any]]) -> dict[str, Any]:
    n = len(ablation_rows)
    if n == 0:
        return {"n": 0, "variants": {}}
    out: dict[str, Any] = {"n": n, "variants": {}}
    for v in ABLATION_VARIANTS:
        vals = [r["ablation"][v] for r in ablation_rows]
        def_hits = sum(1 for x in vals if x[0])
        top1_hits = sum(1 for x in vals if x[1])
        mrr = statistics.fmean(x[2] for x in vals)
        fcov = statistics.fmean(x[3] for x in vals)
        out["variants"][v] = {
            "def_recall_hits": def_hits,
            "def_recall_pct": round(100.0 * def_hits / n, 2),
            "top1_file_pct": round(100.0 * top1_hits / n, 2),
            "mrr": round(mrr, 4),
            "file_cov_pct": round(100.0 * fcov, 2),
        }
    tg_live = sum(1 for r in ablation_rows if r["tg_def"])
    rg_live = sum(1 for r in ablation_rows if r["rg_def"])
    out["live_binary_reference"] = {
        "rg_capped_def_hits": rg_live,
        "rg_capped_def_pct": round(100.0 * rg_live / n, 2),
        "tokgrep_v150_def_hits": tg_live,
        "tokgrep_v150_def_pct": round(100.0 * tg_live / n, 2),
    }
    return out


class McpClient:
    def __init__(self, tokgrep_bin: str, cwd: str | None = None) -> None:
        self.proc = subprocess.Popen(
            [tokgrep_bin, "mcp"],
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            bufsize=1,
            env=BENCH_ENV,
            cwd=cwd,
        )
        self._id = 0
        self._rpc(
            "initialize",
            {
                "protocolVersion": "2024-11-05",
                "capabilities": {},
                "clientInfo": {"name": "bench_public_suite", "version": "1.0"},
            },
        )
        assert self.proc.stdin is not None
        self.proc.stdin.write(json.dumps({"jsonrpc": "2.0", "method": "notifications/initialized", "params": {}}) + "\n")
        self.proc.stdin.flush()

    def _rpc(self, method: str, params: dict[str, Any]) -> dict[str, Any]:
        assert self.proc.stdin is not None and self.proc.stdout is not None
        self._id += 1
        rid = self._id
        self.proc.stdin.write(json.dumps({"jsonrpc": "2.0", "id": rid, "method": method, "params": params}) + "\n")
        self.proc.stdin.flush()
        while True:
            ln = self.proc.stdout.readline()
            if not ln:
                raise RuntimeError("tokgrep mcp exited unexpectedly")
            msg = json.loads(ln)
            if msg.get("id") == rid:
                return msg

    def call_once(self, tool: str, args: dict[str, Any]) -> tuple[float, str]:
        t0 = time.perf_counter()
        r = self._rpc("tools/call", {"name": tool, "arguments": args})
        ms = (time.perf_counter() - t0) * 1000.0
        content = (r.get("result") or {}).get("content") or []
        text = "\n".join(c.get("text", "") for c in content if isinstance(c, dict))
        return ms, text

    def bench_call(self, tool: str, args: dict[str, Any], warm_iters: int, encoders: dict[str, Any]) -> tuple[dict[str, Any], str]:
        cold_ms, last_out = self.call_once(tool, args)
        times: list[float] = []
        for _ in range(warm_iters):
            ms, last_out = self.call_once(tool, args)
            times.append(ms)
        return format_timing_entry(cold_ms, times, last_out, encoders), last_out

    def close(self) -> None:
        self.proc.terminate()
        self.proc.wait(timeout=2)


def format_timing_entry(cold_ms: float, warm_times: list[float], text: str, encoders: dict[str, Any]) -> dict[str, Any]:
    b = len(text.encode("utf-8", errors="replace"))
    q = quartiles(warm_times)
    entry: dict[str, Any] = {
        "cold_ms": round(cold_ms, 2),
        "median_ms": round(q["median"], 2),
        "q1_ms": round(q["q1"], 2),
        "q3_ms": round(q["q3"], 2),
        "iqr_ms": round(q["iqr"], 2),
        "bytes": b,
        "est_tokens": est_tokens(text),
    }
    if "cl100k_base" in encoders:
        entry["cl100k_tokens"] = count_bpe(text, encoders["cl100k_base"])
    if "o200k_base" in encoders:
        entry["o200k_tokens"] = count_bpe(text, encoders["o200k_base"])
    return entry


def bench_cmds(
    cmds: list[list[str]],
    warm_iters: int,
    encoders: dict[str, Any],
    cwd: str | None = None,
    timeout: float = 20.0,
) -> tuple[dict[str, Any], str]:
    def run_once() -> tuple[float, str]:
        t0 = time.perf_counter()
        chunks: list[str] = []
        for c in cmds:
            p = subprocess.run(c, capture_output=True, text=True, timeout=timeout, env=BENCH_ENV, cwd=cwd)
            chunks.append(p.stdout)
        return (time.perf_counter() - t0) * 1000.0, "\n".join(chunks)

    cold_ms, last_out = run_once()
    times: list[float] = []
    for _ in range(warm_iters):
        ms, last_out = run_once()
        times.append(ms)
    return format_timing_entry(cold_ms, times, last_out, encoders), last_out


def pick_w1_w7_targets(repo: str, allowed_exts: set[str], rg_bin: str) -> dict[str, Any]:
    """Deterministically pick real symbols and files for W1-W7 on a public repo."""
    defs = discover_definitions(repo, allowed_exts, rg_bin)
    medium_sym = None
    high_sym = None
    batch_syms: list[str] = []
    scope_sym = None
    slice_files: list[str] = []

    for sym, locs in defs:
        rel, ln = locs[0]
        if len(batch_syms) >= 5 and medium_sym and high_sym and scope_sym:
            break
        p = subprocess.run([rg_bin, "-n", "--max-columns", "180", sym], capture_output=True, text=True, env=BENCH_ENV, cwd=repo)
        cnt = p.stdout.count("\n")
        if 15 <= cnt <= 45 and not medium_sym:
            medium_sym = sym
        elif 80 <= cnt <= 260 and not high_sym:
            high_sym = sym
        if 8 <= cnt <= 25 and not scope_sym:
            scope_sym = sym
        if 6 <= cnt <= 60 and sym not in batch_syms and len(batch_syms) < 5:
            batch_syms.append(sym)
        if rel not in slice_files and len(slice_files) < 5:
            slice_files.append(rel)

    if not medium_sym and defs:
        medium_sym = defs[0][0]
    if not high_sym:
        high_sym = medium_sym or "New"
    if not scope_sym:
        scope_sym = medium_sym or "New"
    while len(batch_syms) < 5 and defs:
        cand = defs[len(batch_syms)][0]
        if cand not in batch_syms:
            batch_syms.append(cand)
        else:
            break

    largest_src = None
    largest_size = 0
    for root, dirs, files in os.walk(repo):
        dirs[:] = sorted(d for d in dirs if d not in SKIP_DIRS)
        for fn in sorted(files):
            if os.path.splitext(fn)[1].lower() not in allowed_exts:
                continue
            abs_p = os.path.join(root, fn)
            rel_p = os.path.relpath(abs_p, repo).replace("\\", "/")
            if is_test_path(rel_p):
                continue
            sz = os.path.getsize(abs_p)
            if 10_000 <= sz <= 60_000 and sz > largest_size:
                largest_size = sz
                largest_src = rel_p

    if not largest_src and slice_files:
        largest_src = slice_files[0]

    return {
        "w1_medium_sym": medium_sym,
        "w2_high_sym": high_sym,
        "w3_scope_sym": scope_sym,
        "w4_batch_syms": batch_syms,
        "w5_slice_files": slice_files[:5],
        "w6_outline_file": largest_src,
    }


def run_w1_w7_on_repo(
    repo_name: str,
    lang_label: str,
    repo_path: str,
    allowed_exts: set[str],
    tokgrep_bin: str,
    rg_bin: str,
    warm_iters: int,
    encoders: dict[str, Any],
) -> tuple[dict[str, Any], list[dict[str, Any]]]:
    repo = os.path.realpath(repo_path)
    grep_bin = shutil.which("grep") or "/usr/bin/grep"
    excl = [x for d in (".git", "dist", "node_modules", ".build", ".venv", "__pycache__", "target") for x in ("--exclude-dir", d)]
    targets = pick_w1_w7_targets(repo, allowed_exts, rg_bin)
    extra_tok_records: list[dict[str, Any]] = []

    def record_tok(category: str, text: str) -> None:
        if not encoders or not text:
            return
        extra_tok_records.append(
            {
                "repo": repo_name,
                "lang": lang_label,
                "category": category,
                "bytes": len(text.encode("utf-8", errors="replace")),
                "est": est_tokens(text),
                "cl100k": count_bpe(text, encoders["cl100k_base"]) if "cl100k_base" in encoders else None,
                "o200k": count_bpe(text, encoders["o200k_base"]) if "o200k_base" in encoders else None,
            }
        )

    w1_sym = targets["w1_medium_sym"]
    w2_sym = targets["w2_high_sym"]
    w3_sym = targets["w3_scope_sym"]
    w4_syms = targets["w4_batch_syms"]
    w5_files = targets["w5_slice_files"]
    w6_file = targets["w6_outline_file"]

    results: dict[str, Any] = {
        "repo": repo_name,
        "language": lang_label,
        "commit": git_head_sha(repo),
        "file_count": count_repo_files(repo),
        "targets": targets,
        "workloads": {},
    }

    mcp = McpClient(tokgrep_bin, cwd=repo)
    try:
        # All commands run with cwd=repo so rg, grep, git grep, and tokgrep all emit identical repo-relative paths.
        # W1: Broad symbol search
        w1 = {}
        w1["grep_rn"], out = bench_cmds([[grep_bin, "-rn", *excl, w1_sym, "."]], warm_iters, encoders, cwd=repo)
        w1["rg_n"], out = bench_cmds([[rg_bin, "-n", w1_sym]], warm_iters, encoders, cwd=repo)
        record_tok("rg_n", out)
        w1["rg_l"], _ = bench_cmds([[rg_bin, "-l", w1_sym]], warm_iters, encoders, cwd=repo)
        w1["rg_m3"], _ = bench_cmds([[rg_bin, "-n", "-m", "3", w1_sym]], warm_iters, encoders, cwd=repo)
        w1["tokgrep_cli"], out = bench_cmds([[tokgrep_bin, w1_sym, "."]], warm_iters, encoders, cwd=repo)
        record_tok("tokgrep_search", out)
        w1["tokgrep_mcp"], _ = mcp.bench_call("tokgrep_search", {"pattern": w1_sym, "path": "."}, warm_iters, encoders)
        results["workloads"]["W1_broad_search"] = w1

        # W2: High-hit budgeted search
        w2 = {}
        w2["grep_rn"], _ = bench_cmds([[grep_bin, "-rn", *excl, w2_sym, "."]], warm_iters, encoders, cwd=repo)
        w2["rg_n"], out = bench_cmds([[rg_bin, "-n", w2_sym]], warm_iters, encoders, cwd=repo)
        record_tok("rg_n", out)
        w2["rg_m3"], _ = bench_cmds([[rg_bin, "-n", "-m", "3", w2_sym]], warm_iters, encoders, cwd=repo)
        w2["tokgrep_cli"], out = bench_cmds([[tokgrep_bin, w2_sym, "."]], warm_iters, encoders, cwd=repo)
        record_tok("tokgrep_search", out)
        w2["tokgrep_mcp"], _ = mcp.bench_call("tokgrep_search", {"pattern": w2_sym, "path": "."}, warm_iters, encoders)
        results["workloads"]["W2_high_hit_search"] = w2

        # W3: Enclosing function scope vs git grep -n -W
        w3 = {}
        w3["git_grep_W"], out = bench_cmds([["git", "grep", "-n", "-W", w3_sym]], warm_iters, encoders, cwd=repo)
        record_tok("git_grep_W", out)
        w3["tokgrep_scope_cli"], out = bench_cmds([[tokgrep_bin, "-s", w3_sym, "."]], warm_iters, encoders, cwd=repo)
        record_tok("tokgrep_scope", out)
        w3["tokgrep_scope_mcp"], _ = mcp.bench_call("tokgrep_scope", {"pattern": w3_sym, "path": "."}, warm_iters, encoders)
        results["workloads"]["W3_enclosing_scope"] = w3

        # W4: 5-query multi-pattern batch vs 5x grep, 5x rg, single rg -e
        w4 = {}
        w4["grep_5x"], _ = bench_cmds([[grep_bin, "-rn", *excl, q, "."] for q in w4_syms], warm_iters, encoders, cwd=repo)
        w4["rg_5x"], _ = bench_cmds([[rg_bin, "-n", q] for q in w4_syms], warm_iters, encoders, cwd=repo)
        rg_e_args = [x for q in w4_syms for x in ("-e", q)]
        w4["rg_multi_e"], out = bench_cmds([[rg_bin, "-n", *rg_e_args]], warm_iters, encoders, cwd=repo)
        record_tok("rg_n", out)
        q_args = [x for q in w4_syms for x in ("-q", q)]
        w4["tokgrep_batch_cli"], out = bench_cmds([[tokgrep_bin, *q_args, "."]], warm_iters, encoders, cwd=repo)
        record_tok("tokgrep_batch", out)
        w4["tokgrep_batch_mcp"], _ = mcp.bench_call("tokgrep_batch", {"patterns": w4_syms, "path": "."}, warm_iters, encoders)
        results["workloads"]["W4_5query_batch"] = w4

        # W5: Multi-file 5x targeted line slices vs 5x full file cat
        w5 = {}
        slice_specs = [f"{rel}:1-40" for rel in w5_files]
        w5["cat_5_files"], _ = bench_cmds([["cat", *w5_files]], warm_iters, encoders, cwd=repo)
        w5["sed_5_slices"], _ = bench_cmds([["sed", "-n", "1,40p", rel] for rel in w5_files], warm_iters, encoders, cwd=repo)
        w5["tokgrep_slice_cli"], out = bench_cmds([[tokgrep_bin, "slice", *slice_specs]], warm_iters, encoders, cwd=repo)
        record_tok("tokgrep_slice", out)
        w5["tokgrep_slice_mcp"], _ = mcp.bench_call("tokgrep_scope", {"slices": slice_specs}, warm_iters, encoders)
        results["workloads"]["W5_batched_slices"] = w5

        # W6: File outline vs full cat
        w6 = {}
        w6["cat_file"], _ = bench_cmds([["cat", w6_file]], warm_iters, encoders, cwd=repo)
        w6["tokgrep_outline_cli"], out = bench_cmds([[tokgrep_bin, "outline", w6_file]], warm_iters, encoders, cwd=repo)
        record_tok("tokgrep_outline", out)
        w6["tokgrep_outline_mcp"], _ = mcp.bench_call("tokgrep_outline", {"file": w6_file}, warm_iters, encoders)
        results["workloads"]["W6_file_outline"] = w6

        # W7: Repo map vs rg --files
        w7 = {}
        w7["rg_files"], _ = bench_cmds([[rg_bin, "--files"]], warm_iters, encoders, cwd=repo)
        w7["tokgrep_map_cli"], out = bench_cmds([[tokgrep_bin, "map", "."]], warm_iters, encoders, cwd=repo)
        record_tok("tokgrep_map", out)
        w7["tokgrep_map_mcp"], _ = mcp.bench_call("tokgrep_map", {"path": "."}, warm_iters, encoders)
        results["workloads"]["W7_repo_map"] = w7
    finally:
        mcp.close()

    return results, extra_tok_records


def summarize_tiktoken_calibration(
    recall_tok_samples: list[dict[str, Any]],
    extra_tok_records: list[dict[str, Any]],
) -> dict[str, Any]:
    buckets: dict[str, list[tuple[int, int, int, int]]] = {}
    for s in recall_tok_samples:
        if s.get("tg_cl100k") and s.get("tg_o200k"):
            buckets.setdefault("tokgrep_search_budgeted", []).append(
                (s["tg_bytes"], s["tg_est"], s["tg_cl100k"], s["tg_o200k"])
            )
            buckets.setdefault(f"lang_{s['lang']}_tokgrep", []).append(
                (s["tg_bytes"], s["tg_est"], s["tg_cl100k"], s["tg_o200k"])
            )
        if s.get("rg_cl100k") and s.get("rg_o200k"):
            buckets.setdefault("rg_capped_4800b", []).append(
                (s["rg_bytes"], s["rg_est"], s["rg_cl100k"], s["rg_o200k"])
            )
    for r in extra_tok_records:
        if r.get("cl100k") and r.get("o200k"):
            buckets.setdefault(r["category"], []).append((r["bytes"], r["est"], r["cl100k"], r["o200k"]))

    def stats_for(items: list[tuple[int, int, int, int]], budget_check: int | None = None) -> dict[str, Any]:
        n = len(items)
        if n == 0:
            return {"n": 0}
        bpt_cl = [b / c for b, _, c, _ in items if c > 0]
        bpt_o2 = [b / o for b, _, _, o in items if o > 0]
        ratio_cl = [e / c for _, e, c, _ in items if c > 0]
        ratio_o2 = [e / o for _, e, _, o in items if o > 0]
        ape_cl = [abs(e - c) / c for _, e, c, _ in items if c > 0]
        ape_o2 = [abs(e - o) / o for _, e, _, o in items if o > 0]
        res: dict[str, Any] = {
            "n": n,
            "cl100k_tokens_mean": round(statistics.fmean(c for _, _, c, _ in items), 1),
            "cl100k_tokens_median": round(statistics.median(c for _, _, c, _ in items), 1),
            "o200k_tokens_mean": round(statistics.fmean(o for _, _, _, o in items), 1),
            "o200k_tokens_median": round(statistics.median(o for _, _, _, o in items), 1),
            "cl100k_bytes_per_tok_median": round(statistics.median(bpt_cl), 3),
            "cl100k_bytes_per_tok_mean": round(statistics.fmean(bpt_cl), 3),
            "cl100k_est_over_actual_median": round(statistics.median(ratio_cl), 3),
            "cl100k_mape_pct": round(100.0 * statistics.fmean(ape_cl), 2),
            "o200k_bytes_per_tok_median": round(statistics.median(bpt_o2), 3),
            "o200k_est_over_actual_median": round(statistics.median(ratio_o2), 3),
            "o200k_mape_pct": round(100.0 * statistics.fmean(ape_o2), 2),
        }
        if budget_check is not None:
            over_cl = sum(1 for _, _, c, _ in items if c > budget_check)
            over_o2 = sum(1 for _, _, _, o in items if o > budget_check)
            res["cl100k_over_budget_pct"] = round(100.0 * over_cl / n, 2)
            res["o200k_over_budget_pct"] = round(100.0 * over_o2 / n, 2)
            res["cl100k_max_actual"] = max(c for _, _, c, _ in items)
            res["o200k_max_actual"] = max(o for _, _, _, o in items)
        return res

    out: dict[str, Any] = {}
    for name, items in sorted(buckets.items()):
        bcheck = 1200 if name in ("tokgrep_search_budgeted", "rg_capped_4800b") else None
        out[name] = stats_for(items, budget_check=bcheck)
    return out


def main() -> int:
    ap = argparse.ArgumentParser(description="Run public OSS conference benchmark suite for tokgrep.")
    ap.add_argument("--repos-dir", required=True, help="Directory containing public OSS clones (ripgrep, gh-cli, fastapi, vite).")
    ap.add_argument("--tokgrep", default=shutil.which("tokgrep") or os.path.expanduser("~/.local/bin/tokgrep"), help="Path to tokgrep binary.")
    ap.add_argument("--out", required=True, help="Output JSON summary path.")
    ap.add_argument("--byte-cap", type=int, default=4800, help="Byte cap (~1,200 tokens) for recall comparison.")
    ap.add_argument("--min-hits", type=int, default=10, help="Minimum raw hits to include symbol in crowded recall eval.")
    ap.add_argument("--warm-iters", type=int, default=9, help="Warm benchmark iterations for W1-W7 median/IQR.")
    ap.add_argument("--workers", type=int, default=min(8, os.cpu_count() or 4), help="Parallel workers for recall eval.")
    ns = ap.parse_args()

    rg_bin = shutil.which("rg")
    if not rg_bin:
        print("ripgrep (rg) is required on PATH.", file=sys.stderr)
        return 1

    ver_p = subprocess.run([ns.tokgrep, "--version"], capture_output=True, text=True, env=BENCH_ENV)
    rg_ver_p = subprocess.run([rg_bin, "--version"], capture_output=True, text=True, env=BENCH_ENV)
    encoders = load_tiktoken_encoders()
    if not encoders:
        print("WARNING: tiktoken not installed; BPE calibration skipped.", file=sys.stderr)

    repo_specs = [
        ("ripgrep", "Rust", os.path.join(ns.repos_dir, "ripgrep"), {".rs"}),
        ("gh-cli", "Go", os.path.join(ns.repos_dir, "gh-cli"), {".go"}),
        ("fastapi", "Python", os.path.join(ns.repos_dir, "fastapi"), {".py"}),
        ("vite", "TypeScript", os.path.join(ns.repos_dir, "vite"), {".ts", ".tsx"}),
    ]

    recall_summaries: list[dict[str, Any]] = []
    all_ablation_rows: list[dict[str, Any]] = []
    all_recall_tok_samples: list[dict[str, Any]] = []
    ablation_by_repo: dict[str, Any] = {}

    for rname, lang_lbl, rpath, exts in repo_specs:
        if not os.path.isdir(rpath):
            print(f"Skipping missing repo {rname}", file=sys.stderr)
            continue
        t0 = time.perf_counter()
        summary, abl_rows, tok_samples = eval_repo_recall_and_ablation(
            rname, lang_lbl, rpath, exts, ns.tokgrep, rg_bin, ns.byte_cap, ns.min_hits, ns.workers, encoders
        )
        dt = time.perf_counter() - t0
        recall_summaries.append(summary)
        all_ablation_rows.extend(abl_rows)
        all_recall_tok_samples.extend(tok_samples)
        ablation_by_repo[rname] = aggregate_ablation(abl_rows)
        c = summary["clipped_over_cap"]
        print(
            f"[Recall] {rname} ({lang_lbl}, {dt:.1f}s): all>={ns.min_hits} n={summary['all_min_hits']['n']}, "
            f"clipped n={c.get('n', 0)} | rg={c.get('rg_def_pct', 0)}% vs tokgrep={c.get('tg_def_pct', 0)}% "
            f"(p={c.get('mcnemar_p', 1):.3g}) | file_cov rg={c.get('rg_file_cov_mean_pct', 0)}% vs tg={c.get('tg_file_cov_mean_pct', 0)}%",
            flush=True,
        )

    pooled_all_n = sum(r["all_min_hits"]["n"] for r in recall_summaries)
    pooled_all_rg = sum(r["all_min_hits"]["rg_def_hits"] for r in recall_summaries)
    pooled_all_rgm3 = sum(r["all_min_hits"]["rgm3_def_hits"] for r in recall_summaries)
    pooled_all_tg = sum(r["all_min_hits"]["tg_def_hits"] for r in recall_summaries)
    pooled_all_tg_hc = sum(r["all_min_hits"]["tg_hardcap_def_hits"] for r in recall_summaries)
    pooled_all_tg_over = sum(r["all_min_hits"]["tg_over_cap_count"] for r in recall_summaries)
    pooled_all_tg_only = sum(r["all_min_hits"]["tg_only"] for r in recall_summaries)
    pooled_all_rg_only = sum(r["all_min_hits"]["rg_only"] for r in recall_summaries)
    pooled_all_tg_vs_m3 = sum(r["all_min_hits"]["tg_only_vs_rgm3"] for r in recall_summaries)
    pooled_all_m3_vs_tg = sum(r["all_min_hits"]["rgm3_only_vs_tg"] for r in recall_summaries)
    pooled_all_tg_hc_only = sum(r["all_min_hits"]["tg_hc_only"] for r in recall_summaries)
    pooled_all_rg_only_hc = sum(r["all_min_hits"]["rg_only_vs_hc"] for r in recall_summaries)
    pooled_all_tg_hc_vs_m3 = sum(r["all_min_hits"]["tg_hc_only_vs_rgm3"] for r in recall_summaries)
    pooled_all_m3_vs_tg_hc = sum(r["all_min_hits"]["rgm3_only_vs_tg_hc"] for r in recall_summaries)

    pooled_clip_n = sum(r["clipped_over_cap"]["n"] for r in recall_summaries)
    pooled_clip_rg = sum(r["clipped_over_cap"]["rg_def_hits"] for r in recall_summaries)
    pooled_clip_rgm3 = sum(r["clipped_over_cap"]["rgm3_def_hits"] for r in recall_summaries)
    pooled_clip_tg = sum(r["clipped_over_cap"]["tg_def_hits"] for r in recall_summaries)
    pooled_clip_tg_hc = sum(r["clipped_over_cap"]["tg_hardcap_def_hits"] for r in recall_summaries)
    pooled_clip_tg_over = sum(r["clipped_over_cap"]["tg_over_cap_count"] for r in recall_summaries)
    pooled_clip_tg_only = sum(r["clipped_over_cap"]["tg_only"] for r in recall_summaries)
    pooled_clip_rg_only = sum(r["clipped_over_cap"]["rg_only"] for r in recall_summaries)
    pooled_clip_tg_vs_m3 = sum(r["clipped_over_cap"]["tg_only_vs_rgm3"] for r in recall_summaries)
    pooled_clip_m3_vs_tg = sum(r["clipped_over_cap"]["rgm3_only_vs_tg"] for r in recall_summaries)
    pooled_clip_tg_hc_only = sum(r["clipped_over_cap"]["tg_hc_only"] for r in recall_summaries)
    pooled_clip_rg_only_hc = sum(r["clipped_over_cap"]["rg_only_vs_hc"] for r in recall_summaries)
    pooled_clip_tg_hc_vs_m3 = sum(r["clipped_over_cap"]["tg_hc_only_vs_rgm3"] for r in recall_summaries)
    pooled_clip_m3_vs_tg_hc = sum(r["clipped_over_cap"]["rgm3_only_vs_tg_hc"] for r in recall_summaries)

    w1_w7_results: dict[str, Any] = {}
    extra_tok_records: list[dict[str, Any]] = []
    for rname, lang_lbl, rpath, exts in repo_specs:
        if rname not in ("gh-cli", "vite", "fastapi") or not os.path.isdir(rpath):
            continue
        t0 = time.perf_counter()
        wres, etok = run_w1_w7_on_repo(rname, lang_lbl, rpath, exts, ns.tokgrep, rg_bin, ns.warm_iters, encoders)
        w1_w7_results[rname] = wres
        extra_tok_records.extend(etok)
        print(f"[W1-W7] {rname} ({lang_lbl}) done in {time.perf_counter() - t0:.1f}s", flush=True)

    payload = {
        "meta": {
            "tokgrep_version": ver_p.stdout.strip(),
            "rg_version": rg_ver_p.stdout.splitlines()[0] if rg_ver_p.stdout else "unknown",
            "path_mode": "repo_relative_cwd",
            "byte_cap": ns.byte_cap,
            "min_hits": ns.min_hits,
            "warm_iters": ns.warm_iters,
            "tiktoken_encodings": sorted(encoders.keys()),
        },
        "recall_by_repo": recall_summaries,
        "recall_pooled": {
            "all_min_hits": {
                "n": pooled_all_n,
                "rg_def_hits": pooled_all_rg,
                "rg_def_pct": round(100.0 * pooled_all_rg / max(1, pooled_all_n), 2),
                "rgm3_def_hits": pooled_all_rgm3,
                "rgm3_def_pct": round(100.0 * pooled_all_rgm3 / max(1, pooled_all_n), 2),
                "tg_def_hits": pooled_all_tg,
                "tg_def_pct": round(100.0 * pooled_all_tg / max(1, pooled_all_n), 2),
                "tg_hardcap_def_hits": pooled_all_tg_hc,
                "tg_hardcap_def_pct": round(100.0 * pooled_all_tg_hc / max(1, pooled_all_n), 2),
                "tg_over_cap_count": pooled_all_tg_over,
                "tg_only": pooled_all_tg_only,
                "rg_only": pooled_all_rg_only,
                "mcnemar_p": exact_mcnemar_p(pooled_all_tg_only, pooled_all_rg_only),
                "tg_only_vs_rgm3": pooled_all_tg_vs_m3,
                "rgm3_only_vs_tg": pooled_all_m3_vs_tg,
                "mcnemar_p_vs_rgm3": exact_mcnemar_p(pooled_all_tg_vs_m3, pooled_all_m3_vs_tg),
                "tg_hc_only": pooled_all_tg_hc_only,
                "rg_only_vs_hc": pooled_all_rg_only_hc,
                "mcnemar_p_hardcap": exact_mcnemar_p(pooled_all_tg_hc_only, pooled_all_rg_only_hc),
                "tg_hc_only_vs_rgm3": pooled_all_tg_hc_vs_m3,
                "rgm3_only_vs_tg_hc": pooled_all_m3_vs_tg_hc,
                "mcnemar_p_hardcap_vs_rgm3": exact_mcnemar_p(pooled_all_tg_hc_vs_m3, pooled_all_m3_vs_tg_hc),
            },
            "clipped_over_cap": {
                "n": pooled_clip_n,
                "rg_def_hits": pooled_clip_rg,
                "rg_def_pct": round(100.0 * pooled_clip_rg / max(1, pooled_clip_n), 2),
                "rgm3_def_hits": pooled_clip_rgm3,
                "rgm3_def_pct": round(100.0 * pooled_clip_rgm3 / max(1, pooled_clip_n), 2),
                "tg_def_hits": pooled_clip_tg,
                "tg_def_pct": round(100.0 * pooled_clip_tg / max(1, pooled_clip_n), 2),
                "tg_hardcap_def_hits": pooled_clip_tg_hc,
                "tg_hardcap_def_pct": round(100.0 * pooled_clip_tg_hc / max(1, pooled_clip_n), 2),
                "tg_over_cap_count": pooled_clip_tg_over,
                "tg_only": pooled_clip_tg_only,
                "rg_only": pooled_clip_rg_only,
                "mcnemar_p": exact_mcnemar_p(pooled_clip_tg_only, pooled_clip_rg_only),
                "tg_only_vs_rgm3": pooled_clip_tg_vs_m3,
                "rgm3_only_vs_tg": pooled_clip_m3_vs_tg,
                "mcnemar_p_vs_rgm3": exact_mcnemar_p(pooled_clip_tg_vs_m3, pooled_clip_m3_vs_tg),
                "tg_hc_only": pooled_clip_tg_hc_only,
                "rg_only_vs_hc": pooled_clip_rg_only_hc,
                "mcnemar_p_hardcap": exact_mcnemar_p(pooled_clip_tg_hc_only, pooled_clip_rg_only_hc),
                "tg_hc_only_vs_rgm3": pooled_clip_tg_hc_vs_m3,
                "rgm3_only_vs_tg_hc": pooled_clip_m3_vs_tg_hc,
                "mcnemar_p_hardcap_vs_rgm3": exact_mcnemar_p(pooled_clip_tg_hc_vs_m3, pooled_clip_m3_vs_tg_hc),
            },
        },
        "eq4_ablation_pooled": aggregate_ablation(all_ablation_rows),
        "eq4_ablation_by_repo": ablation_by_repo,
        "tiktoken_calibration": summarize_tiktoken_calibration(all_recall_tok_samples, extra_tok_records),
        "w1_w7_public": w1_w7_results,
    }

    os.makedirs(os.path.dirname(os.path.abspath(ns.out)), exist_ok=True)
    with open(ns.out, "w", encoding="utf-8") as fh:
        json.dump(payload, fh, indent=2)
    print(f"Wrote public suite results to {ns.out}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
