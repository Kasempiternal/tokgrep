#!/usr/bin/env python3
"""Pre-publish hygiene gate ensuring no secrets, hardcoded local home paths, or private tokens exist."""
from __future__ import annotations

import hashlib
import os
import re
import sys
import tarfile

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

SECRET_PATTERNS: list[tuple[str, re.Pattern[str]]] = [
    ("PEM private key", re.compile(r"-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----")),
    ("GitHub token", re.compile(r"\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b|\bgithub_pat_[A-Za-z0-9_]{24,}\b")),
    ("GitLab token", re.compile(r"\bglpat-[A-Za-z0-9_-]{16,}\b")),
    ("API secret key", re.compile(r"\bsk-(?:ant-|proj-)?[A-Za-z0-9_-]{24,}\b|\bAIza[0-9A-Za-z_-]{30,}\b")),
]

LOCAL_PATH_RE = re.compile(r"(?:/Users/[A-Za-z0-9._-]+|/home/[A-Za-z0-9._-]+|[A-Za-z]:(?:\\{1,2}|/)Users(?:\\{1,2}|/)[A-Za-z0-9._-]+)")
WORK_EMAIL_RE = re.compile(r"[A-Za-z0-9._%+-]+@(?!(?:hotmail\.com|users\.noreply\.github\.com|example\.com)\b)[A-Za-z0-9.-]+\.[A-Za-z]{2,}")

# Opaque SHA-256 digests of private company/project tokens that must never appear in public files
FORBIDDEN_WORD_HASHES = {
    "2b5fb173b18e03b26470192c04edb059a73d172d75012846e82ff5403ea0d6b8",
    "513a9049a175a879a7f7a3d5205ae2327f3b8f00d63e064f47b52c2d2e6ca86b",
    "d22c9b8d1aebc40a8f8adb0498e997766556a4bf3871b0859eafc7486cf2418c",
    "96158486f3405047ab1ec647c5ff35fc3e4170d075b185468defa652f7365d5b",
    "c41f35ab718b70b379c77ebbe99c1e20c3ae82ec1b27f1e51dd6b4be08e20e1a",
    "72a71bd449cb8aca155f1859906d364ef026a6b2953f772885fb601fc5309535",
    "9336a45f8f82f6533f745a2bda165847a104e1f2410aab0441e5597933954de3",
}

SKIP_DIRS = {".git", "dist", "__pycache__"}
TEXT_SUFFIXES = (".go", ".mod", ".md", ".py", ".sh", ".yml", ".yaml", ".json", ".jsonl", ".csv", ".toml", ".tex", ".bib", ".bbl", "Makefile", "LICENSE")


def audit_repo(root: str = REPO_ROOT) -> list[str]:
    findings: list[str] = []
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames[:] = [d for d in dirnames if d not in SKIP_DIRS]
        for fname in filenames:
            if not (fname.endswith(TEXT_SUFFIXES) or fname in ("Makefile", "LICENSE")):
                continue
            fpath = os.path.join(dirpath, fname)
            rel = os.path.relpath(fpath, root)
            try:
                with open(fpath, "r", encoding="utf-8") as fh:
                    text = fh.read()
            except (UnicodeDecodeError, OSError):
                continue

            for label, rx in SECRET_PATTERNS:
                if rx.search(text):
                    findings.append(f"{rel}: matched {label}")

            if LOCAL_PATH_RE.search(text):
                findings.append(f"{rel}: hardcoded local user path")

            for em in WORK_EMAIL_RE.findall(text):
                findings.append(f"{rel}: unexpected non-public email domain ({em})")

            for tok in re.findall(r"[A-Za-z0-9_]{3,}", text.lower()):
                if hashlib.sha256(tok.encode("utf-8")).hexdigest() in FORBIDDEN_WORD_HASHES:
                    findings.append(f"{rel}: matched forbidden private identifier hash")
                    break
    findings.extend(audit_arxiv_tarball(root))
    return findings


EXPECTED_TAR_MEMBERS = {"main.tex", "main.bbl", "references.bib"}


def audit_arxiv_tarball(root: str) -> list[str]:
    tar_path = os.path.join(root, "paper", "arxiv-submission.tar.gz")
    if not os.path.exists(tar_path):
        return [f"paper/arxiv-submission.tar.gz: missing arXiv submission archive"]
    try:
        with tarfile.open(tar_path, "r:gz") as tf:
            names = [m.name for m in tf.getmembers()]
    except (tarfile.TarError, OSError) as exc:
        return [f"paper/arxiv-submission.tar.gz: unreadable archive ({exc})"]
    issues: list[str] = []
    if any(n.startswith("._") or "/._" in n for n in names):
        issues.append(f"paper/arxiv-submission.tar.gz: contains AppleDouble metadata entries ({names})")
    if set(names) != EXPECTED_TAR_MEMBERS or len(names) != len(EXPECTED_TAR_MEMBERS):
        issues.append(f"paper/arxiv-submission.tar.gz: expected exact members {sorted(EXPECTED_TAR_MEMBERS)}, got {names}")
    return issues


def main() -> int:
    findings = audit_repo()
    if findings:
        sys.stderr.write("OSS_AUDIT_FAIL:\n" + "\n".join(f"  - {f}" for f in findings) + "\n")
        return 1
    print("OSS_AUDIT_OK: 0 secrets, 0 hardcoded user paths, 0 private identifiers")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
