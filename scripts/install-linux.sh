#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN_DIR="${HOME}/.local/bin"
SYSTEMD_DIR="${HOME}/.config/systemd/user"
CONFIG_DIR="${HOME}/.config/syncdrive"
SERVICE_FILE="${SYSTEMD_DIR}/syncdrive.service"
ADMIN_PORT="${SYNCDRIVE_PORT:-57420}"
ADMIN_ADDR="127.0.0.1:${ADMIN_PORT}"

mkdir -p "${BIN_DIR}" "${SYSTEMD_DIR}" "${CONFIG_DIR}"

cd "${ROOT_DIR}"
GOCACHE="${GOCACHE:-/tmp/go-build}" go build -buildvcs=false -o "${BIN_DIR}/syncdrive-daemon" ./cmd/syncdrive-daemon

cat > "${SERVICE_FILE}" <<EOF
[Unit]
Description=Sync Drive daemon
After=network-online.target

[Service]
Type=simple
ExecStart=${BIN_DIR}/syncdrive-daemon
Environment=SYNCDRIVE_ADMIN_ADDR=${ADMIN_ADDR}
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
EOF

systemctl --user daemon-reload
systemctl --user enable --now syncdrive.service

echo "Sync Drive installed."
echo "Dashboard: http://${ADMIN_ADDR}"
echo "Status:    systemctl --user status syncdrive.service"

