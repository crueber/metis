#!/bin/sh
set -eu

if ! getent group metis >/dev/null 2>&1; then
  if command -v groupadd >/dev/null 2>&1; then
    groupadd --system metis
  elif command -v addgroup >/dev/null 2>&1; then
    addgroup --system metis
  fi
fi

if ! id -u metis >/dev/null 2>&1; then
  if command -v useradd >/dev/null 2>&1; then
    useradd --system --gid metis --home-dir /srv/metis --no-create-home --shell /usr/sbin/nologin metis
  elif command -v adduser >/dev/null 2>&1; then
    adduser --system --ingroup metis --home /srv/metis --no-create-home --shell /usr/sbin/nologin metis
  fi
fi

install -d -o metis -g metis -m 0750 /srv/metis
install -d -o metis -g metis -m 0700 /srv/metis/data
install -d -o root -g metis -m 0750 /etc/metis
