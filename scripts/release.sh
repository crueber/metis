#!/usr/bin/env bash
# Builds reproducible release binaries, server/desktop tarballs, Linux packages, and dist/SHA256SUMS.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo v0.1.0-dev)}"
COMMIT="${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo unknown)}"
CLEAN_VERSION="${VERSION#v}"
LDFLAGS="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}"

echo "Building Metis release artifacts (${VERSION})..."
rm -rf dist
mkdir -p dist

if [ ! -d "cmd/metis" ]; then
  echo "ERROR: cmd/metis does not exist; cannot build release binaries." >&2
  exit 1
fi

sha256_write() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$@"
  else
    shasum -a 256 "$@"
  fi
}

sha256_verify() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum -c "$1"
  else
    shasum -a 256 -c "$1"
  fi
}

TARGETS=(
  "linux amd64"
  "linux arm64"
  "darwin amd64"
  "darwin arm64"
)

for target in "${TARGETS[@]}"; do
  read -r os arch <<< "$target"
  bin_name="metis-${os}-${arch}"
  echo "  -> building ${bin_name} (CGO_ENABLED=0)"
  GOOS="$os" GOARCH="$arch" CGO_ENABLED=0 go build -trimpath -ldflags="$LDFLAGS" -o "dist/${bin_name}" ./cmd/metis

  bundle_dir="dist/metis-server-${VERSION}-${os}-${arch}"
  mkdir -p "${bundle_dir}/deploy/systemd" "${bundle_dir}/deploy/proxy"
  cp "dist/${bin_name}" "${bundle_dir}/metis"
  chmod 0755 "${bundle_dir}/metis"
  cp compose.yaml .env.example LICENSE NOTICE README.md "${bundle_dir}/"
  cp deploy/systemd/metis.service "${bundle_dir}/deploy/systemd/"
  cp deploy/proxy/Caddyfile deploy/proxy/nginx.conf "${bundle_dir}/deploy/proxy/"

  tar -czf "dist/metis-server-${VERSION}-${os}-${arch}.tar.gz" -C dist "metis-server-${VERSION}-${os}-${arch}"
  rm -rf "${bundle_dir}"
done

if [ -d "cmd/metis-desktop" ]; then
  host_os="$(go env GOOS)"
  host_arch="$(go env GOARCH)"
  desktop_dir="dist/metis-desktop-${VERSION}-${host_os}-${host_arch}"
  mkdir -p "${desktop_dir}"
  echo "  -> building metis-desktop (${host_os}/${host_arch})"
  go build -trimpath -ldflags="$LDFLAGS" -o "${desktop_dir}/metis-desktop" ./cmd/metis-desktop
  cp LICENSE NOTICE README.md "${desktop_dir}/"
  tar -czf "dist/metis-desktop-${VERSION}-${host_os}-${host_arch}.tar.gz" -C dist "metis-desktop-${VERSION}-${host_os}-${host_arch}"
  rm -rf "${desktop_dir}"
fi

if command -v nfpm >/dev/null 2>&1; then
  for arch in amd64 arm64; do
    for pkg in deb rpm; do
      echo "  -> packaging ${pkg} (${arch}) via nfpm"
      METIS_ARCH="$arch" \
      METIS_VERSION="$CLEAN_VERSION" \
      METIS_BIN="dist/metis-linux-${arch}" \
      nfpm package -f deploy/nfpm.yaml -p "$pkg" -t "dist/"
    done
  done
else
  echo "Note: nfpm not installed; skipping .deb/.rpm generation."
fi

(
  cd dist
  shopt -s nullglob
  artifacts=(metis-* *.deb *.rpm)
  if [ "${#artifacts[@]}" -eq 0 ]; then
    echo "ERROR: no release artifacts produced in dist/" >&2
    exit 1
  fi
  sha256_write "${artifacts[@]}" > SHA256SUMS
  sha256_verify SHA256SUMS
)

echo "Release packaging complete: dist/SHA256SUMS verified."
