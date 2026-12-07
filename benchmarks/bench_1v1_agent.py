#!/usr/bin/env python3
"""Reproducible blackboxed, sandboxed 1v1 benchmark for Claude Code: no tokgrep vs tokgrep MCP.

Creates two byte-identical git archive sandboxes of any local git repository, isolates PATH
hermetically (excluding tokgrep/agrep from the control arm while keeping rg/fd/native tools),
runs the exact same prompt on the exact same model/harness, and prints exact token, cost,
turn, latency, and exploration-payload deltas from Claude Code stream-json telemetry.
"""
from __future__ import annotations

import argparse
import json
import os
import shutil
import subprocess
import tempfile
import time
from pathlib import Path

TREATMENT_PROMPT = (
    "Code search preference: tokgrep is installed (MCP tools tokgrep_batch, tokgrep_scope, "
    "tokgrep_search, tokgrep_outline, tokgrep_map and CLI tokgrep). Prefer tokgrep_batch for "
    "multi-symbol discovery (with Lstart-Lend spans) and tokgrep_scope(slices=['file:start-end', "
    "'file:line']) for batched line-numbered reads over raw Grep/Glob/Bash grep/sed."
)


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
        if not tg_path.is_file():
            raise FileNotFoundError(f"tokgrep binary not found: {tokgrep_bin!r}")
        os.symlink(str(tg_path), dst / "tokgrep")
    return dst


def make_sandbox(src_repo: Path, dst: Path, commit: str) -> str:
    dst.mkdir(parents=True, exist_ok=True)
    p1 = subprocess.Popen(["git", "-C", str(src_repo), "archive", "--format=tar", commit], stdout=subprocess.PIPE)
    p2 = subprocess.Popen(["tar", "-xf", "-", "-C", str(dst)], stdin=p1.stdout)
    assert p1.stdout is not None
    p1.stdout.close()
    if p2.wait() != 0 or p1.wait() != 0:
        raise RuntimeError(f"git archive failed for {src_repo}@{commit}")
    git_env = {
        **os.environ,
        "GIT_AUTHOR_NAME": "Bench",
        "GIT_AUTHOR_EMAIL": "bench@local",
        "GIT_COMMITTER_NAME": "Bench",
        "GIT_COMMITTER_EMAIL": "bench@local",
        "GIT_AUTHOR_DATE": "2026-01-01T00:00:00Z",
        "GIT_COMMITTER_DATE": "2026-01-01T00:00:00Z",
        "GIT_CONFIG_GLOBAL": "/dev/null",
        "GIT_CONFIG_SYSTEM": "/dev/null",
    }
    subprocess.run(["git", "init", "-q", "-b", "main"], cwd=dst, env=git_env, check=True)
    subprocess.run(["git", "add", "-A"], cwd=dst, env=git_env, check=True)
    subprocess.run(["git", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "base"], cwd=dst, env=git_env, check=True)
    return subprocess.run(["git", "rev-parse", "HEAD^{tree}"], cwd=dst, env=git_env, capture_output=True, text=True, check=True).stdout.strip()


