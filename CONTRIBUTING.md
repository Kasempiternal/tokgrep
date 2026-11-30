# Contributing to tokgrep

Contributions, bug reports, language scope improvements, and benchmarks are welcome.

## Development Workflow

```bash
git clone https://github.com/Kasempiternal/tokgrep.git
cd tokgrep
make check
```

`make check` verifies:
1. `go vet ./...`
2. `go test -race ./...`
3. Zero-CGO cross-builds (`linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64`, `windows/amd64`)
4. `python3 scripts/oss_audit.py` (no hardcoded local paths, secrets, or proprietary identifiers)

## Design Principles

- **Zero runtime dependencies:** `CGO_ENABLED=0` pure Go standard library only.
- **Deterministic token budgets:** Output formats must remain bounded so AI coding agents never trigger silent truncation walls.
- **Fail closed on malformed inputs:** Reject invalid MCP parameters cleanly with actionable error messages rather than walking `/` or silent fallbacks.
- **Standard commits:** Use lowercase imperative Conventional Commits (`feat:`, `fix:`, `test:`, `docs:`, `ci:`).
