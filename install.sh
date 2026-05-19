#!/usr/bin/env bash
# =============================================================================
# proxy-rotator install script
# =============================================================================
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/LimonTH/proxy-rotator/main/install.sh | bash
#   # or from local:
#   ./install.sh
#   ./install.sh --prefix /usr/local
# =============================================================================
set -euo pipefail

# --- Colors ---
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
CYAN='\033[0;36m'
NC='\033[0m' # No Color

info()  { echo -e "${CYAN}[INFO]${NC} $*"; }
ok()    { echo -e "${GREEN}[OK]${NC}   $*"; }
warn()  { echo -e "${YELLOW}[WARN]${NC} $*"; }
error() { echo -e "${RED}[ERROR]${NC} $*" >&2; exit 1; }

# --- Detect OS and arch ---
OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH="$(uname -m)"

case "$OS" in
    linux)   ;;
    darwin)  OS="darwin" ;;
    *)       error "Unsupported OS: $OS (only Linux and macOS are supported)" ;;
esac

case "$ARCH" in
    x86_64|amd64) ARCH="amd64" ;;
    aarch64|arm64) ARCH="arm64" ;;
    armv7l|arm)    ARCH="armv7" ;;
    *) error "Unsupported architecture: $ARCH" ;;
esac

# --- Options ---
PREFIX="${1:-/usr/local}"
BINDIR="$PREFIX/bin"
CONFIGDIR="/etc/proxy-rotator"
SYSTEMD_DIR="/etc/systemd/system"

# --- Repo info ---
REPO="LimonTH/proxy-rotator"
BINARY_NAME="proxy-rotator"

# --- Figure out where this script is running from ---
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LOCAL_BINARY=""
LOCAL_CONFIG=""
LOCAL_SERVICE=""

if [ -f "$SCRIPT_DIR/$BINARY_NAME" ]; then
    LOCAL_BINARY="$SCRIPT_DIR/$BINARY_NAME"
fi
if [ -f "$SCRIPT_DIR/config.toml" ]; then
    LOCAL_CONFIG="$SCRIPT_DIR/config.toml"
fi
if [ -f "$SCRIPT_DIR/deploy/proxy-rotator.service" ]; then
    LOCAL_SERVICE="$SCRIPT_DIR/deploy/proxy-rotator.service"
fi

# --- Determine binary source ---
if [ -n "$LOCAL_BINARY" ]; then
    info "Found local binary: $LOCAL_BINARY"
    BINARY_SOURCE="$LOCAL_BINARY"
elif command -v go &>/dev/null; then
    info "Building from source..."
    (cd "$SCRIPT_DIR" && go build -o /tmp/$BINARY_NAME .)
    BINARY_SOURCE="/tmp/$BINARY_NAME"
else
    # Download latest release from GitHub
    info "Downloading latest release from GitHub..."
    LATEST_URL="https://api.github.com/repos/$REPO/releases/latest"
    DOWNLOAD_URL=$(curl -fsSL "$LATEST_URL" | grep "browser_download_url" | grep "$OS-$ARCH" | head -1 | cut -d '"' -f 4)
    if [ -z "$DOWNLOAD_URL" ]; then
        # Try build from source with go install
        if command -v go &>/dev/null; then
            info "No prebuilt binary found, building from source..."
            go install "github.com/$REPO@latest" 2>/dev/null || \
                error "Failed to download or build. Please install Go and try again."
            BINARY_SOURCE="$(go env GOPATH)/bin/$BINARY_NAME"
            [ ! -f "$BINARY_SOURCE" ] && error "Binary not found after go install"
        else
            error "No prebuilt binary for $OS-$ARCH and Go is not installed."
        fi
    else
        info "Downloading: $DOWNLOAD_URL"
        curl -fsSL "$DOWNLOAD_URL" -o /tmp/$BINARY_NAME || error "Download failed"
        chmod +x /tmp/$BINARY_NAME
        BINARY_SOURCE="/tmp/$BINARY_NAME"
    fi
fi

# --- Install binary ---
info "Installing binary to $BINDIR..."
mkdir -p "$BINDIR"
cp "$BINARY_SOURCE" "$BINDIR/$BINARY_NAME"
chmod 755 "$BINDIR/$BINARY_NAME"
ok "Binary installed: $BINDIR/$BINARY_NAME"

# --- Install config ---
if [ -n "$LOCAL_CONFIG" ]; then
    info "Installing configuration to $CONFIGDIR..."
    mkdir -p "$CONFIGDIR"
    cp "$LOCAL_CONFIG" "$CONFIGDIR/config.toml"
    chmod 644 "$CONFIGDIR/config.toml"
    ok "Config installed: $CONFIGDIR/config.toml"
else
    warn "No config.toml found locally. Create $CONFIGDIR/config.toml manually."
    echo ""
    echo "  # Quick start config:"
    echo "  mkdir -p $CONFIGDIR"
    echo "  # Download example config:"
    echo "  curl -fsSL https://raw.githubusercontent.com/$REPO/main/config.toml \\"
    echo "    -o $CONFIGDIR/config.toml"
fi

# --- Install systemd service (Linux only) ---
if [ "$OS" = "linux" ] && [ -f /sbin/init ] || [ -f /usr/sbin/init ]; then
    if [ -n "$LOCAL_SERVICE" ]; then
        info "Installing systemd service..."
        mkdir -p "$SYSTEMD_DIR"
        cp "$LOCAL_SERVICE" "$SYSTEMD_DIR/proxy-rotator.service"
        chmod 644 "$SYSTEMD_DIR/proxy-rotator.service"
        systemctl daemon-reload 2>/dev/null || true
        ok "Systemd service installed: $SYSTEMD_DIR/proxy-rotator.service"
        echo ""
        echo "  To enable and start:"
        echo "    sudo systemctl enable --now proxy-rotator"
        echo ""
        echo "  To check status:"
        echo "    sudo systemctl status proxy-rotator"
    fi
fi

echo ""
echo -e "${GREEN}========================================${NC}"
echo -e "${GREEN}  proxy-rotator installed successfully! ${NC}"
echo -e "${GREEN}========================================${NC}"
echo ""
echo "  Binary: $BINDIR/$BINARY_NAME"
echo "  Config: $CONFIGDIR/config.toml"
echo ""
echo "  Run:"
echo "    $BINARY_NAME --config $CONFIGDIR/config.toml"
echo ""
echo "  Or as a systemd service:"
echo "    sudo systemctl enable --now proxy-rotator"
echo ""