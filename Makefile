GO ?= go
GOLANGCI_LINT_VERSION ?= v2.14.0

WORKERS := internal/remote/assets/nova-worker

.PHONY: build workers worker-darwin-arm64 worker-linux-amd64 test lint check clean

build: workers
	$(GO) build -trimpath -o bin/nova ./cmd/nova

workers: worker-darwin-arm64 worker-linux-amd64

worker-darwin-arm64:
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 $(GO) build -trimpath -buildvcs=false -ldflags="-s -w" -o $(WORKERS)-darwin-arm64 ./cmd/nova-worker

worker-linux-amd64:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -buildvcs=false -ldflags="-s -w" -o $(WORKERS)-linux-amd64 ./cmd/nova-worker

test: workers
	$(GO) test ./...

lint:
	$(GO) run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run

check: build test lint

clean:
	rm -f bin/nova $(WORKERS)-darwin-arm64 $(WORKERS)-linux-amd64
