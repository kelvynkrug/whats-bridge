BINARY  := whats-bridge
PKG     := ./cmd/whats-bridge
BIN_DIR := bin
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

export CGO_ENABLED := 0

.PHONY: build test lint fmt tidy run clean

build:
	@mkdir -p $(BIN_DIR)
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/$(BINARY) $(PKG)

test:
	CGO_ENABLED=1 go test -race ./...

lint:
	golangci-lint run

fmt:
	golangci-lint fmt

tidy:
	go mod tidy

run:
	go run -ldflags "$(LDFLAGS)" $(PKG) daemon

clean:
	rm -rf $(BIN_DIR) dist coverage.out coverage.html
