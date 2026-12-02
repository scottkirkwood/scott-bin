#!/usr/bin/env bash
set -e

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$DIR"

echo "==> Running unit tests..."
go test -v ./...

echo "==> Building omron-sync binary..."
mkdir -p "$HOME/.local/bin"
go build -o "$HOME/.local/bin/omron-sync" .

echo "==> Installed binary to $HOME/.local/bin/omron-sync"

SERVICE_SRC="$DIR/omron-sync.service"
SERVICE_DST="/etc/systemd/system/omron-sync.service"

if [ -w "/etc/systemd/system" ]; then
    cp "$SERVICE_SRC" "$SERVICE_DST"
    systemctl daemon-reload
    systemctl enable --now omron-sync.service
    echo "==> Service enabled and started successfully!"
else
    echo ""
    echo "To install and enable the background systemd service, run:"
    echo "  sudo cp \"$SERVICE_SRC\" \"$SERVICE_DST\""
    echo "  sudo systemctl daemon-reload"
    echo "  sudo systemctl enable --now omron-sync.service"
fi
