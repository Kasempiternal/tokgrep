# Security Policy

## Reporting a Vulnerability

Please do not open public issues for suspected security vulnerabilities (such as path traversal, symlink escapes, MCP argument injection, or unexpected host file access).

Report issues privately via **GitHub Security Advisories** or email **`izotz.c.m@hotmail.com`** with:
- A minimal reproduction command or MCP JSON-RPC payload
- Expected vs. actual behavior
- OS and `tokgrep` version

Reports are acknowledged within 72 hours and patched with regression tests in `internal/mcp/server_test.go` or `internal/ignore`.
