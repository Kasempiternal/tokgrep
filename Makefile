BINARY := tokgrep
DIST := dist

.PHONY: build install test vet cross-build bench oss-audit paper check clean

build:
	CGO_ENABLED=0 go build -ldflags="-s -w" -o $(BINARY) ./cmd/tokgrep

install:
	@mkdir -p $(HOME)/.local/bin
	@tmp="$(HOME)/.local/bin/.$(BINARY).tmp.$$$$"; \
	CGO_ENABLED=0 go build -ldflags="-s -w" -o "$$tmp" ./cmd/tokgrep && \
	if [ "$$(uname -s)" = "Darwin" ]; then codesign -s - -i $(BINARY) --force "$$tmp"; fi && \
	mv -f "$$tmp" "$(HOME)/.local/bin/$(BINARY)" || { rm -f "$$tmp"; exit 1; }

vet:
	go vet ./...

test:
	TOKGREP_NO_TELEMETRY=1 go test -race ./...

cross-build:
	@mkdir -p $(DIST)
	@for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do \
		os=$${target%/*}; arch=$${target#*/}; ext=""; \
		if [ "$$os" = "windows" ]; then ext=".exe"; fi; \
		echo "Building $$os/$$arch..."; \
		CGO_ENABLED=0 GOOS="$$os" GOARCH="$$arch" go build -ldflags="-s -w" -o "$(DIST)/$(BINARY)-$$os-$$arch$$ext" ./cmd/tokgrep || exit 1; \
	done

bench: build
	python3 benchmarks/bench_self.py --repo . --tokgrep ./$(BINARY)

oss-audit:
	PYTHONPATH=scripts python3 -m unittest discover -s scripts -p 'test_*.py'
	python3 scripts/oss_audit.py

paper:
	@if command -v tectonic >/dev/null 2>&1; then \
		tectonic -X compile --keep-intermediates --outdir paper paper/main.tex && \
		cp paper/main.pdf paper/tokgrep-preprint.pdf && \
		rm -f paper/main.pdf paper/main.aux paper/main.out && \
		python3 -c 'import tarfile; t=tarfile.open("paper/arxiv-submission.tar.gz","w:gz"); [t.add("paper/"+f, arcname=f) for f in ("main.tex","main.bbl","references.bib")]; t.close()'; \
	elif command -v pdflatex >/dev/null 2>&1 && command -v bibtex >/dev/null 2>&1; then \
		cd paper && pdflatex -interaction=nonstopmode main.tex && bibtex main && pdflatex -interaction=nonstopmode main.tex && pdflatex -interaction=nonstopmode main.tex && \
		mv main.pdf tokgrep-preprint.pdf && rm -f main.aux main.out main.log main.blg && \
		python3 -c 'import tarfile; t=tarfile.open("arxiv-submission.tar.gz","w:gz"); [t.add(f, arcname=f) for f in ("main.tex","main.bbl","references.bib")]; t.close()'; \
	else \
		echo "Install tectonic or pdflatex+bibtex to build paper/tokgrep-preprint.pdf"; exit 1; \
	fi

check: vet test cross-build oss-audit clean

clean:
	rm -rf $(BINARY) $(DIST)
