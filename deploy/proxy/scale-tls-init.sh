#!/bin/sh
set -eu

CERT="${METIS_TLS_CERT:-/etc/nginx/ssl/metis.crt}"
KEY="${METIS_TLS_KEY:-/etc/nginx/ssl/metis.key}"
HOST="${METIS_SERVER_NAME:-localhost}"

if [ -s "$CERT" ] && [ -s "$KEY" ]; then
    exit 0
fi

mkdir -p "$(dirname "$CERT")" "$(dirname "$KEY")"

if ! command -v openssl >/dev/null 2>&1; then
    apk add --no-cache openssl >/dev/null 2>&1 || {
        echo "metis-proxy: $CERT or $KEY missing and openssl could not be installed; mount TLS cert/key files" >&2
        exit 1
    }
fi

echo "metis-proxy: generating self-signed dev TLS certificate for ${HOST}" >&2
openssl req -x509 -nodes -newkey rsa:2048 -days 365 \
    -subj "/CN=${HOST}" \
    -addext "subjectAltName=DNS:${HOST},DNS:localhost,IP:127.0.0.1" \
    -keyout "$KEY" -out "$CERT" >/dev/null 2>&1
chmod 600 "$KEY"
chmod 644 "$CERT"
