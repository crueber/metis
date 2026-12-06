#!/usr/bin/env bash
# Clean-environment install & startup smoke test for Metis server binary and Linux packages.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

BIN="${METIS_BIN:-dist/metis}"
if [ ! -x "$BIN" ]; then
  echo "==> Building $BIN for install smoke test"
  CGO_ENABLED=0 go build -trimpath -o "$BIN" ./cmd/metis
fi

TMP_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/metis-install-smoke.XXXXXX")"
SERVER_PID=""
cleanup() {
  if [ -n "$SERVER_PID" ] && kill -0 "$SERVER_PID" >/dev/null 2>&1; then
    kill "$SERVER_PID" >/dev/null 2>&1 || true
    wait "$SERVER_PID" >/dev/null 2>&1 || true
  fi
  rm -rf "$TMP_ROOT"
}
trap cleanup EXIT

DATA_DIR="${TMP_ROOT}/data"
mkdir -p "$DATA_DIR"
PORT="$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')"
ADMIN_PORT="$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')"

export METIS_DATA_DIR="$DATA_DIR"
export METIS_DEV="1"
export METIS_MAILER="console"
export METIS_SECRET_KEY="0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
export METIS_ADDR="127.0.0.1:${PORT}"
export METIS_ADMIN_ADDR="127.0.0.1:${ADMIN_PORT}"

echo "==> Running clean-install migration smoke test"
"$BIN" migrate

echo "==> Starting Metis server on http://${METIS_ADDR}"
"$BIN" serve >"${TMP_ROOT}/server.log" 2>&1 &
SERVER_PID=$!

READY=0
for _ in $(seq 1 40); do
  if curl -fsS "http://${METIS_ADDR}/healthz" >/dev/null 2>&1 && \
     curl -fsS "http://${METIS_ADDR}/readyz" >/dev/null 2>&1; then
    READY=1
    break
  fi
  sleep 0.25
done
if [ "$READY" -ne 1 ]; then
  echo "ERROR: Metis server did not become healthy in time" >&2
  cat "${TMP_ROOT}/server.log" >&2 || true
  exit 1
fi

kill "$SERVER_PID" >/dev/null 2>&1 || true
wait "$SERVER_PID" >/dev/null 2>&1 || true
SERVER_PID=""

echo "==> Verifying database integrity with metis doctor --verify"
"$BIN" doctor --verify

# If Linux packages exist in dist/, inspect their contents & maintainer scripts.
shopt -s nullglob
for deb in dist/*.deb; do
  if command -v dpkg-deb >/dev/null 2>&1; then
    echo "==> Verifying Debian package structure: ${deb}"
    deb_listing="$(dpkg-deb -c "$deb")"
    grep -qE '(^|[[:space:]])\.?/usr/local/bin/metis$' <<< "$deb_listing"
    grep -qE '(^|[[:space:]])\.?/etc/systemd/system/metis\.service$' <<< "$deb_listing"
  fi
done
for rpm in dist/*.rpm; do
  if command -v rpm >/dev/null 2>&1; then
    echo "==> Verifying RPM package structure: ${rpm}"
    rpm_listing="$(rpm -qlp "$rpm")"
    grep -qx "/usr/local/bin/metis" <<< "$rpm_listing"
    grep -qx "/etc/systemd/system/metis.service" <<< "$rpm_listing"
  fi
done

echo "install-smoke: ok"
