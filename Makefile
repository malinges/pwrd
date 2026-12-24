# Release binaries are static and cgo-free. Only the race detector needs cgo on Linux.
GO    ?= go
TOOLS := -modfile=tools.mod

.PHONY: build test test-race lint clean

build:
	CGO_ENABLED=0 $(GO) build -trimpath -o bin/ ./cmd/...

test:
	CGO_ENABLED=0 $(GO) test ./...

test-race:
	CGO_ENABLED=1 $(GO) test -race ./...

lint:
	@unformatted=$$(gofmt -l .); if [ -n "$$unformatted" ]; then echo "gofmt needed:"; echo "$$unformatted"; exit 1; fi
	$(GO) vet ./...
	$(GO) tool $(TOOLS) staticcheck ./...

clean:
	rm -rf bin/
