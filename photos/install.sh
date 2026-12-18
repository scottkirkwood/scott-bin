#!/usr/bin/env bash
set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$DIR"

echo "==> Running Go unit tests..."
go test -v ./...

if command -v node >/dev/null 2>&1; then
    echo "==> Running Web Components math & filter unit tests..."
    node --test internal/ui/math_test.mjs
fi

echo "==> Building photos binary..."
mkdir -p "$HOME/.local/bin"
go build -o "$DIR/photos" .
cp "$DIR/photos" "$HOME/.local/bin/photos"
echo "==> Installed photos binary to $HOME/.local/bin/photos"

UNIT_DIR="$HOME/.config/systemd/user"
if command -v systemctl >/dev/null 2>&1 && systemctl --user status >/dev/null 2>&1; then
    mkdir -p "$UNIT_DIR"
    cp "$DIR/photos-ui.service" "$UNIT_DIR/photos-ui.service"
    systemctl --user daemon-reload
    systemctl --user enable photos-ui.service
    systemctl --user restart photos-ui.service
    echo "==> Enabled and started systemd user service: photos-ui.service (http://127.0.0.1:8787)"
    echo "    Open the app anytime with: photos ui"
else
    echo "==> Launch background server with: photos serve"
    echo "==> Open the app window with:     photos ui"
fi
