#!/usr/bin/env python3
"""Compare 1-turn primary definition recall under a 1,200-token (4,800-byte) cap:
`rg -n --max-columns 180 <sym> | head -c 4800` vs. `tokgrep --budget 1200 <sym>`.
"""
from __future__ import annotations

import argparse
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
    ns = ap.parse_args()

    repo = os.path.realpath(ns.repo)
    rg_bin = shutil.which("rg")
    if not rg_bin:
        print("ripgrep (rg) is required on PATH for recall comparison.")
        return 1

    candidates = discover_definitions(repo)
    evaluated = 0
    rg_hits = 0
    tg_hits = 0

    for sym, def_rel, def_ln in candidates:
        p_rg = subprocess.run(
            [rg_bin, "-n", "--max-columns", "180", sym, repo],
            capture_output=True, text=True, env=BENCH_ENV,
        )
        if p_rg.stdout.count("\n") < ns.min_hits:
            continue
        evaluated += 1
        rg_capped = p_rg.stdout.encode("utf-8")[: ns.byte_cap].decode("utf-8", errors="ignore")
        if f"{def_rel}:{def_ln}:" in rg_capped.replace(repo + "/", ""):
            rg_hits += 1

        p_tg = subprocess.run(
            [ns.tokgrep, "--budget", str(ns.byte_cap // 4), sym, repo],
            capture_output=True, text=True, env=BENCH_ENV,
        )
        if def_rel in p_tg.stdout and f"L{def_ln}" in p_tg.stdout:
            tg_hits += 1

    if evaluated == 0:
        print("No symbols met --min-hits threshold.")
        return 0
    print(f"### Primary Definition Recall @ {ns.byte_cap}B (~{ns.byte_cap // 4} tok) across {evaluated} multi-hit symbols\n")
    print(f"- `rg --max-columns 180 | head -c {ns.byte_cap}`: **{rg_hits}/{evaluated}** ({100.0 * rg_hits / evaluated:.1f}%)")
    print(f"- `tokgrep --budget {ns.byte_cap // 4}`: **{tg_hits}/{evaluated}** ({100.0 * tg_hits / evaluated:.1f}%)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
