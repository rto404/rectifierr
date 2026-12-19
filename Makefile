GO ?= go
APP := rectifierr
BUILD_DIR := builds
PKG := ./cmd/rectifierr
VERSION ?= 0.2.1
VERSION_LDFLAG := -X rectifierr/internal/app.Version=$(VERSION)

.PHONY: all build linux windows windows-console test vet check fmt clean

# Default: both desktop binaries.
all: linux windows

# Local binary for the current platform.
build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(VERSION_LDFLAG)" -o $(APP) $(PKG)

# Linux desktop binary (static, pure Go).
linux:
	mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags "$(VERSION_LDFLAG)" -o $(BUILD_DIR)/$(APP)-linux-amd64 $(PKG)

# Windows desktop binary (static, pure Go, no console window — use the
# Shutdown button or Task Manager to stop it).
windows:
	mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags "$(VERSION_LDFLAG) -H=windowsgui" -o $(BUILD_DIR)/$(APP)-windows-amd64.exe $(PKG)

# Windows binary with a console attached (for debugging).
windows-console:
	mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags "$(VERSION_LDFLAG)" -o $(BUILD_DIR)/$(APP)-windows-console-amd64.exe $(PKG)

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

check: vet test

fmt:
	$(GO) fmt ./...

clean:
	rm -rf $(BUILD_DIR) $(APP)
