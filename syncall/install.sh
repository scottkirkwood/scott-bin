#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")"

echo "Running unit tests..."
go test -race -v ./...

INSTALL_DIR="${HOME}/.local/bin"
mkdir -p "${INSTALL_DIR}"

echo "Building and installing syncall..."
go build -o "${INSTALL_DIR}/syncall" .

echo "Installed syncall to ${INSTALL_DIR}/syncall"
