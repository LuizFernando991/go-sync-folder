#!/usr/bin/env bash
set -euo pipefail

SERVICE_NAME="${SERVICE_NAME:-syncdrive-server}"
LISTEN_ADDR="${LISTEN_ADDR:-:8080}"
INSTALL_DIR="${INSTALL_DIR:-/opt/syncdrive}"
DATA_DIR="${DATA_DIR:-/var/lib/syncdrive}"
USER_NAME="${USER_NAME:-syncdrive}"
TOKEN="${SYNC_DRIVE_TOKEN:-${TOKEN:-}}"
BIN_SOURCE="${BIN_SOURCE:-}"

if [[ "$(id -u)" -ne 0 ]]; then
  echo "Run as root: sudo $0"
  exit 1
fi

if [[ -z "${TOKEN}" ]]; then
  echo "Set a token before installing:"
  echo "  sudo SYNC_DRIVE_TOKEN='strong-token' $0"
  exit 1
fi

mkdir -p "${INSTALL_DIR}" "${DATA_DIR}"

if ! id -u "${USER_NAME}" >/dev/null 2>&1; then
  useradd --system --home "${DATA_DIR}" --shell /usr/sbin/nologin "${USER_NAME}"
fi

if [[ -n "${BIN_SOURCE}" ]]; then
  install -m 0755 "${BIN_SOURCE}" "${INSTALL_DIR}/syncdrive-server"
elif [[ -f "./cmd/syncdrive-server/main.go" ]]; then
  if ! command -v go >/dev/null 2>&1; then
    echo "Go was not found. Install Go or use BIN_SOURCE=/path/to/syncdrive-server."
    exit 1
  fi
  GOCACHE="${GOCACHE:-/tmp/go-build}" go build -buildvcs=false -o "${INSTALL_DIR}/syncdrive-server" ./cmd/syncdrive-server
  chmod 0755 "${INSTALL_DIR}/syncdrive-server"
else
  echo "Go source code was not found in this directory."
  echo "Options:"
  echo "  1. Run this script from the sync-drive project root."
  echo "  2. Or use BIN_SOURCE=/path/to/syncdrive-server."
  exit 1
fi

chown -R "${USER_NAME}:${USER_NAME}" "${DATA_DIR}"

cat > "/etc/systemd/system/${SERVICE_NAME}.service" <<EOF
[Unit]
Description=Sync Drive Server
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=${USER_NAME}
Environment=SYNC_DRIVE_TOKEN=${TOKEN}
ExecStart=${INSTALL_DIR}/syncdrive-server -addr ${LISTEN_ADDR} -data ${DATA_DIR}
Restart=on-failure
RestartSec=5
NoNewPrivileges=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
systemctl enable --now "${SERVICE_NAME}"

echo "Sync Drive Server installed."
echo "Service: ${SERVICE_NAME}"
echo "Binary: ${INSTALL_DIR}/syncdrive-server"
echo "Data: ${DATA_DIR}"
echo "Address: ${LISTEN_ADDR}"
echo
systemctl status "${SERVICE_NAME}" --no-pager
