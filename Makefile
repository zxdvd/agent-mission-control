GO ?= go
export CGO_ENABLED = 0

.PHONY: build test vet smoke check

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
