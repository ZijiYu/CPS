GO ?= go
VERSION ?= 0.1.2
GOOS ?= $(shell $(GO) env GOOS)
GOARCH ?= $(shell $(GO) env GOARCH)
EXT := so
ifeq ($(GOOS),darwin)
EXT := dylib
endif
PLUGIN := claude-weekly-share

.PHONY: build test check package clean
build:
	mkdir -p dist
	CGO_ENABLED=1 $(GO) build -trimpath -buildmode=c-shared -ldflags '-X github.com/ZijiYu/CPS/internal/plugin.Version=$(VERSION)' -o dist/$(PLUGIN).$(EXT) ./cmd/cps-plugin
	$(GO) build -trimpath -o dist/cps-install ./cmd/cps-install

test:
	$(GO) test -race ./...

check:
	$(GO) vet ./...
	node --check internal/web/app.js

package: build
	python3 scripts/package.py --version $(VERSION) --os $(GOOS) --arch $(GOARCH)

clean:
	rm -rf dist
