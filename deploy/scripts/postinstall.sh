#!/bin/sh
set -eu

if [ -f /etc/metis/metis.env ]; then
  chown root:metis /etc/metis/metis.env || true
  chmod 0640 /etc/metis/metis.env || true
fi

if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  systemctl daemon-reload || true
fi
