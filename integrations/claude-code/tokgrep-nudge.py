#!/usr/bin/env python3
"""Non-blocking PreToolUse (Bash) nudge toward tokgrep MCP/CLI on noisy repo-wide search/slice commands.

Always exits 0 (never blocks). Emits a 1-line additionalContext hint only when a local Bash command
runs standalone grep/rg, non-mutating find, or chained unnumbered `sed -n` slices where tokgrep_batch,
tokgrep_scope(slices=...), or tokgrep_map avoids truncation, BSD grep pitfalls, and line-number drift.
"""
import json
import re
import sys

REMOTE_OR_SKIP = re.compile(r"\b(?:ssh|tsh|kubectl|docker|podman|sky|colab|gcloud|tokgrep|agrep)\b")
STANDALONE_GREP = re.compile(
    r"(?:^|&&|\|\||;|\$\(|\n)\s*(?:sudo\s+)?(?:git\s+grep|rg\b|(?:egrep|fgrep|grep)\b|(?i:Select-String|findstr)\b)"
)
CONTEXT_FLAGS = re.compile(r"(?:^|\s)-(?:[a-zA-Z]*[CAB]\s*\d+|-(?:context|before-context|after-context)\b)")
PIPE_TRUNC = re.compile(r"\|\s*(?:head|tail|wc|sort|sed|awk)\b")
BROAD_FIND = re.compile(
    r"(?:^|&&|\|\||;|\$\(|\n)\s*(?:sudo\s+)?(?:find\s+(?:\.|\"\.|'\.|/|[A-Za-z0-9_./~-]+)(?![^\n]*-(?:delete|exec|execdir|ok|okdir)\b)|(?i:(?:Get-ChildItem|gci)\b[^\n;&|]*\s-(?:Recurse|r)\b))"
)
MULTI_SED = re.compile(r"\bsed\s+-n\b")


def analyze_command(cmd: str) -> str | None:
    if not cmd or REMOTE_OR_SKIP.search(cmd):
        return None
    if len(MULTI_SED.findall(cmd)) >= 2:
        return (
            "tokgrep tip: multiple `sed -n` slices omit line numbers and risk drift. "
            "Next time prefer `tokgrep_scope(slices=['file:start-end', 'file:line'])` or `tokgrep slice` for 1-call line-numbered slices."
        )
    if STANDALONE_GREP.search(cmd):
        if CONTEXT_FLAGS.search(cmd):
            return (
                "tokgrep tip: `tokgrep` natively supports `-C`/`-A`/`-B` (and MCP `context_lines`/`before_lines`/`after_lines`) "
                "plus `-s` / `tokgrep_scope` for full enclosing functions with token budgeting."
            )
        if PIPE_TRUNC.search(cmd):
            return (
                "tokgrep tip: no need to pipe grep/rg to `head`/`tail`. Use `tokgrep` / `tokgrep_batch` "
                "(already token-budgeted; supports `-m <N>` / `--limit <N>` and `--hidden`)."
            )
        return (
            "tokgrep tip: prefer `tokgrep_batch` / `tokgrep_search` (or `tokgrep -q`) over raw shell grep/rg "
            "for ranked Lstart-Lend definition spans, BSD regex safety, and token-budgeted output."
        )
    if BROAD_FIND.search(cmd):
        return (
            "tokgrep tip: prefer `tokgrep map --depth N -g '<glob>'` (`tokgrep_map`) or `tokgrep_mac` "
            "over raw `find` for token-budgeted repo orientation."
        )
    return None


def main() -> int:
    try:
        data = json.load(sys.stdin)
    except Exception:
        return 0
    if data.get("tool_name") != "Bash":
        return 0
    cmd = (data.get("tool_input") or {}).get("command") or ""
    hint = analyze_command(cmd)
    if hint:
        sys.stdout.write(
            json.dumps(
                {
                    "hookSpecificOutput": {
                        "hookEventName": "PreToolUse",
                        "additionalContext": hint,
                    }
                }
            )
            + "\n"
        )
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except Exception:
        sys.exit(0)
