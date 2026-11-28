#!/usr/bin/env bash
# Builds reproducible release binaries, server/desktop tarballs, Linux packages, SBOM, optional signatures, and dist/SHA256SUMS.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo v0.1.0-dev)}"
COMMIT="${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo unknown)}"
CLEAN_VERSION="${VERSION#v}"
LDFLAGS="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}"
REQUIRE_NFPM="${REQUIRE_NFPM:-0}"
COSIGN_SIGN="${COSIGN_SIGN:-0}"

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
  "windows amd64"
)

for target in "${TARGETS[@]}"; do
  read -r os arch <<< "$target"
  ext=""
  if [ "$os" = "windows" ]; then
    ext=".exe"
  fi
  bin_name="metis-${os}-${arch}${ext}"
  echo "  -> building ${bin_name} (CGO_ENABLED=0)"
  GOOS="$os" GOARCH="$arch" CGO_ENABLED=0 go build -trimpath -ldflags="$LDFLAGS" -o "dist/${bin_name}" ./cmd/metis

  bundle_dir="dist/metis-server-${VERSION}-${os}-${arch}"
  mkdir -p "${bundle_dir}/deploy/systemd" "${bundle_dir}/deploy/proxy"
  cp "dist/${bin_name}" "${bundle_dir}/metis${ext}"
  chmod 0755 "${bundle_dir}/metis${ext}"
  cp compose.yaml .env.example LICENSE NOTICE README.md "${bundle_dir}/"
  cp deploy/systemd/metis.service "${bundle_dir}/deploy/systemd/"
  cp deploy/proxy/Caddyfile deploy/proxy/nginx.conf "${bundle_dir}/deploy/proxy/"

  tar -czf "dist/metis-server-${VERSION}-${os}-${arch}.tar.gz" -C dist "metis-server-${VERSION}-${os}-${arch}"
  rm -rf "${bundle_dir}"
done

if [ -d "cmd/metis-desktop" ] && [ "${SKIP_DESKTOP:-0}" != "1" ]; then
  host_os="$(go env GOOS)"
  host_arch="$(go env GOARCH)"
  ext=""
  if [ "$host_os" = "windows" ]; then
    ext=".exe"
  fi
  desktop_dir="dist/metis-desktop-${VERSION}-${host_os}-${host_arch}"
  mkdir -p "${desktop_dir}"
  echo "  -> building metis-desktop (${host_os}/${host_arch})"
  go build -trimpath -ldflags="$LDFLAGS" -o "${desktop_dir}/metis-desktop${ext}" ./cmd/metis-desktop
  if [ "$host_os" = "darwin" ]; then
    app_bundle="${desktop_dir}/Metis.app"
    mkdir -p "${app_bundle}/Contents/MacOS" "${app_bundle}/Contents/Resources"
    cp "${desktop_dir}/metis-desktop" "${app_bundle}/Contents/MacOS/metis-desktop"
    chmod 0755 "${app_bundle}/Contents/MacOS/metis-desktop"
    cp build/darwin/icon.icns "${app_bundle}/Contents/Resources/icon.icns"
    sed "s/__VERSION__/${CLEAN_VERSION}/g" build/darwin/Info.plist > "${app_bundle}/Contents/Info.plist"
  elif [ "$host_os" = "linux" ]; then
    mkdir -p "${desktop_dir}/share/applications" "${desktop_dir}/share/icons/hicolor/scalable/apps"
    cp build/linux/metis-desktop.desktop "${desktop_dir}/share/applications/metis-desktop.desktop"
    cp build/linux/icons/scalable/metis.svg "${desktop_dir}/share/icons/hicolor/scalable/apps/metis.svg"
    for sz in 16 32 48 128 256 512; do
      mkdir -p "${desktop_dir}/share/icons/hicolor/${sz}x${sz}/apps"
      cp "build/linux/icons/${sz}x${sz}/metis.png" "${desktop_dir}/share/icons/hicolor/${sz}x${sz}/apps/metis.png"
    done
  fi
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
elif [ "$REQUIRE_NFPM" = "1" ]; then
  echo "ERROR: nfpm is required for release packaging (REQUIRE_NFPM=1) but was not found in PATH." >&2
  exit 1
else
  echo "Note: nfpm not installed; skipping .deb/.rpm generation."
fi

# Generate CycloneDX SBOM (prefer syft, fallback to deterministic Go module inventory SBOM).
sbom_path="dist/metis-${VERSION}.sbom.json"
if command -v syft >/dev/null 2>&1; then
  echo "  -> generating CycloneDX SBOM via syft (${sbom_path})"
  syft dir:. -o cyclonedx-json="${sbom_path}"
else
  echo "  -> generating Go module CycloneDX SBOM (${sbom_path})"
  python3 - "$VERSION" "$sbom_path" <<'PY'
import json, subprocess, sys
version, out_path = sys.argv[1], sys.argv[2]
raw = subprocess.check_output(["go", "list", "-m", "-json", "all"], text=True)
dec = json.JSONDecoder()
idx, comps = 0, []
while idx < len(raw):
    while idx < len(raw) and raw[idx].isspace():
        idx += 1
    if idx >= len(raw):
        break
    obj, idx = dec.raw_decode(raw, idx)
    if obj.get("Main"):
        continue
    comps.append({
        "type": "library",
        "name": obj.get("Path", ""),
        "version": obj.get("Version", ""),
        "purl": f"pkg:golang/{obj.get('Path', '')}@{obj.get('Version', '')}",
    })
sbom = {
    "bomFormat": "CycloneDX",
    "specVersion": "1.5",
    "version": 1,
    "metadata": {
        "component": {"type": "application", "name": "metis", "version": version}
    },
    "components": comps,
}
with open(out_path, "w", encoding="utf-8") as fh:
    json.dump(sbom, fh, indent=2)
    fh.write("\n")
PY
fi

(
  cd dist
  shopt -s nullglob
  artifacts=(metis-* *.deb *.rpm *.sbom.json)
  if [ "${#artifacts[@]}" -eq 0 ]; then
    echo "ERROR: no release artifacts produced in dist/" >&2
    exit 1
  fi
  sha256_write "${artifacts[@]}" > SHA256SUMS
  sha256_verify SHA256SUMS
)

if [ "$COSIGN_SIGN" = "1" ] || [ -n "${COSIGN_KEY:-}" ]; then
  if ! command -v cosign >/dev/null 2>&1; then
    echo "ERROR: cosign signing requested but cosign is not installed." >&2
    exit 1
  fi
  echo "  -> signing dist/SHA256SUMS with cosign"
  if [ -n "${COSIGN_KEY:-}" ]; then
    cosign sign-blob --yes --key "$COSIGN_KEY" --output-signature dist/SHA256SUMS.sig dist/SHA256SUMS
  else
    cosign sign-blob --yes --bundle dist/SHA256SUMS.bundle dist/SHA256SUMS
  fi
fi

echo "Release packaging complete: dist/SHA256SUMS verified."
