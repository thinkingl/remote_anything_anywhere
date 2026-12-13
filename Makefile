GO ?= go

# The version rule lives in scripts/build.sh so that a plain `go build` on a
# deployment host produces the same stamp as `make build` here.
# build refuses to produce a binary that fails its own checks: a console that
# compiles but crashes on the first render is exactly the bug this catches.
build: check
	./scripts/build.sh bin/raa

all: build

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

# Frontend tests need the toolchain that only exists where someone built the
# console; skipping with a message is honest, silently passing is not.
web-test:
	@if [ -d web/node_modules ]; then \
		cd web && npm test --silent; \
	else \
		echo "web: node_modules missing, skipping frontend tests"; \
	fi

check: vet test web-test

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