def run_arm(
    claude_bin: str,
    model: str,
    effort: str,
    prompt: str,
    sandbox: Path,
    bin_dir: Path,
    with_tokgrep: bool,
    out_dir: Path,
    timeout_s: int,
) -> dict:
    out_dir.mkdir(parents=True, exist_ok=True)
    tel = out_dir / "tokgrep_telemetry.jsonl"
    mcp_cfg = out_dir / "mcp.json"
    if with_tokgrep:
        cfg = {"mcpServers": {"tokgrep": {"command": str(bin_dir / "tokgrep"), "args": ["mcp"], "env": {"TOKGREP_TELEMETRY_PATH": str(tel)}}}}
    else:
        cfg = {"mcpServers": {}}
    mcp_cfg.write_text(json.dumps(cfg), encoding="utf-8")

    env = {
        "HOME": os.environ.get("HOME", ""),
        "USER": os.environ.get("USER", ""),
        "PATH": f"{bin_dir}:/usr/bin:/bin:/usr/sbin:/sbin",
        "TERM": "xterm-256color",
    }
    if with_tokgrep:
        env["TOKGREP_TELEMETRY_PATH"] = str(tel)

    chk = subprocess.run(["/bin/sh", "-c", "command -v tokgrep || true"], env=env, capture_output=True, text=True).stdout.strip()
    if not with_tokgrep and chk:
        raise RuntimeError(f"control arm leaked tokgrep at {chk}")

    cmd = [
        claude_bin, "-p", prompt,
        "--model", model, "--effort", effort,
        "--tools", "Bash,Read,Edit,Write,Glob,Grep",
        "--output-format", "stream-json", "--verbose",
        "--setting-sources", "",
        "--strict-mcp-config", "--mcp-config", str(mcp_cfg),
        "--disable-slash-commands", "--no-session-persistence",
        "--permission-mode", "bypassPermissions",
    ]
    if with_tokgrep:
        cmd.extend(["--append-system-prompt", TREATMENT_PROMPT])

    t0 = time.perf_counter()
    proc = subprocess.run(cmd, cwd=sandbox, env=env, capture_output=True, text=True, timeout=timeout_s)
    wall_ms = round((time.perf_counter() - t0) * 1000.0, 1)
    (out_dir / "stream.jsonl").write_text(proc.stdout, encoding="utf-8")

    res = {}
    api_reqs = set()
    tool_bytes = 0
    for ln in proc.stdout.splitlines():
        try:
            ev = json.loads(ln)
        except json.JSONDecodeError:
            continue
        if ev.get("type") == "assistant":
            mid = (ev.get("message") or {}).get("id")
            if mid:
                api_reqs.add(mid)
        elif ev.get("type") == "user":
            for blk in (ev.get("message") or {}).get("content") or []:
                if isinstance(blk, dict) and blk.get("type") == "tool_result":
                    c = blk.get("content", "")
                    if isinstance(c, list):
                        c = "\n".join(x.get("text", "") if isinstance(x, dict) else str(x) for x in c)
                    tool_bytes += len(str(c).encode("utf-8", errors="replace"))
        elif ev.get("type") == "result":
            res = ev

    usage = res.get("usage") or {}
    ctx_tot = int(usage.get("input_tokens") or 0) + int(usage.get("cache_creation_input_tokens") or 0) + int(usage.get("cache_read_input_tokens") or 0)
    return {
        "rc": proc.returncode,
        "wall_s": round(wall_ms / 1000.0, 1),
        "api_s": round((res.get("duration_api_ms") or 0) / 1000.0, 1),
        "api_reqs": len(api_reqs),
        "turns": res.get("num_turns") or len(api_reqs),
        "cost_usd": round(float(res.get("total_cost_usd") or 0.0), 4),
        "ctx_tokens": ctx_tot,
        "fresh_tokens": int(usage.get("input_tokens") or 0) + int(usage.get("cache_creation_input_tokens") or 0),
        "tool_result_kb": round(tool_bytes / 1024.0, 1),
    }


def main() -> int:
    ap = argparse.ArgumentParser(description="Blackboxed sandboxed 1v1 benchmark: no tokgrep vs tokgrep MCP.")
    ap.add_argument("--repo", required=True, help="Local git repository path.")
    ap.add_argument("--commit", default="HEAD", help="Frozen git commit/ref.")
    ap.add_argument("--prompt", required=True, help="Exact prompt run on both arms.")
    ap.add_argument("--model", default="claude-opus-5-5", help="Claude model name.")
    ap.add_argument("--effort", default="medium", help="Effort level.")
    ap.add_argument("--tokgrep", default=shutil.which("tokgrep") or "tokgrep", help="Path to tokgrep binary.")
    ap.add_argument("--claude", default=shutil.which("claude") or "claude", help="Path to claude CLI.")
    ap.add_argument("--timeout", type=int, default=600, help="Per-arm timeout in seconds.")
    ap.add_argument("--out", default="", help="Optional directory to keep stream logs.")
    ns = ap.parse_args()

    repo = Path(ns.repo).resolve()
    work = Path(ns.out).resolve() if ns.out else Path(tempfile.mkdtemp(prefix="tokgrep_1v1_"))
    work.mkdir(parents=True, exist_ok=True)
    bin_ctrl = make_bin_dir(work / "bin_control", False, ns.tokgrep)
    bin_tg = make_bin_dir(work / "bin_tokgrep", True, ns.tokgrep)

    t1 = make_sandbox(repo, work / "sb_control", ns.commit)
    t2 = make_sandbox(repo, work / "sb_tokgrep", ns.commit)
    assert t1 == t2, f"sandbox tree mismatch: {t1} vs {t2}"

    ctrl = run_arm(ns.claude, ns.model, ns.effort, ns.prompt, work / "sb_control", bin_ctrl, False, work / "control", ns.timeout)
    tg = run_arm(ns.claude, ns.model, ns.effort, ns.prompt, work / "sb_tokgrep", bin_tg, True, work / "tokgrep", ns.timeout)

    def delta(a: float, b: float) -> str:
        return f"{100.0 * (a - b) / b:+.1f}%" if b else "N/A"

    print(f"### Blackboxed 1v1 on `{repo.name}` (`{ns.model}`, `{ns.effort}`, tree `{t1[:8]}`)\n")
    print("| Metric | Control (no tokgrep) | tokgrep MCP | Delta |")
    print("|---|---:|---:|---:|")
    for label, key in [
        ("API requests", "api_reqs"),
        ("Wall time (s)", "wall_s"),
        ("LLM API time (s)", "api_s"),
        ("Total context tokens", "ctx_tokens"),
        ("Fresh context tokens", "fresh_tokens"),
        ("Tool payload (KB)", "tool_result_kb"),
        ("Cost (USD)", "cost_usd"),
    ]:
        print(f"| {label} | {ctrl[key]} | {tg[key]} | {delta(tg[key], ctrl[key])} |")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
