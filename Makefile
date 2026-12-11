GO      ?= go
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all build test vet fmt proto web clean

all: build

build:
	$(GO) build -trimpath -ldflags '$(LDFLAGS)' -o bin/raa ./cmd/raa

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -w ./cmd ./internal

# Rebuilds the console bundle into web/dist, which is embedded via go:embed
# and committed so that `go build` needs no Node toolchain.
web:
	cd web && npm install --no-audit --no-fund && npm run build

# Regenerates the committed protobuf output. Contributors do not need protoc;
# it is only required when the .proto files change.
proto:
	protoc -I internal/proto \
		--go_out=. --go_opt=module=github.com/thinkingl/remote_anything_anywhere \
		internal/proto/raa/v1/control.proto

clean:
	rm -rf bin web/dist
