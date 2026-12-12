GO ?= go
GOLANGCI_LINT_VERSION ?= v2.14.0

.PHONY: build test lint check clean

build:
	$(GO) build -trimpath -o bin/nova ./cmd/nova

test:
	$(GO) test ./...

lint:
	$(GO) run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run

check: build test lint

clean:
	rm -f bin/nova
