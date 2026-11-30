#!/usr/bin/env python3
"""Self-contained reproducible benchmark comparing tokgrep (CLI + MCP) vs grep / rg on any repo."""
from __future__ import annotations

import argparse
import json
import math
import os
import shutil
import statistics
import subprocess
import sys
import time

EXCLUDES = [".git", "dist", "node_modules", ".build", ".venv", "__pycache__"]
BENCH_ENV = {**os.environ, "TOKGREP_NO_TELEMETRY": "1"}


def est_tokens(text: str) -> int:
    return math.ceil(len(text.encode("utf-8", errors="replace")) / 4)


def run_bench(cmds: list[list[str]], timeout: float = 5.0) -> dict:
    for c in cmds:
        subprocess.run(c, capture_output=True, text=True, timeout=timeout, env=BENCH_ENV)
    times = []
    last_out = ""
    for _ in range(5):
        t0 = time.perf_counter()
        chunks = []
        for c in cmds:
            p = subprocess.run(c, capture_output=True, text=True, timeout=timeout, env=BENCH_ENV)
            chunks.append(p.stdout)
        times.append((time.perf_counter() - t0) * 1000.0)
        last_out = "\n".join(chunks)
    b = len(last_out.encode("utf-8", errors="replace"))
    return {
        "median_ms": round(statistics.median(times), 2),
        "bytes": b,
        "tokens": est_tokens(last_out),
    }


class McpClient:
    def __init__(self, tokgrep_bin: str) -> None:
        self.proc = subprocess.Popen(
            [tokgrep_bin, "mcp"],
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            bufsize=1,
            env=BENCH_ENV,
        )
        self._id = 0
        self._rpc("initialize", {
            "protocolVersion": "2024-11-05",
            "capabilities": {},
            "clientInfo": {"name": "bench_self", "version": "1.0"},
        })
        assert self.proc.stdin is not None
        self.proc.stdin.write(json.dumps({"jsonrpc": "2.0", "method": "notifications/initialized", "params": {}}) + "\n")
        self.proc.stdin.flush()

    def _rpc(self, method: str, params: dict) -> dict:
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

    def bench_call(self, tool: str, args: dict) -> dict:
        self._rpc("tools/call", {"name": tool, "arguments": args})
        times = []
        text = ""
        for _ in range(5):
            t0 = time.perf_counter()
            r = self._rpc("tools/call", {"name": tool, "arguments": args})
            times.append((time.perf_counter() - t0) * 1000.0)
            content = (r.get("result") or {}).get("content") or []
            text = "\n".join(c.get("text", "") for c in content if isinstance(c, dict))
        return {
            "median_ms": round(statistics.median(times), 2),
            "bytes": len(text.encode("utf-8", errors="replace")),
            "tokens": est_tokens(text),
        }

    def close(self) -> None:
        self.proc.terminate()
        self.proc.wait(timeout=2)


def main() -> int:
    parser = argparse.ArgumentParser(description="Reproducible tokgrep vs grep/rg self-benchmark.")
    parser.add_argument("--repo", default=".", help="Target repository path.")
    parser.add_argument("--tokgrep", default=shutil.which("tokgrep") or "./tokgrep", help="Path to tokgrep binary.")
    parser.add_argument("--query", default="ServeStdio", help="High-signal code symbol in --repo.")
    ns = parser.parse_args()

    repo = os.path.realpath(ns.repo)
    grep_bin = shutil.which("grep") or "/usr/bin/grep"
    rg_bin = shutil.which("rg")
    excl = [x for d in EXCLUDES for x in ("--exclude-dir", d)]

    mcp = McpClient(ns.tokgrep)
    try:
        rows = []
        g_search = run_bench([[grep_bin, "-rn", *excl, ns.query, repo]])
        a_search_cli = run_bench([[ns.tokgrep, ns.query, repo]])
        a_search_mcp = mcp.bench_call("tokgrep_search", {"pattern": ns.query, "path": repo})
        r_search = run_bench([[rg_bin, "-n", ns.query, repo]]) if rg_bin else None
        rows.append(("Search", g_search, r_search, a_search_cli, a_search_mcp))

        a_scope_cli = run_bench([[ns.tokgrep, "-s", ns.query, repo]])
        a_scope_mcp = mcp.bench_call("tokgrep_scope", {"pattern": ns.query, "path": repo})
        rows.append(("Scope (-s)", g_search, r_search, a_scope_cli, a_scope_mcp))

        batch = ["FormatResult", "ServeStdio", "Detect", "Matcher", "Record"]
        g_batch = run_bench([[grep_bin, "-rn", *excl, q, repo] for q in batch])
        r_batch = run_bench([[rg_bin, "-n", q, repo] for q in batch]) if rg_bin else None
        q_args = [x for q in batch for x in ("-q", q)]
        a_batch_cli = run_bench([[ns.tokgrep, *q_args, repo]])
        a_batch_mcp = mcp.bench_call("tokgrep_batch", {"patterns": batch, "path": repo})
        rows.append(("5-Query Batch (-q)", g_batch, r_batch, a_batch_cli, a_batch_mcp))

        a_map_cli = run_bench([[ns.tokgrep, "map", repo]])
        a_map_mcp = mcp.bench_call("tokgrep_map", {"path": repo})
        rows.append(("Repo Map", None, None, a_map_cli, a_map_mcp))
    finally:
        mcp.close()

    print(f"### tokgrep Self-Benchmark on `{os.path.basename(repo)}` (5 warm runs)\n")
    print("| Task | `grep -rn` (ms / tok) | `rg -n` (ms / tok) | `tokgrep` CLI (ms / tok) | `tokgrep` MCP (ms / tok) |")
    print("|---|---:|---:|---:|---:|")
    def fmt(d):
        return f"{d['median_ms']}ms / {d['tokens']} tok" if d else "N/A"
    for name, g, r, ac, am in rows:
        print(f"| {name} | {fmt(g)} | {fmt(r)} | {fmt(ac)} | {fmt(am)} |")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
