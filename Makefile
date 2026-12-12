SHELL := /bin/bash
TEMPL_VERSION ?= v0.3.1118
TINYGO ?= tinygo
HARDNESS_DIR ?= ../leash2

.PHONY: build generate test test-web test-e2e lint web wasm clean watch

DIST := internal/http/dist
WASM := $(DIST)/lightness.wasm

build: generate wasm web
	CGO_ENABLED=0 go build -o bin/lightness ./cmd/lightness

# The WebAssembly module of the workspace. The target file caps its memory at
# 512 MiB, and the stack size bounds how deep a script may nest: both are part
# of what bounds a script.
wasm: $(WASM)

$(WASM): $(shell find cmd/lightness-wasm internal/sandbox internal/guardfs internal/war -name '*.go' -not -name '*_test.go') go.mod
	mkdir -p $(DIST)
	$(TINYGO) build -target=./cmd/lightness-wasm/target.json -buildmode=c-shared -no-debug -stack-size=2MB -o $(WASM) ./cmd/lightness-wasm

# The workspace application, built into $(DIST) as workspace.js,
# workspace.css and their chunks. The previous build is removed first, the
# WebAssembly module and the README stay.
web:
	cd web && npm ci --no-audit --no-fund
	rm -rf $(DIST)/workspace.js $(DIST)/workspace.css $(DIST)/chunks $(DIST)/worker $(DIST)/assets
	cd web && npm run build

test-web: wasm
	cd web && npm ci --no-audit --no-fund && npm test

# The browser test of the workspace page: it starts the development server,
# drives Chromium through it, then stops the server.
test-e2e: wasm web
	cd web && npx playwright test

generate: tools/templ/bin/templ
	tools/templ/bin/templ generate

test:
	go test ./...

lint:
	go vet ./...
	golangci-lint run ./...

tools/templ/bin/templ:
	mkdir -p tools/templ/bin
	GOBIN=$(PWD)/tools/templ/bin go install github.com/a-h/templ/cmd/templ@$(TEMPL_VERSION)

clean:
	rm -rf bin dist
