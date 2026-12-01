GO ?= go
NPM ?= npm
export CGO_ENABLED = 0

.PHONY: build test vet smoke check web check-web

build:
	mkdir -p bin
	$(GO) build -trimpath -o bin/pmc ./cmd/pmc
	$(GO) build -trimpath -o bin/pmc-server ./cmd/pmc-server

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

smoke: build
	./scripts/smoke.sh

check: test vet smoke

web:
	$(NPM) --prefix web ci
	$(NPM) --prefix web run build

check-web: build web
	$(NPM) --prefix web run test:e2e
