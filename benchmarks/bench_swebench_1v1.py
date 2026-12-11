#!/usr/bin/env python3
"""Reproducible dual-model SWE-bench Verified 1v1 benchmark: Control vs tokgrep v1.5.0.

Key methodological controls:
  - Identical built-in toolset in both arms (Bash, Read, Edit, Write, Glob, Grep).
  - Strict MCP isolation (--strict-mcp-config, --setting-sources "", --disable-slash-commands).
  - Hermetic PATH excluding tokgrep/agrep in Control (verified via preflight shell check
    and post-hoc stream audit).
  - Fresh single-commit git archive sandbox per run (zero future commits, zero test_patch
    exposure during agent execution).
  - Interleaved AB/BA replicate ordering within each worker to balance prompt-cache and
    time-of-day variance.
  - Automated official SWE-bench test_patch grading on a clean reset of test files.
  - Immediate per-run sandbox deletion and append-only JSONL crash-resumable checkpointing.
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

TREATMENT_PROMPT = (
    "Code search tool policy: tokgrep MCP tools (tokgrep_search, tokgrep_batch, tokgrep_scope, "
    "tokgrep_outline, tokgrep_map) are connected and fast. Always use tokgrep MCP tools instead of "
    "Grep, Glob, or Bash grep/rg/sed/find for codebase search, symbol discovery, enclosing function "
    "inspection (tokgrep_scope), and batched line-numbered reads (tokgrep_scope slices); reserve "
    "Read for small targeted edits after locating spans and Bash for running tests and git."
)

CLI_TREATMENT_PROMPT = (
    "Code search tool policy: tokgrep CLI is installed on PATH and fast. Use Bash commands "
    "`tokgrep <pat> <path>`, `tokgrep -q <p1> -q <p2> <path>`, `tokgrep -s <pat> <path>`, "
    "`tokgrep slice <file:start-end>`, and `tokgrep outline <file>` instead of Grep, Glob, "
    "or raw grep/rg/sed/find for codebase search and multi-line inspection; reserve Read for small targeted edits."
)

# Exact verified Anthropic 1h-cached list pricing ($ / 1M tokens; 0.000000000000 residual
# against Claude Code stream-json modelUsage across all 108 SWE-bench runs).
MODEL_RATES_PER_MTOK: dict[str, dict[str, float]] = {
    "claude-sonnet-5-5": {"in": 2.0, "out": 10.0, "cw": 4.0, "cr": 0.10},
    "claude-opus-5-5": {"in": 4.0, "out": 20.0, "cw": 8.0, "cr": 0.20},
}

DEFAULT_SONNET_TASKS = [
    "django__django-16938",
    "django__django-16631",
    "sympy__sympy-24661",
    "sympy__sympy-24443",
    "sphinx-doc__sphinx-11445",
    "sphinx-doc__sphinx-10673",
    "pylint-dev__pylint-6386",
    "django__django-17084",
]

DEFAULT_OPUS_TASKS = [
    "django__django-16938",
    "sympy__sympy-24661",
    "sphinx-doc__sphinx-11445",
    "pylint-dev__pylint-6386",
]

WRITE_LOCK = threading.Lock()


def run_cmd(
    cmd: list[str],
    cwd: str | Path | None = None,
    env: dict[str, str] | None = None,
    timeout: int = 180,
    input_text: str | None = None,
) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        cmd,
        cwd=str(cwd) if cwd else None,
        env=env,
        input=input_text,
        capture_output=True,
        text=True,
        timeout=timeout,
    )


def ensure_commit_cached(repos_cache: Path, repo_slug: str, sha: str) -> Path:
    bare_dir = repos_cache / (repo_slug.replace("/", "__") + ".git")
    repos_cache.mkdir(parents=True, exist_ok=True)
    if not bare_dir.is_dir():
        r = run_cmd(["git", "init", "--bare", str(bare_dir)])
        if r.returncode != 0:
            raise RuntimeError(r.stderr)
        r = run_cmd(["git", "-C", str(bare_dir), "remote", "add", "origin", f"https://github.com/{repo_slug}.git"])
        if r.returncode != 0:
            raise RuntimeError(r.stderr)
    chk = run_cmd(["git", "-C", str(bare_dir), "cat-file", "-e", f"{sha}^{{commit}}"])
    if chk.returncode != 0:
        r = run_cmd(["git", "-C", str(bare_dir), "fetch", "--depth", "1", "origin", sha], timeout=180)
        if r.returncode != 0:
            raise RuntimeError(f"Shallow fetch failed for {repo_slug}@{sha}: {r.stderr}")
    return bare_dir


def venv_spec_for(task: dict[str, Any]) -> tuple[str, str, list[str]]:
    repo = task["repo"]
    ver = str(task.get("version", ""))
    if repo == "django/django":
        return ("django_50", "3.11", ["asgiref>=3.6", "sqlparse>=0.3.1", "pyyaml", "jinja2", "tblib", "tzdata"])
    if repo == "sympy/sympy":
        return ("sympy_112", "3.11", ["mpmath>=1.1.0,<1.4", "pytest"])
    if repo == "sphinx-doc/sphinx":
        if ver.startswith("7."):
            return (
                "sphinx_71",
                "3.11",
                [
                    "docutils>=0.18.1,<0.21",
                    "Jinja2>=3.0",
                    "Pygments>=2.13",
                    "snowballstemmer>=2.0",
                    "babel>=2.9",
                    "alabaster>=0.7,<0.8",
                    "imagesize>=1.3",
                    "requests>=2.25.0",
                    "packaging>=21.0",
                    "sphinxcontrib-applehelp",
                    "sphinxcontrib-devhelp",
                    "sphinxcontrib-htmlhelp>=2.0.0",
                    "sphinxcontrib-jsmath",
                    "sphinxcontrib-qthelp",
                    "sphinxcontrib-serializinghtml>=1.1.5",
                    "pytest>=7.0,<8.0",
                    "html5lib",
                ],
            )
        return (
            "sphinx_52",
            "3.10",
            [
                "docutils>=0.18,<0.20",
                "Jinja2>=3.0",
                "Pygments>=2.12",
                "snowballstemmer>=2.0",
                "babel>=2.9",
                "alabaster>=0.7,<0.8",
                "imagesize>=1.3",
                "requests>=2.25.0",
                "packaging>=21.0",
                "importlib-metadata>=4.8",
                "sphinxcontrib-applehelp<1.0.8",
                "sphinxcontrib-devhelp<1.0.6",
                "sphinxcontrib-htmlhelp>=2.0.0,<2.0.5",
                "sphinxcontrib-jsmath",
                "sphinxcontrib-qthelp<1.0.7",
                "sphinxcontrib-serializinghtml>=1.1.5,<1.1.10",
                "pytest>=7.0,<8.0",
                "html5lib",
            ],
        )
    if repo == "pylint-dev/pylint":
        return (
            "pylint_214",
            "3.10",
            [
                "astroid>=2.11.5,<=2.12.0-dev0",
                "dill>=0.2",
                "isort>=4.2.5,<6",
                "mccabe>=0.6,<0.8",
                "platformdirs>=2.2.0",
                "py>=1.11.0",
                "tomli>=1.1.0",
                "tomlkit>=0.10.1",
                "typing-extensions>=3.10.0",
                "pytest>=7.0,<8.0",
                "pytest-benchmark",
            ],
        )
    raise ValueError(f"Unsupported repo: {repo}")


def ensure_venv(venvs_cache: Path, key: str, py_ver: str, packages: list[str]) -> Path:
    vdir = venvs_cache / key
    py_bin = vdir / "bin" / "python"
    marker = vdir / ".ready_v1"
    if marker.exists() and py_bin.exists():
        return vdir
    venvs_cache.mkdir(parents=True, exist_ok=True)
    if vdir.exists():
        shutil.rmtree(vdir)
    r = run_cmd(["uv", "venv", "--python", py_ver, str(vdir)], timeout=180)
    if r.returncode != 0:
        raise RuntimeError(f"uv venv failed for {key}: {r.stderr}")
    if packages:
        r = run_cmd(["uv", "pip", "install", "--python", str(py_bin), *packages], timeout=300)
        if r.returncode != 0:
            raise RuntimeError(f"uv pip install failed for {key}: {r.stderr}")
    marker.write_text("ok\n", encoding="utf-8")
    return vdir


def extract_sandbox(bare_dir: Path, sha: str, dest: Path) -> str:
    dest.mkdir(parents=True, exist_ok=True)
    p1 = subprocess.Popen(["git", "-C", str(bare_dir), "archive", sha], stdout=subprocess.PIPE)
    p2 = subprocess.Popen(["tar", "-x", "-C", str(dest)], stdin=p1.stdout)
    assert p1.stdout is not None
    p1.stdout.close()
    rc2 = p2.wait()
    rc1 = p1.wait()
    if rc1 != 0 or rc2 != 0:
        raise RuntimeError(f"git archive failed: rc1={rc1} rc2={rc2}")
    git_env = {
        **os.environ,
        "GIT_CONFIG_GLOBAL": "/dev/null",
        "GIT_CONFIG_SYSTEM": "/dev/null",
        "GIT_AUTHOR_NAME": "Bench",
        "GIT_AUTHOR_EMAIL": "bench@example.com",
        "GIT_COMMITTER_NAME": "Bench",
        "GIT_COMMITTER_EMAIL": "bench@example.com",
        "GIT_AUTHOR_DATE": "2026-01-01T00:00:00Z",
        "GIT_COMMITTER_DATE": "2026-01-01T00:00:00Z",
    }
    for cmd in (
        ["git", "init", "-q", "-b", "main"],
        ["git", "add", "-A"],
        ["git", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "chore: base snapshot"],
    ):
        r = run_cmd(cmd, cwd=dest, env=git_env)
        if r.returncode != 0:
            raise RuntimeError(f"git setup failed ({cmd}): {r.stderr}")
    tree = run_cmd(["git", "rev-parse", "HEAD^{tree}"], cwd=dest, env=git_env).stdout.strip()
    return tree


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


def generic_test_hint(repo: str) -> str:
    if repo == "django/django":
        return "python tests/runtests.py --parallel=1 <app_or_test_module>"
    return "python -m pytest -q <test_file_path>"


def build_prompt(task: dict[str, Any]) -> str:
    hint = generic_test_hint(task["repo"])
    return (
        "Fix the following GitHub issue in this repository.\n\n"
        f"{task['problem_statement'].strip()}\n\n"
        "Requirements:\n"
        "- Locate the root cause in this repository and implement a clean, minimal fix.\n"
        f"- Run relevant existing tests using `{hint}` to verify your fix and avoid regressions.\n"
        "- Do not run git commit; leave your solution as uncommitted changes in the working tree."
    )


def official_test_command(task: dict[str, Any], py_bin: str) -> tuple[list[str], list[str]]:
    repo = task["repo"]
    tfiles = [l.split(" b/")[-1] for l in task["test_patch"].splitlines() if l.startswith("diff --git ")]
    if repo == "django/django":
        labels: list[str] = []
        for tf in tfiles:
            if not tf.startswith("tests/") or not tf.endswith(".py"):
                continue
            rel = tf[len("tests/") : -3]
            if rel.endswith("/tests") or rel.endswith("/models/base"):
                mod = rel.split("/")[0]
            else:
                mod = rel.replace("/", ".")
            if mod not in labels:
                labels.append(mod)
        return [py_bin, "tests/runtests.py", "--verbosity=2", "--parallel=1", *labels], tfiles
    if repo in ("sympy/sympy", "sphinx-doc/sphinx", "pylint-dev/pylint"):
        py_tests = [
            tf
            for tf in tfiles
            if tf.endswith(".py")
            and "regrtest_data" not in tf
            and (repo != "sphinx-doc/sphinx" or tf.startswith("tests/test_"))
        ]
        return [py_bin, "-m", "pytest", "-q", *py_tests], tfiles
    raise ValueError(repo)


def grade_patch_cleanly(
    bare_dir: Path,
    task: dict[str, Any],
    agent_patch: str,
    venv_dir: Path,
) -> dict[str, Any]:
    """Apply agent_patch (excluding test_patch files) + official test_patch on a pristine checkout."""
    if not agent_patch.strip():
        return {"resolved": False, "test_rc": -1, "patch_applied": False, "reason": "empty_patch"}

    grade_dir = Path(tempfile.mkdtemp(prefix=f"grade_{task['instance_id']}_"))
    try:
        extract_sandbox(bare_dir, task["base_commit"], grade_dir)
        py_bin = str(venv_dir / "bin" / "python")
        cmd, tfiles = official_test_command(task, py_bin)

        p_apply = run_cmd(["git", "apply", "--whitespace=nowarn", "-"], cwd=grade_dir, input_text=agent_patch)
        if p_apply.returncode != 0:
            return {
                "resolved": False,
                "test_rc": -2,
                "patch_applied": False,
                "reason": "agent_patch_apply_failed",
                "stderr_tail": p_apply.stderr[-400:],
            }

        # Reset any test_patch paths to base_commit before applying official test_patch
        for tf in tfiles:
            tf_path = grade_dir / tf
            chk_tracked = run_cmd(["git", "ls-files", "--error-unmatch", tf], cwd=grade_dir)
            if chk_tracked.returncode == 0:
                run_cmd(["git", "checkout", "HEAD", "--", tf], cwd=grade_dir)
            elif tf_path.exists():
                tf_path.unlink()

        p_test_apply = run_cmd(["git", "apply", "--whitespace=nowarn", "-"], cwd=grade_dir, input_text=task["test_patch"])
        if p_test_apply.returncode != 0:
            return {
                "resolved": False,
                "test_rc": -3,
                "patch_applied": True,
                "reason": "test_patch_apply_failed",
                "stderr_tail": p_test_apply.stderr[-400:],
            }

        env = {
            **os.environ,
            "PYTHONPATH": str(grade_dir),
            "PATH": f"{venv_dir / 'bin'}:{os.environ.get('PATH', '')}",
            "PYTHONDONTWRITEBYTECODE": "1",
        }
        try:
            r_test = run_cmd(cmd, cwd=grade_dir, env=env, timeout=240)
            rc = r_test.returncode
            tail = (r_test.stdout + "\n" + r_test.stderr)[-500:]
            return {
                "resolved": rc == 0,
                "test_rc": rc,
                "patch_applied": True,
                "reason": "passed" if rc == 0 else "tests_failed",
                "test_tail": tail,
            }
        except subprocess.TimeoutExpired:
            return {"resolved": False, "test_rc": -4, "patch_applied": True, "reason": "test_timeout"}
    finally:
        shutil.rmtree(grade_dir, ignore_errors=True)


def parse_stream_metrics(stream_text: str, model: str, with_tokgrep: bool) -> dict[str, Any]:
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
                                "pattern": str(inp_obj.get("pattern") or "")[:120],
                                "budget_tokens": inp_obj.get("budget_tokens", inp_obj.get("budget")),
                                "pattern_count": len(inp_obj["patterns"]) if isinstance(inp_obj.get("patterns"), list) else (1 if inp_obj.get("pattern") else 0),
                            }
                        )
                        if not with_tokgrep:
                            control_leak_count += 1
                    elif tname == "Bash" and re.search(r"\b(?:tokgrep|agrep)\b", inp_str):
                        tokgrep_calls += 1
                        pending_tg_calls.append(
                            {
                                "id": blk.get("id"),
                                "tool": "Bash:tokgrep",
                                "pattern": str(inp_obj.get("command") or "")[:120],
                                "budget_tokens": None,
                                "pattern_count": None,
                            }
                        )
                        if not with_tokgrep:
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
            "pattern": c["pattern"],
            "budget_tokens": c["budget_tokens"],
            "pattern_count": c["pattern_count"],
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
    rates = MODEL_RATES_PER_MTOK.get(model, {"in": 2.0, "out": 10.0, "cw": 4.0, "cr": 0.10})
    # Only adjust genuine Turn-1 cold-cache misses (turn1_cache_read == 0); warm runs stay untouched.
    static_prefix_est = 6890 if (model == "claude-opus-5-5" and with_tokgrep) else (5082 if model == "claude-opus-5-5" else (7015 if with_tokgrep else 5207))
    t1_cold_surcharge = (static_prefix_est * (rates["cw"] - rates["cr"]) / 1_000_000.0) if t1_cr == 0 and t1_cw >= static_prefix_est else 0.0
    warm_norm_cost_usd = max(0.0, cost_usd - t1_cold_surcharge)

    return {
        "is_error": bool(res.get("is_error", False)),
        "subtype": str(res.get("subtype") or ""),
        "api_s": round((res.get("duration_api_ms") or 0) / 1000.0, 2),
        "api_reqs": len(api_reqs),
        "turns": int(res.get("num_turns") or len(api_reqs)),
        "cost_usd": round(cost_usd, 6),
        "warm_norm_cost_usd": round(warm_norm_cost_usd, 6),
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


def execute_single_run(
    claude_bin: str,
    tokgrep_bin: str,
    model: str,
    effort: str,
    task: dict[str, Any],
    replicate: int,
    arm: str,
    order_code: str,
    bare_dir: Path,
    venv_dir: Path,
    artifacts_dir: Path,
    timeout_s: int,
) -> dict[str, Any]:
    with_tokgrep_bin = arm in ("tokgrep", "tokgrep_cli")
    with_mcp = arm == "tokgrep"
    run_id = f"{model}__{task['instance_id']}__r{replicate}__{arm}"
    run_art = artifacts_dir / run_id
    run_art.mkdir(parents=True, exist_ok=True)
    work_tmp = Path(tempfile.mkdtemp(prefix=f"swe_run_{arm}_"))
    try:
        sb = work_tmp / "repo"
        tree_sha = extract_sandbox(bare_dir, task["base_commit"], sb)
        bin_dir = make_bin_dir(work_tmp / "bin", with_tokgrep_bin, tokgrep_bin)

        tel_path = run_art / "tokgrep_telemetry.jsonl"
        mcp_cfg = work_tmp / "mcp.json"
        if with_mcp:
            cfg = {
                "mcpServers": {
                    "tokgrep": {
                        "command": str(bin_dir / "tokgrep"),
                        "args": ["mcp"],
                        "env": {"TOKGREP_TELEMETRY_PATH": str(tel_path)},
                    }
                }
            }
        else:
            cfg = {"mcpServers": {}}
        mcp_cfg.write_text(json.dumps(cfg), encoding="utf-8")

        env = {
            "HOME": os.environ.get("HOME", ""),
            "USER": os.environ.get("USER", ""),
            "PATH": f"{venv_dir / 'bin'}:{bin_dir}:/usr/bin:/bin:/usr/sbin:/sbin",
            "VIRTUAL_ENV": str(venv_dir),
            "TERM": "xterm-256color",
            "PYTHONPATH": str(sb),
            "PYTHONDONTWRITEBYTECODE": "1",
            "GIT_CONFIG_GLOBAL": "/dev/null",
            "GIT_CONFIG_SYSTEM": "/dev/null",
        }
        if with_tokgrep_bin:
            env["TOKGREP_TELEMETRY_PATH"] = str(tel_path)

        # Preflight hermetic check
        if not with_tokgrep_bin:
            chk = run_cmd(["/bin/sh", "-c", "command -v tokgrep || command -v agrep || true"], env=env).stdout.strip()
            if chk:
                raise RuntimeError(f"Control arm leaked binary on PATH: {chk}")

        prompt = build_prompt(task)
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
            cmd.extend(["--append-system-prompt", TREATMENT_PROMPT])
        elif arm == "tokgrep_cli":
            cmd.extend(["--append-system-prompt", CLI_TREATMENT_PROMPT])
        cmd.extend(["--", prompt])

        t0 = time.perf_counter()
        timed_out = False
        rc = -1
        stdout_text = ""
        stderr_text = ""
        try:
            proc = subprocess.run(cmd, cwd=str(sb), env=env, capture_output=True, text=True, timeout=timeout_s)
            rc = proc.returncode
            stdout_text = proc.stdout
            stderr_text = proc.stderr
        except subprocess.TimeoutExpired as exc:
            timed_out = True
            stdout_text = exc.stdout.decode("utf-8", errors="replace") if isinstance(exc.stdout, bytes) else (exc.stdout or "")
            stderr_text = exc.stderr.decode("utf-8", errors="replace") if isinstance(exc.stderr, bytes) else (exc.stderr or "")
        wall_s = round(time.perf_counter() - t0, 2)

        (run_art / "stream.jsonl").write_text(stdout_text, encoding="utf-8")
        if stderr_text:
            (run_art / "stderr.log").write_text(stderr_text[-4000:], encoding="utf-8")

        diff_p = run_cmd(["git", "diff", "HEAD"], cwd=sb, env=env)
        agent_patch = diff_p.stdout
        (run_art / "agent.patch").write_text(agent_patch, encoding="utf-8")
        patch_files = sum(1 for l in agent_patch.splitlines() if l.startswith("diff --git "))

        metrics = parse_stream_metrics(stdout_text, model, with_tokgrep_bin)
        grade = grade_patch_cleanly(bare_dir, task, agent_patch, venv_dir)

        return {
            "run_id": run_id,
            "model": model,
            "effort": effort,
            "instance_id": task["instance_id"],
            "repo": task["repo"],
            "difficulty": task.get("difficulty", ""),
            "replicate": replicate,
            "arm": arm,
            "order": order_code,
            "tree_sha": tree_sha[:12],
            "rc": rc,
            "timed_out": timed_out,
            "wall_s": wall_s,
            "patch_bytes": len(agent_patch.encode("utf-8")),
            "patch_files": patch_files,
            "resolved": grade["resolved"],
            "test_rc": grade["test_rc"],
            "grade_reason": grade["reason"],
            **metrics,
        }
    finally:
        shutil.rmtree(work_tmp, ignore_errors=True)


def exact_wilcoxon_signed_rank(diffs: list[float]) -> float:
    """Two-sided Wilcoxon signed-rank p-value (exact for n<=18, tie-corrected normal approx for n>18)."""
    nz = [d for d in diffs if abs(d) > 1e-12]
    n = len(nz)
    if n == 0:
        return 1.0
    abs_vals = [abs(d) for d in nz]
    order = sorted(range(n), key=lambda i: abs_vals[i])
    ranks = [0.0] * n
    tie_corr = 0.0
    i = 0
    while i < n:
        j = i
        while j + 1 < n and abs(abs_vals[order[j + 1]] - abs_vals[order[i]]) < 1e-12:
            j += 1
        t_k = j - i + 1
        if t_k > 1:
            tie_corr += t_k * (t_k * t_k - 1) / 48.0
        avg_r = (i + j + 2) / 2.0
        for k in range(i, j + 1):
            ranks[order[k]] = avg_r
        i = j + 1
    w_pos = sum(ranks[idx] for idx, d in enumerate(nz) if d > 0)
    w_neg = sum(ranks[idx] for idx, d in enumerate(nz) if d < 0)
    w_obs = min(w_pos, w_neg)

    if n <= 18:
        total = 1 << n
        extreme = 0
        for mask in range(total):
            s = 0.0
            for bit in range(n):
                if (mask >> bit) & 1:
                    s += ranks[bit]
            if min(s, (n * (n + 1) / 2.0) - s) <= w_obs + 1e-9:
                extreme += 1
        return min(1.0, extreme / total)

    mean_w = n * (n + 1) / 4.0
    var_w = n * (n + 1) * (2 * n + 1) / 24.0 - tie_corr
    if var_w <= 0:
        return 1.0
    z = (abs(w_pos - mean_w) - 0.5) / math.sqrt(var_w)
    return min(1.0, math.erfc(z / math.sqrt(2.0)))


def exact_mcnemar_p(b: int, c: int) -> float:
    disc = b + c
    if disc == 0:
        return 1.0
    k = min(b, c)
    return min(1.0, 2.0 * sum(math.comb(disc, i) for i in range(k + 1)) / (2**disc))


def bootstrap_ci_pct_delta(
    ctrl_vals: list[float],
    tg_vals: list[float],
    n_boot: int = 5000,
    seed: int = 42,
) -> tuple[float, float, float]:
    """Paired bootstrap 95% CI on relative delta (sum(tg)-sum(ctrl))/sum(ctrl) * 100."""
    n = len(ctrl_vals)
    if n == 0 or sum(ctrl_vals) == 0:
        return (0.0, 0.0, 0.0)
    obs = 100.0 * (sum(tg_vals) - sum(ctrl_vals)) / sum(ctrl_vals)
    rng = random.Random(seed)
    samples: list[float] = []
    for _ in range(n_boot):
        c_s = 0.0
        t_s = 0.0
        for _ in range(n):
            idx = rng.randrange(n)
            c_s += ctrl_vals[idx]
            t_s += tg_vals[idx]
        if c_s > 0:
            samples.append(100.0 * (t_s - c_s) / c_s)
    samples.sort()
    lo = samples[int(0.025 * len(samples))]
    hi = samples[int(0.975 * len(samples))]
    return (round(obs, 2), round(lo, 2), round(hi, 2))


def summarize_records(records: list[dict[str, Any]], treat_arm: str = "tokgrep", base_arm: str = "control") -> dict[str, Any]:
    def agg_group(rows: list[dict[str, Any]]) -> dict[str, Any]:
        pairs: dict[tuple[str, str, int], dict[str, dict[str, Any]]] = {}
        for r in rows:
            pairs.setdefault((r["model"], r["instance_id"], r["replicate"]), {})[r["arm"]] = r
        complete = [(k, v[base_arm], v[treat_arm]) for k, v in sorted(pairs.items()) if base_arm in v and treat_arm in v]
        if not complete:
            return {"n_pairs": 0}

        ctrl_res = sum(1 for _, c, _ in complete if c["resolved"])
        tg_res = sum(1 for _, _, t in complete if t["resolved"])
        tg_only_res = sum(1 for _, c, t in complete if t["resolved"] and not c["resolved"])
        ctrl_only_res = sum(1 for _, c, t in complete if c["resolved"] and not t["resolved"])

        metrics_summary: dict[str, Any] = {}
        for key in ("ctx_tokens", "fresh_tokens", "cost_usd", "warm_norm_cost_usd", "wall_s", "api_s", "api_reqs", "tool_result_kb", "output_tokens"):
            cv = [float(c[key]) for _, c, _ in complete]
            tv = [float(t[key]) for _, _, t in complete]
            diffs = [t - c for c, t in zip(cv, tv)]
            rel_pct, ci_lo, ci_hi = bootstrap_ci_pct_delta(cv, tv)
            paired_pcts = [100.0 * (t - c) / c for c, t in zip(cv, tv) if c > 0]
            # Task-clustered inference: aggregate per unique instance_id first
            by_iid: dict[str, list[tuple[float, float]]] = {}
            for (_, iid, _), c_rec, t_rec in complete:
                by_iid.setdefault(iid, []).append((float(c_rec[key]), float(t_rec[key])))
            t_cv = [sum(x[0] for x in v) for v in by_iid.values()]
            t_tv = [sum(x[1] for x in v) for v in by_iid.values()]
            t_diffs = [t - c for c, t in zip(t_cv, t_tv)]
            _, t_ci_lo, t_ci_hi = bootstrap_ci_pct_delta(t_cv, t_tv)
            metrics_summary[key] = {
                "ctrl_sum": round(sum(cv), 4),
                "tg_sum": round(sum(tv), 4),
                "ctrl_median": round(statistics.median(cv), 4),
                "tg_median": round(statistics.median(tv), 4),
                "ctrl_mean": round(statistics.fmean(cv), 4),
                "tg_mean": round(statistics.fmean(tv), 4),
                "sum_delta_pct": rel_pct,
                "sum_delta_ci95": [ci_lo, ci_hi],
                "task_clustered_ci95": [t_ci_lo, t_ci_hi],
                "task_wilcoxon_p": exact_wilcoxon_signed_rank(t_diffs),
                "task_n": len(by_iid),
                "task_tg_wins": sum(1 for d in t_diffs if d < 0),
                "paired_median_delta_pct": round(statistics.median(paired_pcts), 2) if paired_pcts else 0.0,
                "wilcoxon_p": exact_wilcoxon_signed_rank(diffs),
                "tg_wins": sum(1 for d in diffs if d < 0),
                "ctrl_wins": sum(1 for d in diffs if d > 0),
            }

        return {
            "n_pairs": len(complete),
            "n_runs": len(complete) * 2,
            "control_resolved": ctrl_res,
            "control_resolve_pct": round(100.0 * ctrl_res / len(complete), 2),
            "tokgrep_resolved": tg_res,
            "tokgrep_resolve_pct": round(100.0 * tg_res / len(complete), 2),
            "resolve_discordant_tg_only": tg_only_res,
            "resolve_discordant_ctrl_only": ctrl_only_res,
            "resolve_mcnemar_p": exact_mcnemar_p(tg_only_res, ctrl_only_res),
            "control_leaks_total": sum(int(c["control_leak_count"]) for _, c, _ in complete),
            "tokgrep_calls_median": round(statistics.median(int(t["tokgrep_calls"]) for _, _, t in complete), 1),
            "tokgrep_calls_total": sum(int(t["tokgrep_calls"]) for _, _, t in complete),
            "metrics": metrics_summary,
        }

    models = sorted({r["model"] for r in records})
    tasks = sorted({r["instance_id"] for r in records})
    return {
        "overall": agg_group(records),
        "by_model": {m: agg_group([r for r in records if r["model"] == m]) for m in models},
        "by_task": {t: agg_group([r for r in records if r["instance_id"] == t]) for t in tasks},
        "by_model_task": {
            f"{m}__{t}": agg_group([r for r in records if r["model"] == m and r["instance_id"] == t])
            for m in models
            for t in tasks
            if any(r["model"] == m and r["instance_id"] == t for r in records)
        },
    }


def main() -> int:
    ap = argparse.ArgumentParser(description="Run replicated dual-model SWE-bench Verified 1v1 benchmark.")
    ap.add_argument("--dataset", required=True, help="Path to swebench_verified_500.json.")
    ap.add_argument("--cache-dir", required=True, help="Shared bare git repos + uv venvs cache dir.")
    ap.add_argument("--work-dir", required=True, help="Directory for runs.jsonl and raw stream logs.")
    ap.add_argument("--public-out", required=True, help="Output JSON path for anonymized summary & per-run table.")
    ap.add_argument("--tokgrep", default=shutil.which("tokgrep") or os.path.expanduser("~/.local/bin/tokgrep"))
    ap.add_argument("--claude", default=shutil.which("claude") or "claude")
    ap.add_argument("--effort", default="medium")
    ap.add_argument("--replicates", type=int, default=3)
    ap.add_argument("--timeout", type=int, default=480)
    ap.add_argument("--workers", type=int, default=2, help="Parallel task workers (pairs run sequentially per worker).")
    ap.add_argument("--sonnet-tasks", default=",".join(DEFAULT_SONNET_TASKS))
    ap.add_argument("--opus-tasks", default=",".join(DEFAULT_OPUS_TASKS))
    ap.add_argument("--skip-opus", action="store_true")
    ap.add_argument("--skip-sonnet", action="store_true")
    ap.add_argument("--include-cli-arm", action="store_true", help="Also run third arm tokgrep_cli (zero MCP schema overhead).")
    ap.add_argument("--recompute-only", action="store_true", help="Re-parse stream.jsonl traces & recompute statistics from existing runs.jsonl without executing new runs.")
    ns = ap.parse_args()

    with open(ns.dataset, "r", encoding="utf-8") as fh:
        dataset = {r["instance_id"]: r for r in json.load(fh)}

    cache_dir = Path(ns.cache_dir)
    repos_cache = cache_dir / "repos"
    venvs_cache = cache_dir / "venvs"
    work_dir = Path(ns.work_dir)
    work_dir.mkdir(parents=True, exist_ok=True)
    artifacts_dir = work_dir / "artifacts"
    jsonl_path = work_dir / "runs.jsonl"

    arms_list = ["control", "tokgrep", "tokgrep_cli"] if ns.include_cli_arm else ["control", "tokgrep"]

    # Build paired schedule (each item runs assigned arms sequentially within a worker)
    pair_jobs: list[tuple[str, str, int, list[str], str]] = []
    if not ns.skip_sonnet:
        for iid in [x.strip() for x in ns.sonnet_tasks.split(",") if x.strip()]:
            for rep in range(1, ns.replicates + 1):
                base_order = ["control", "tokgrep"] if rep % 2 == 1 else ["tokgrep", "control"]
                order = base_order + (["tokgrep_cli"] if ns.include_cli_arm else [])
                code = ("AB" if rep % 2 == 1 else "BA") + ("C" if ns.include_cli_arm else "")
                pair_jobs.append(("claude-sonnet-5-5", iid, rep, order, code))
    if not ns.skip_opus:
        for iid in [x.strip() for x in ns.opus_tasks.split(",") if x.strip()]:
            for rep in range(1, ns.replicates + 1):
                base_order = ["control", "tokgrep"] if rep % 2 == 1 else ["tokgrep", "control"]
                order = base_order + (["tokgrep_cli"] if ns.include_cli_arm else [])
                code = ("AB" if rep % 2 == 1 else "BA") + ("C" if ns.include_cli_arm else "")
                pair_jobs.append(("claude-opus-5-5", iid, rep, order, code))

    total_planned = len(pair_jobs) * len(arms_list)
    completed: dict[tuple[str, str, int, str], dict[str, Any]] = {}
    if jsonl_path.exists():
        for ln in jsonl_path.read_text(encoding="utf-8").splitlines():
            if not ln.strip():
                continue
            rec = json.loads(ln)
            completed[(rec["model"], rec["instance_id"], int(rec["replicate"]), rec["arm"])] = rec
    print(f"Loaded {len(completed)} existing completed runs; planned total runs={total_planned}", flush=True)

    if ns.recompute_only:
        for rec in completed.values():
            sp = artifacts_dir / rec["run_id"] / "stream.jsonl"
            if sp.exists():
                m_re = parse_stream_metrics(sp.read_text(encoding="utf-8"), rec["model"], rec["arm"] != "control")
                rec["warm_norm_cost_usd"] = m_re["warm_norm_cost_usd"]
                rec["tokgrep_call_traces"] = m_re["tokgrep_call_traces"]
        t_start = time.perf_counter()
    else:
        needed_iids = sorted({iid for _, iid, _, _, _ in pair_jobs})
        bare_map: dict[str, Path] = {}
        venv_map: dict[str, Path] = {}
        for iid in needed_iids:
            task = dataset[iid]
            bare_map[iid] = ensure_commit_cached(repos_cache, task["repo"], task["base_commit"])
            vkey, py_ver, pkgs = venv_spec_for(task)
            venv_map[iid] = ensure_venv(venvs_cache, vkey, py_ver, pkgs)
        print(f"Caches ready for {len(needed_iids)} tasks.", flush=True)

        def run_pair(job: tuple[str, str, int, list[str], str]) -> list[dict[str, Any]]:
            model, iid, rep, order, code = job
            task = dataset[iid]
            out_recs: list[dict[str, Any]] = []
            for arm in order:
                key = (model, iid, rep, arm)
                if key in completed:
                    out_recs.append(completed[key])
                    continue
                rec = execute_single_run(
                    ns.claude,
                    ns.tokgrep,
                    model,
                    ns.effort,
                    task,
                    rep,
                    arm,
                    code,
                    bare_map[iid],
                    venv_map[iid],
                    artifacts_dir,
                    ns.timeout,
                )
                with WRITE_LOCK:
                    with open(jsonl_path, "a", encoding="utf-8") as fh:
                        fh.write(json.dumps(rec) + "\n")
                        fh.flush()
                    completed[key] = rec
                    done_cnt = len(completed)
                    print(
                        f"[{done_cnt:03d}/{total_planned}] {model} {iid} r{rep} ({code}) {arm:11s} | "
                        f"resolved={str(rec['resolved']):5s} | wall={rec['wall_s']:5.1f}s | reqs={rec['api_reqs']:2d} | "
                        f"ctx={rec['ctx_tokens']:7d} | cost=${rec['cost_usd']:.4f} | tg_calls={rec['tokgrep_calls']:2d} | leaks={rec['control_leak_count']}",
                        flush=True,
                    )
                out_recs.append(rec)
            return out_recs

        t_start = time.perf_counter()
        with ThreadPoolExecutor(max_workers=max(1, ns.workers)) as pool:
            futs = [pool.submit(run_pair, job) for job in pair_jobs]
            for f in as_completed(futs):
                f.result()

    all_recs = [
        completed[(m, iid, rep, arm)]
        for m, iid, rep, _, _ in pair_jobs
        for arm in arms_list
        if (m, iid, rep, arm) in completed
    ]

    tg_ver = run_cmd([ns.tokgrep, "--version"]).stdout.strip()
    cl_ver = run_cmd([ns.claude, "--version"]).stdout.strip()
    summary_mcp = summarize_records(all_recs, treat_arm="tokgrep", base_arm="control")
    summary_cli = summarize_records(all_recs, treat_arm="tokgrep_cli", base_arm="control") if ns.include_cli_arm else None
    summary_cli_vs_mcp = summarize_records(all_recs, treat_arm="tokgrep_cli", base_arm="tokgrep") if ns.include_cli_arm else None
    public_payload = {
        "meta": {
            "tokgrep_version": tg_ver,
            "claude_version": cl_ver,
            "effort": ns.effort,
            "replicates": ns.replicates,
            "timeout_s": ns.timeout,
            "tools": "Bash,Read,Edit,Write,Glob,Grep",
            "treatment_system_prompt": TREATMENT_PROMPT,
            "cli_treatment_system_prompt": CLI_TREATMENT_PROMPT if ns.include_cli_arm else None,
            "elapsed_total_s": round(time.perf_counter() - t_start, 1),
        },
        "summary": summary_mcp,
        "summary_cli_vs_control": summary_cli,
        "summary_cli_vs_mcp": summary_cli_vs_mcp,
        "runs": all_recs,
    }

    pub_path = Path(ns.public_out)
    pub_path.parent.mkdir(parents=True, exist_ok=True)
    pub_path.write_text(json.dumps(public_payload, indent=2), encoding="utf-8")
    print(f"\nDONE! Saved public summary & {len(all_recs)} run records to {pub_path}", flush=True)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
