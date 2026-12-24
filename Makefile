# Release binaries are static and cgo-free. Only the race detector needs cgo on Linux.
GO    ?= go
TOOLS := -modfile=tools.mod

.PHONY: build test test-race lint test-integration package clean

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

# Checks the systemd sandbox of dist/pwrd.service on this machine (needs root).
test-integration:
	pkexec $(CURDIR)/test/sandbox.sh

# The Arch package, from the committed HEAD, built in .build/ (which go ./...
# ignores) from a copy of dist/arch.
package:
	mkdir -p .build && cp dist/arch/PKGBUILD dist/arch/pwrd.install .build/
	cd .build && makepkg -f

clean:
	rm -rf bin/ .build/
