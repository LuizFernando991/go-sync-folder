#!/usr/bin/env bash
set -euo pipefail

systemctl --user disable --now syncdrive.service 2>/dev/null || true
rm -f "${HOME}/.config/systemd/user/syncdrive.service"
systemctl --user daemon-reload

echo "Service removed. Configuration preserved in ${HOME}/.config/syncdrive."
