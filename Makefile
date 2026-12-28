SHELL := /bin/bash
TEMPL_VERSION ?= v0.3.1118
HARDNESS_VERSION := $(shell go list -m -f '{{.Version}}' github.com/bornholm/hardness)

.PHONY: build generate measure test test-web test-e2e lint web wasm probe clean dokku-deploy watch sdk-extension extensions plugins proto proto-tools

DIST := internal/http/dist
WASM := $(DIST)/lightness.wasm
TOOLS_WASM := $(DIST)/hardness-tools.wasm

# The extensions built into the binary, installed and approved at start.
DEFAULTS_DIST := internal/defaults/dist
DEFAULT_EXTENSIONS := pdf html memory

build: generate wasm web extensions
	CGO_ENABLED=0 go build -o bin/lightness ./cmd/lightness

# The WebAssembly module of the workspace, built with Go as a WASI reactor.
# The Go linker does not declare a maximum memory: wasm-max-memory, a tool of
# hardness run at the version go.mod pins, writes one into the module, so that
# it cannot grow past it. Keep it in step with maxMemoryBytes in
# cmd/lightness-wasm.
wasm: $(WASM) $(TOOLS_WASM)

$(WASM): $(shell find cmd/lightness-wasm internal/sandbox internal/guardfs internal/war -name '*.go' -not -name '*_test.go') go.mod
	mkdir -p $(DIST)
	GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -trimpath -ldflags="-s -w" -o $(WASM) ./cmd/lightness-wasm
	go run github.com/bornholm/hardness/scripts/wasm-max-memory@$(HARDNESS_VERSION) -max 512MiB $(WASM)

# The commands of hardness loaded on first use (unzip, tar, gzip, file, od,
# xxd...), one WASI program built from the hardness go.mod pins. TinyGo
# builds it, as hardness does: a quarter of the size the Go compiler gives.
# The CI installs the TinyGo of .github/actions/setup-tinygo. The page
# fetches it only when a script runs one of them.
TINYGO ?= tinygo
$(TOOLS_WASM): go.mod go.sum
	mkdir -p $(DIST)
	$(TINYGO) build -target=wasip1 -opt=z -no-debug -o $(TOOLS_WASM) github.com/bornholm/hardness/cmd/hardness-tools

# The workspace application, built into $(DIST) as workspace.js,
# workspace.css and their chunks. The previous build is removed first, the
# WebAssembly module and the README stay.
web:
	cd web && npm ci --no-audit --no-fund
	rm -rf $(DIST)/workspace.js $(DIST)/share.js $(DIST)/workspace.css $(DIST)/chunks $(DIST)/worker $(DIST)/assets
	cd web && npm run build

# A WASI program the tests of the shell run as a module of the workspace.
PROBE := web/test/fixtures/probe.wasm

probe: $(PROBE)

$(PROBE): internal/testkit/wasmprobe/main.go go.mod
	mkdir -p $(dir $(PROBE))
	GOOS=wasip1 GOARCH=wasm go build -trimpath -ldflags="-s -w" -o $(PROBE) ./internal/testkit/wasmprobe

test-web: wasm probe
	cd web && npm ci --no-audit --no-fund && npm test
	node --test extensions/tests/

# The browser test of the workspace page: it starts the development server,
# drives Chromium through it, then stops the server.
test-e2e: wasm probe web extensions plugins
	cd web && npx playwright test

# The public SDK of the Web extensions, built with the TypeScript of the
# workspace application into sdk/extension/dist.
sdk-extension: web/node_modules/.bin/tsc
	web/node_modules/.bin/tsc -p sdk/extension

web/node_modules/.bin/tsc:
	cd web && npm ci --no-audit --no-fund

# One zip per Web extension in dist/extensions (the reference extensions
# and the examples), and dist/test-extensions for the browser tests.
extensions: sdk-extension
	extensions/build.sh
	rm -f $(DEFAULTS_DIST)/*.zip
	cp $(addprefix dist/extensions/,$(addsuffix .zip,$(DEFAULT_EXTENSIONS))) $(DEFAULTS_DIST)/

generate: tools/templ/bin/templ
	tools/templ/bin/templ generate

# The SDK of the plugins and the plugins are modules of their own: the
# patterns of the root module do not reach them.
PLUGIN_MODULES := sdk/plugin plugins plugins/library

# The server-side timings recorded in PLAN.md.
measure: plugins
	LIGHTNESS_MEASURE=1 go test -count=1 -run TestMeasure -v ./internal/http/ | grep -E "median|FAIL|^ok"

test:
	go test ./...
	for m in $(PLUGIN_MODULES); do (cd $$m && go test ./...) || exit 1; done

lint:
	go vet ./...
	golangci-lint run ./...
	for m in $(PLUGIN_MODULES); do (cd $$m && go vet ./... && golangci-lint run --config $(CURDIR)/.golangci.yml ./...) || exit 1; done

# The server plugins, static binaries in dist/plugins with their checksums,
# for the descriptors of LIGHTNESS_PLUGINS_DIR.
PLUGINS_DIST := dist/plugins
PLUGIN_BINARIES := render-pdf web-search counter crash echo escape incompatible inventory jobprobe library netprobe settings slow slowstart storage wordcount

plugins:
	mkdir -p $(PLUGINS_DIST)
	cd plugins && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(CURDIR)/$(PLUGINS_DIST)/ ./render-pdf ./web-search ./examples/...
	cd plugins/library && CGO_ENABLED=0 GOEXPERIMENT=simd go build -trimpath -ldflags="-s -w" -o $(CURDIR)/$(PLUGINS_DIST)/library .
	cd $(PLUGINS_DIST) && sha256sum $(PLUGIN_BINARIES) > SHA256SUMS

# The code of the lightness.plugin.v1 contract, committed in
# sdk/plugin/pluginv1. It needs protoc; proto-tools installs the two Go
# generators in GOPATH/bin.
PROTOC_GEN_GO_VERSION ?= v1.36.12
PROTOC_GEN_GO_GRPC_VERSION ?= v1.6.2
GOBIN_DIR := $(shell go env GOPATH)/bin

proto-tools:
	go install google.golang.org/protobuf/cmd/protoc-gen-go@$(PROTOC_GEN_GO_VERSION)
	go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@$(PROTOC_GEN_GO_GRPC_VERSION)

proto: proto-tools
	PATH="$(GOBIN_DIR):$$PATH" protoc -I sdk/plugin/proto \
		--go_out=sdk/plugin --go_opt=module=github.com/bornholm/lightness/sdk/plugin \
		--go-grpc_out=sdk/plugin --go-grpc_opt=module=github.com/bornholm/lightness/sdk/plugin \
		lightness/plugin/v1/plugin.proto

tools/templ/bin/templ:
	mkdir -p tools/templ/bin
	GOBIN=$(CURDIR)/tools/templ/bin go install github.com/a-h/templ/cmd/templ@$(TEMPL_VERSION)

clean:
	rm -rf bin dist

# Deploys a released image on a Dokku host prepared by misc/dokku/setup.sh:
#   make dokku-deploy DOKKU_HOST=dokku@dokku.example.org VERSION=0.4.0
DOKKU_APP ?= lightness
DOKKU_HOST ?= dokku@dokku.example.org
DOKKU_IMAGE ?= ghcr.io/bornholm/lightness

dokku-deploy:
	@test -n "$(VERSION)" || { echo "set VERSION, for example VERSION=0.4.0"; exit 1; }
	ssh $(DOKKU_HOST) git:from-image $(DOKKU_APP) $(DOKKU_IMAGE):$(VERSION)
