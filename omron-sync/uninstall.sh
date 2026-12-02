#!/usr/bin/env bash
set -e

echo "==> Stopping and disabling service..."
if command -v sudo >/dev/null 2>&1; then
    sudo systemctl stop omron-sync.service 2>/dev/null || true
    sudo systemctl disable omron-sync.service 2>/dev/null || true
    if [ -e "/etc/systemd/system/omron-sync.service" ]; then
        sudo rm /etc/systemd/system/omron-sync.service
        sudo systemctl daemon-reload
    fi
fi

echo "==> Removing binary..."
if [ -e "$HOME/.local/bin/omron-sync" ]; then
    rm "$HOME/.local/bin/omron-sync"
fi

echo "==> Uninstalled successfully."
