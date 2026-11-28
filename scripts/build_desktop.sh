#!/usr/bin/env bash

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

GOPATH_DIR="$(go env GOPATH 2>/dev/null || true)"
if [[ -n "$GOPATH_DIR" && -d "$GOPATH_DIR/bin" ]]; then
    export PATH="$PATH:$GOPATH_DIR/bin"
fi

RAW_VERSION="${APP_VERSION:-${RELEASE_VERSION:-}}"
if [[ -z "$RAW_VERSION" ]]; then
    RAW_VERSION="$(git describe --tags --abbrev=0 2>/dev/null || echo "dev")"
fi

if [[ "$RAW_VERSION" == "dev" ]]; then
    GO_VERSION="dev"
    PLIST_VERSION="0.0.0"
elif [[ "$RAW_VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+ ]]; then
    GO_VERSION="$RAW_VERSION"
    PLIST_VERSION="${RAW_VERSION#v}"
else
    GO_VERSION="v${RAW_VERSION#v}"
    PLIST_VERSION="${RAW_VERSION#v}"
fi

OS_NAME="$(uname)"

echo "🖥️  Building AI Flight Dashboard Desktop App (${GO_VERSION})..."

# 1. Build frontend
echo "📦 Building frontend..."
(
    cd frontend
    npm install --silent
    npm run build
)

# 2. On macOS, generate the .app bundle skeleton first so go build output is never clobbered
if [[ "$OS_NAME" == "Darwin" ]]; then
    if ! command -v wails >/dev/null 2>&1; then
        echo "❌ Error: wails CLI not found. Install it with:" >&2
        echo "   go install github.com/wailsapp/wails/v2/cmd/wails@latest" >&2
        exit 1
    fi

    ARCH_NAME="$(uname -m)"
    if [[ "$ARCH_NAME" == "arm64" ]]; then
        WAILS_PLATFORM="${WAILS_PLATFORM:-darwin/arm64}"
    else
        WAILS_PLATFORM="${WAILS_PLATFORM:-darwin/amd64}"
    fi

    echo "📦 Preparing macOS .app bundle skeleton (${WAILS_PLATFORM})..."
    # Skip rebuilding frontend (-s) and go.mod mutations (-m -nosyncgomod).
    # Because main.go lives in cmd/dashboard, root wails build emits a 0644 dummy archive;
    # we replace it with the real 0755 binary after go build completes.
    wails build -platform "$WAILS_PLATFORM" -s -m -nosyncgomod -skipbindings >/dev/null 2>&1 || true

    if [[ ! -d "build/bin/AI Flight Dashboard.app/Contents/MacOS" ]]; then
        echo "❌ Error: Wails failed to create build/bin/AI Flight Dashboard.app bundle skeleton." >&2
        exit 1
    fi

    export CGO_LDFLAGS="-framework UniformTypeIdentifiers"
fi

# 3. Build desktop binary with correct Wails build tags and stamped version
echo "🔨 Building desktop binary..."
mkdir -p build/bin
CGO_ENABLED=1 go build -trimpath \
    -ldflags="-s -w -X ai-flight-dashboard/internal/updater.CurrentVersion=${GO_VERSION}" \
    -tags desktop,production \
    -o build/bin/ai-flight-dashboard \
    ./cmd/dashboard

echo ""
echo "✅ Desktop binary built at: build/bin/ai-flight-dashboard (${GO_VERSION})"
echo ""
echo "Usage:"
echo "  ./build/bin/ai-flight-dashboard          # Native desktop window"
echo "  ./build/bin/ai-flight-dashboard --web    # Web dashboard mode"
echo "  ./build/bin/ai-flight-dashboard --tui    # TUI terminal mode"

# 4. Platform-specific packaging
if [[ "$OS_NAME" == "Darwin" ]]; then
    APP_BUNDLE="build/bin/AI Flight Dashboard.app"
    APP_BIN="${APP_BUNDLE}/Contents/MacOS/ai-flight-dashboard"
    APP_PLIST="${APP_BUNDLE}/Contents/Info.plist"

    echo "📦 Finalizing macOS .app bundle..."
    # Remove the 0644 dummy archive first so install sets clean 0755 executable permissions
    rm -f "$APP_BIN"
    install -m 0755 build/bin/ai-flight-dashboard "$APP_BIN"

    if [[ -f "$APP_PLIST" ]]; then
        plutil -replace CFBundleVersion -string "$PLIST_VERSION" "$APP_PLIST"
        plutil -replace CFBundleShortVersionString -string "$PLIST_VERSION" "$APP_PLIST"
    fi

    codesign --force --deep --sign - "$APP_BUNDLE"
    codesign --verify --deep --strict "$APP_BUNDLE"

    echo "✅ macOS .app bundle created at: ${APP_BUNDLE}"
    echo "   You can now double-click it to run the application!"
fi
