VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
LDFLAGS := -s -w -X github.com/PRLabsInc/yass/internal/version.Version=$(VERSION)

.PHONY: all build build-linux test clean

all: build

build:
	mkdir -p bin
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/yass ./cmd/yass
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/yassd ./cmd/yassd
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/yass-guest ./cmd/yass-guest

build-linux:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/yassd-linux-amd64 ./cmd/yassd
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/yassd-linux-arm64 ./cmd/yassd
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/yass-guest-linux-amd64 ./cmd/yass-guest
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/yass-guest-linux-arm64 ./cmd/yass-guest

test:
	go test -race ./...

clean:
	rm -rf bin dist
