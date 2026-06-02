#!/usr/bin/env bash
set -euo pipefail

SERVICE_NAME="${SERVICE_NAME:-syncdrive-server}"
INSTALL_DIR="${INSTALL_DIR:-/opt/syncdrive}"
DATA_DIR="${DATA_DIR:-/var/lib/syncdrive}"
USER_NAME="${USER_NAME:-syncdrive}"
DELETE_DATA="${DELETE_DATA:-false}"

if [[ "$(id -u)" -ne 0 ]]; then
  echo "Run as root: sudo $0"
  exit 1
fi

systemctl disable --now "${SERVICE_NAME}" 2>/dev/null || true
rm -f "/etc/systemd/system/${SERVICE_NAME}.service"
systemctl daemon-reload
rm -f "${INSTALL_DIR}/syncdrive-server"
rmdir "${INSTALL_DIR}" 2>/dev/null || true

if [[ "${DELETE_DATA}" == "true" ]]; then
  rm -rf "${DATA_DIR}"
  userdel "${USER_NAME}" 2>/dev/null || true
else
  echo "Data preserved in ${DATA_DIR}."
  echo "To delete the data too:"
  echo "  sudo DELETE_DATA=true $0"
fi

echo "Sync Drive Server removed."
