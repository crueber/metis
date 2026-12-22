#!/usr/bin/env bash
# Builds reproducible release binaries, server/desktop tarballs, Linux packages, SBOM, and
# dist/SHA256SUMS, plus an optional ed25519 signature (dist/SHA256SUMS.sig) when
# RELEASE_SIGNING_KEY is set. Without that key the release is published UNSIGNED with a warning.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo v0.1.0-dev)}"
COMMIT="${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo unknown)}"
CLEAN_VERSION="${VERSION#v}"
LDFLAGS="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}"
if [ -n "${RELEASE_SIGNING_PUBKEY:-}" ]; then
  LDFLAGS="${LDFLAGS} -X git.packden.us/crueber/metis/internal/updater.DefaultReleasePubKey=${RELEASE_SIGNING_PUBKEY}"
fi
REQUIRE_NFPM="${REQUIRE_NFPM:-0}"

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
  VERSION="$VERSION" COMMIT="$COMMIT" RELEASE_SIGNING_PUBKEY="${RELEASE_SIGNING_PUBKEY:-}" bash scripts/package-desktop.sh
fi

if command -v nfpm >/dev/null 2>&1; then
  for arch in amd64 arm64; do
    for pkg in deb rpm; do
      echo "  -> packaging ${pkg} (${arch}) via nfpm"
      nfpm_cfg="$(mktemp -t metis-nfpm-XXXXXX.yaml)"
      python3 - "$arch" "$CLEAN_VERSION" "dist/metis-linux-${arch}" "$nfpm_cfg" <<'PY'
import pathlib, sys
arch, ver, bin_path, out_path = sys.argv[1:5]
text = pathlib.Path("deploy/nfpm.yaml").read_text(encoding="utf-8")
text = text.replace("${METIS_ARCH}", arch).replace("${METIS_VERSION}", ver).replace("${METIS_BIN}", bin_path)
pathlib.Path(out_path).write_text(text, encoding="utf-8")
PY
      nfpm package -f "$nfpm_cfg" -p "$pkg" -t "dist/"
      rm -f "$nfpm_cfg"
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
  raw_artifacts=(metis-* *.dmg *.deb *.rpm *.pkg.tar.zst *.sbom.json)
  if [ "${#raw_artifacts[@]}" -eq 0 ]; then
    echo "ERROR: no release artifacts produced in dist/" >&2
    exit 1
  fi
  artifacts=()
  while IFS= read -r item; do
    [ -n "$item" ] && artifacts+=("$item")
  done < <(printf '%s\n' "${raw_artifacts[@]}" | LC_ALL=C sort -u)
  sha256_write "${artifacts[@]}" > SHA256SUMS
  sha256_verify SHA256SUMS
)

if [ -n "${RELEASE_SIGNING_KEY:-}" ]; then
  echo "  -> signing dist/SHA256SUMS with ed25519 (RELEASE_SIGNING_KEY)"
  go run ./scripts/sign_release.go -sign dist/SHA256SUMS -version "$VERSION"
  go run ./scripts/sign_release.go -verify -version "$VERSION" dist/SHA256SUMS dist/SHA256SUMS.sig
else
  echo "WARNING: release is UNSIGNED (RELEASE_SIGNING_KEY is not set)" >&2
fi

if [ -f dist/SHA256SUMS.sig ]; then
  echo "Release packaging complete: dist/SHA256SUMS verified and signed (dist/SHA256SUMS.sig)."
else
  echo "Release packaging complete: dist/SHA256SUMS verified (UNSIGNED)."
fi
