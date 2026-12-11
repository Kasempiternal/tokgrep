#!/usr/bin/env python3
"""Compare 1-turn primary definition recall under a 1,200-token (4,800-byte) cap:
`rg -n --max-columns 180 <sym> | head -c 4800` vs. `tokgrep --budget 1200 <sym>`.
"""
from __future__ import annotations

import argparse
from concurrent.futures import ThreadPoolExecutor
import math
import os
import re
import shutil
import subprocess

BENCH_ENV = {**os.environ, "TOKGREP_NO_TELEMETRY": "1"}
DEF_RE = re.compile(
    r"^\s*(?:pub\s+|export\s+|async\s+)*(?:func\s+(?:\([^)]+\)\s*)?|def\s+|class\s+|struct\s+|interface\s+|type\s+|enum\s+)([A-Za-z_][A-Za-z0-9_]{3,})\b"
)
SKIP_DIRS = {".git", "dist", "node_modules", ".build", "DerivedData", ".venv", "__pycache__", "vendor"}
CODE_EXTS = {".go", ".py", ".ts", ".tsx", ".js", ".swift", ".rs"}


def discover_definitions(repo: str) -> list[tuple[str, str, int]]:
    defs: dict[str, tuple[str, int]] = {}
    for root, dirs, files in os.walk(repo):
        dirs[:] = sorted(d for d in dirs if d not in SKIP_DIRS)
        for fn in sorted(files):
            if fn.endswith(("_test.go", ".test.ts", ".spec.ts")) or os.path.splitext(fn)[1] not in CODE_EXTS:
                continue
            abs_p = os.path.join(root, fn)
            rel_p = os.path.relpath(abs_p, repo).replace("\\", "/")
            try:
                with open(abs_p, "r", encoding="utf-8") as fh:
                    for idx, line in enumerate(fh, 1):
                        m = DEF_RE.match(line)
                        if m and m.group(1) not in defs:
                            defs[m.group(1)] = (rel_p, idx)
            except (UnicodeDecodeError, OSError):
                continue
    return [(sym, rel, ln) for sym, (rel, ln) in sorted(defs.items())]


def main() -> int:
    ap = argparse.ArgumentParser(description="Definition recall under 1,200-token budget: rg|head vs tokgrep.")
    ap.add_argument("--repo", default=".", help="Target repository path.")
    ap.add_argument("--tokgrep", default=shutil.which("tokgrep") or "./tokgrep", help="Path to tokgrep binary.")
    ap.add_argument("--byte-cap", type=int, default=4800, help="Byte cap (~1,200 tokens) for naive rg|head.")
    ap.add_argument("--min-hits", type=int, default=3, help="Only evaluate symbols appearing >= N times across repo.")
    ap.add_argument("--workers", type=int, default=min(8, os.cpu_count() or 4), help="Parallel worker threads.")
    ns = ap.parse_args()

    repo = os.path.realpath(ns.repo)
    rg_bin = shutil.which("rg")
    if not rg_bin:
        print("ripgrep (rg) is required on PATH for recall comparison.")
        return 1

    candidates = discover_definitions(repo)

    def eval_one(item: tuple[str, str, int]) -> tuple[bool, bool, bool] | None:
        sym, def_rel, def_ln = item
        p_rg = subprocess.run(
            [rg_bin, "-n", "--sort", "path", "--max-columns", "180", sym, repo],
            capture_output=True, text=True, env=BENCH_ENV,
        )
        if p_rg.stdout.count("\n") < ns.min_hits:
            return None
        raw_b = p_rg.stdout.encode("utf-8")
        clipped = len(raw_b) > ns.byte_cap
        rg_capped = raw_b[: ns.byte_cap].decode("utf-8", errors="ignore")
        rg_found = f"{def_rel}:{def_ln}:" in rg_capped.replace(repo + "/", "")
        p_tg = subprocess.run(
            [ns.tokgrep, "--budget", str(ns.byte_cap // 4), sym, repo],
            capture_output=True, text=True, env=BENCH_ENV,
        )
        tg_found = _tokgrep_contains_def(p_tg.stdout, def_rel, def_ln)
        return (rg_found, tg_found, clipped)

    evaluated = 0
    rg_hits = 0
    tg_hits = 0
    tg_only = 0
    rg_only = 0
    clipped_cnt = 0

    with ThreadPoolExecutor(max_workers=max(1, ns.workers)) as pool:
        for res in pool.map(eval_one, candidates):
            if res is None:
                continue
            rg_found, tg_found, clipped = res
            evaluated += 1
            if clipped:
                clipped_cnt += 1
            if rg_found:
                rg_hits += 1
            if tg_found:
                tg_hits += 1
            if tg_found and not rg_found:
                tg_only += 1
            elif rg_found and not tg_found:
                rg_only += 1

    if evaluated == 0:
        print("No symbols met --min-hits threshold.")
        return 0
    disc = tg_only + rg_only
    p_mcnemar = 1.0
    if disc > 0:
        k = min(tg_only, rg_only)
        p_mcnemar = min(1.0, 2.0 * sum(math.comb(disc, i) for i in range(k + 1)) / (2 ** disc))
    print(f"### Primary Definition Recall @ {ns.byte_cap}B (~{ns.byte_cap // 4} tok) across {evaluated} multi-hit symbols ({clipped_cnt} clipped >{ns.byte_cap}B)\n")
    print(f"- `rg --sort path --max-columns 180 | head -c {ns.byte_cap}`: **{rg_hits}/{evaluated}** ({100.0 * rg_hits / evaluated:.1f}%)")
    print(f"- `tokgrep --budget {ns.byte_cap // 4}`: **{tg_hits}/{evaluated}** ({100.0 * tg_hits / evaluated:.1f}%)")
    print(f"- Discordant pairs: tokgrep-only={tg_only}, rg-only={rg_only} (exact two-sided McNemar p={p_mcnemar:.6g})")
    return 0


def _tokgrep_contains_def(output: str, def_rel: str, def_ln: int) -> bool:
    """Verify exact (def_rel, def_ln) presence in tokgrep compact or micro output without L12/L120 prefix collisions."""
    line_re = re.compile(rf"(?:^|[\s:])L{def_ln}(?:-\d+)?★?(?:\s+\[[^\]]+\])?:")
    in_target_file = False
    for raw in output.splitlines():
        s = raw.strip()
        if not s or s.startswith("#") or s.startswith("---"):
            continue
        # Single-line micro format: path[*]:L<n>[★][ [Enc]]: ...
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


if __name__ == "__main__":
    raise SystemExit(main())
