# =============================================================================
# proxy-rotator Makefile
# =============================================================================

BINARY   := proxy-rotator
GO       := go
GOFLAGS  := -ldflags="-X main.version=$(VERSION) -X main.commit=$(shell git describe --always --dirty 2>/dev/null || echo 'unknown')"
VERSION  := $(shell git describe --tags 2>/dev/null || echo "1.0.0")
BUILDDIR := build
INSTALL  := /usr/local/bin

# Systemd
SYSTEMD_DIR := /etc/systemd/system
UNIT_FILE   := proxy-rotator.service

# Default target
.PHONY: all
all: build

# =============================================================================
# Build
# =============================================================================

.PHONY: build
build:
	$(GO) build $(GOFLAGS) -o $(BINARY) .

.PHONY: build-release
build-release: build-release-linux build-release-windows build-release-darwin

.PHONY: build-release-linux
build-release-linux:
	GOOS=linux GOARCH=amd64 $(GO) build $(GOFLAGS) -o $(BUILDDIR)/$(BINARY)-linux-amd64 .
	GOOS=linux GOARCH=arm64 $(GO) build $(GOFLAGS) -o $(BUILDDIR)/$(BINARY)-linux-arm64 .
	strip $(BUILDDIR)/$(BINARY)-linux-* 2>/dev/null || true
	@echo ""
	@echo "Linux builds:"
	@ls -lh $(BUILDDIR)/$(BINARY)-linux-*

.PHONY: build-release-windows
build-release-windows:
	GOOS=windows GOARCH=amd64 $(GO) build $(GOFLAGS) -o $(BUILDDIR)/$(BINARY)-win-x64.exe .
	GOOS=windows GOARCH=386 $(GO) build $(GOFLAGS) -o $(BUILDDIR)/$(BINARY)-win-x86.exe .
	@echo ""
	@echo "Windows builds:"
	@ls -lh $(BUILDDIR)/$(BINARY)-win-*

.PHONY: build-release-darwin
build-release-darwin:
	GOOS=darwin GOARCH=amd64 $(GO) build $(GOFLAGS) -o $(BUILDDIR)/$(BINARY)-mac-amd64 .
	GOOS=darwin GOARCH=arm64 $(GO) build $(GOFLAGS) -o $(BUILDDIR)/$(BINARY)-mac-arm64 .
	@echo ""
	@echo "macOS builds:"
	@ls -lh $(BUILDDIR)/$(BINARY)-mac-*

# =============================================================================
# Install (Linux)
# =============================================================================

.PHONY: install
install: build
	install -d $(DESTDIR)$(INSTALL)
	install -m 0755 $(BINARY) $(DESTDIR)$(INSTALL)/
	install -d $(DESTDIR)/etc/proxy-rotator
	install -m 0644 config.toml $(DESTDIR)/etc/proxy-rotator/
	@echo ""
	@echo "============================================"
	@echo "  proxy-rotator installed!"
	@echo "============================================"
	@echo ""
	@echo "  Binary: $(DESTDIR)$(INSTALL)/$(BINARY)"
	@echo "  Config: $(DESTDIR)/etc/proxy-rotator/config.toml"
	@echo ""
	@echo "  Run:"
	@echo "    $(BINARY) --config /etc/proxy-rotator/config.toml"
	@echo ""
	@echo "  To install as a systemd service:"
	@echo "    sudo make install-service"
	@echo "    sudo systemctl daemon-reload"
	@echo "    sudo systemctl enable --now proxy-rotator"

.PHONY: uninstall
uninstall:
	rm -f $(DESTDIR)$(INSTALL)/$(BINARY)
	systemctl stop proxy-rotator 2>/dev/null || true
	rm -f $(DESTDIR)$(SYSTEMD_DIR)/$(UNIT_FILE)
	systemctl daemon-reload 2>/dev/null || true
	@echo "Uninstalled."

# =============================================================================
# Systemd
# =============================================================================

.PHONY: install-service
install-service:
	install -d $(DESTDIR)$(SYSTEMD_DIR)
	install -m 0644 deploy/$(UNIT_FILE) $(DESTDIR)$(SYSTEMD_DIR)/
	@echo "Service unit installed. Run:"
	@echo "  sudo systemctl daemon-reload"
	@echo "  sudo systemctl enable --now proxy-rotator"

# =============================================================================
# Config
# =============================================================================

CONFIG_DIR := /etc/proxy-rotator

.PHONY: install-config
install-config:
	install -d $(DESTDIR)$(CONFIG_DIR)
	install -m 0644 config.toml $(DESTDIR)$(CONFIG_DIR)/
	@echo "Config installed to $(DESTDIR)$(CONFIG_DIR)/config.toml"

# =============================================================================
# Development
# =============================================================================

.PHONY: run
run:
	$(GO) run . -log-level DEBUG

.PHONY: vet
vet:
	$(GO) vet ./...

.PHONY: fmt
fmt:
	$(GO) fmt ./...

.PHONY: tidy
tidy:
	$(GO) mod tidy

.PHONY: clean
clean:
	rm -f $(BINARY)
	rm -rf $(BUILDDIR)
	rm -f final_config.json test_*.json

# =============================================================================
# Quick install from GitHub (no clone needed)
# =============================================================================

.PHONY: install-quick
install-quick:
	@echo "Downloading and installing proxy-rotator..."
	curl -fsSL https://raw.githubusercontent.com/LimonTH/proxy-rotator/main/install.sh | bash