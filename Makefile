BINARY := macos-sensor-exporter
RAW_VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
VERSION ?= $(patsubst v%,%,$(RAW_VERSION))
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)

.PHONY: all build build-all test race vet lint analyze licenses tidy-check soak clean

all: tidy-check analyze licenses vet test build

build:
	CGO_ENABLED=1 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) .

build-all:
	CGO_ENABLED=1 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/$(BINARY)_darwin_arm64 .
	CGO_ENABLED=1 GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/$(BINARY)_darwin_amd64 .

test:
	go test -v ./...

race:
	go test -race -count=1 -v ./...

vet:
	CGO_ENABLED=1 GOOS=darwin GOARCH=arm64 go vet ./...
	CGO_ENABLED=1 GOOS=darwin GOARCH=amd64 go vet ./...

lint:
	golangci-lint run ./...

tidy-check:
	go mod tidy -diff

analyze:
	bash scripts/analyze_cgo.sh

licenses:
	bash scripts/check_licenses.sh

soak:
	bash scripts/verify_soak.sh

clean:
	rm -rf $(BINARY) dist/
