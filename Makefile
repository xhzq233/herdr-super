.PHONY: build build-all test test-py test-go test-js sanitize check clean

GO ?= $(shell command -v go 2>/dev/null || echo /usr/local/go/bin/go)
PYTHON ?= python3
NODE ?= node
GOWORK ?= off
export GOWORK

build:
	mkdir -p bin
	$(GO) build -trimpath -ldflags="-s -w" -o bin/herdr-super-web ./cmd/herdr-super-web
	ln -sf herdr-super-web bin/super-web
	ln -sf herdr-super-web bin/agy-switch

build-all:
	mkdir -p dist
	GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags="-s -w" -o dist/herdr-super-web-linux-amd64 ./cmd/herdr-super-web
	GOOS=darwin GOARCH=arm64 $(GO) build -trimpath -ldflags="-s -w" -o dist/herdr-super-web-darwin-arm64 ./cmd/herdr-super-web

test-py:
	$(PYTHON) -m unittest discover -s tests -p "test_*.py" -v

test-go:
	$(GO) test -race ./...

test-js:
	$(NODE) --check internal/web/assets/super-core.js
	$(NODE) --check internal/web/assets/super.js
	$(NODE) --check internal/web/assets/super-mermaid.js
	$(NODE) --check internal/web/assets/mermaid-frame.js
	$(NODE) --check internal/terminal/web/mobile.js
	$(NODE) --check internal/terminal/web/files.js
	$(NODE) --check internal/terminal/web/geometry.js
	$(NODE) --check internal/terminal/web/super-entry.js
	$(NODE) --test internal/web/assets/super.test.js internal/terminal/web/mobile.test.js internal/terminal/web/files.test.js internal/terminal/web/geometry.test.js

sanitize:
	$(PYTHON) scripts/sanitize-check.py

test: test-py test-go test-js

check: test-py test-go test-js sanitize
	$(GO) vet ./...
	GOOS=linux GOARCH=amd64 $(GO) build ./...
	GOOS=darwin GOARCH=arm64 $(GO) build ./...

clean:
	rm -rf bin/herdr-super-web bin/super-web dist/
