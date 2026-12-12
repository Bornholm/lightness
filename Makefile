SHELL := /bin/bash
TEMPL_VERSION ?= v0.3.1118
TINYGO ?= tinygo
HARDNESS_DIR ?= ../leash2

.PHONY: build generate test lint web wasm clean watch

build: generate
	CGO_ENABLED=0 go build -o bin/lightness ./cmd/lightness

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
