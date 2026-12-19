APP := rectifierr
BUILD_DIR := builds
PKG := ./cmd/rectifierr

.PHONY: all linux windows windows-console vet clean

# Default: both desktop binaries.
all: linux windows

# Linux desktop binary (static, pure Go).
linux:
	mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o $(BUILD_DIR)/$(APP)-linux-amd64 $(PKG)

# Windows desktop binary (static, pure Go, no console window — use the
# Shutdown button or Task Manager to stop it).
windows:
	mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags -H=windowsgui -o $(BUILD_DIR)/$(APP)-windows-amd64.exe $(PKG)

# Windows binary with a console attached (for debugging).
windows-console:
	mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o $(BUILD_DIR)/$(APP)-windows-console-amd64.exe $(PKG)

vet:
	go vet $(PKG)

clean:
	rm -rf $(BUILD_DIR)
