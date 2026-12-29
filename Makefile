BINARY := cpa-agy-relay
PLUGIN_DIR := cmd/$(BINARY)
RELAY_BINARY := internal/agy/bin/mcp-relay
VERSION ?= 0.1.0-dev
DIST ?= dist
GOOS ?= $(shell go env GOHOSTOS)
GOARCH ?= $(shell go env GOHOSTARCH)
ABI ?= dual
TAGS := mcp_embed
ifeq ($(ABI),v1)
  TAGS := $(TAGS),agy_v1_only
  FALLBACK := v1/
else ifneq ($(ABI),dual)
  $(error ABI must be dual or v1)
endif

EXT := so
ifeq ($(GOOS),darwin)
  EXT := dylib
else ifeq ($(GOOS),windows)
  EXT := dll
endif
LIBRARY := $(if $(FALLBACK),$(DIST)/$(FALLBACK))$(BINARY).$(EXT)
ARCHIVE := $(DIST)/$(FALLBACK)$(BINARY)_$(VERSION)_$(GOOS)_$(GOARCH)$(if $(FALLBACK),_v1).zip

.PHONY: build mcp-relay fmt test smoke check-abi clean package

build: mcp-relay
	mkdir -p $(dir $(LIBRARY))
	CGO_ENABLED=1 GOOS=$(GOOS) GOARCH=$(GOARCH) go build -tags $(TAGS) -trimpath -buildmode=c-shared \
		-ldflags="-s -w -X github.com/longafterx/cpa-agy-relay/internal/agy.Version=$(VERSION)" -o $(LIBRARY) ./$(PLUGIN_DIR)

mcp-relay:
	mkdir -p $(dir $(RELAY_BINARY))
	CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) go build -trimpath -ldflags="-s -w" -o $(RELAY_BINARY) ./cmd/mcp-relay

fmt:
	gofmt -w cmd internal scripts

test: mcp-relay
	CGO_ENABLED=1 go test -tags $(TAGS) -race ./...

smoke: build
	EXPECTED_PLUGIN_VERSION="$(VERSION)" EXPECTED_ABI="$(ABI)" python3 scripts/abi_smoke.py $(LIBRARY)
ifeq ($(ABI),dual)
	CGO_ENABLED=1 go run ./scripts/abi-v2-smoke $(abspath $(LIBRARY))
endif

check-abi: build
	bash scripts/check_abi.sh $(LIBRARY) $(ABI)

package: build
	mkdir -p $(DIST)
	GOOS= GOARCH= CGO_ENABLED=0 go run scripts/package-release.go -library $(LIBRARY) -archive $(ARCHIVE) -checksum $(ARCHIVE).sha256

clean:
	rm -rf $(BINARY).so $(BINARY).dylib $(BINARY).dll $(BINARY).h $(RELAY_BINARY) $(DIST)
