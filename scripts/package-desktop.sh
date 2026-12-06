#!/usr/bin/env bash
# Builds and packages the Metis desktop application for the current host OS
# with platform-native icons, metadata, and desktop integration files.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo v0.1.0-dev)}"
COMMIT="${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo unknown)}"
CLEAN_VERSION="${VERSION#v}"
LDFLAGS="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}"
if [ -n "${RELEASE_SIGNING_PUBKEY:-}" ]; then
  LDFLAGS="${LDFLAGS} -X git.packden.us/crueber/metis/internal/updater.DefaultReleasePubKey=${RELEASE_SIGNING_PUBKEY}"
fi

host_os="$(go env GOOS)"
host_arch="$(go env GOARCH)"
ext=""
build_args=()
if [ "$host_os" = "windows" ]; then
  ext=".exe"
  LDFLAGS="${LDFLAGS} -H=windowsgui"
elif [ "$host_os" = "linux" ]; then
  case "${GOFLAGS:-}" in
    *gtk3*) ;;
    *) build_args+=(-tags=gtk3) ;;
  esac
fi

mkdir -p dist
desktop_dir="dist/metis-desktop-${VERSION}-${host_os}-${host_arch}"
rm -rf "${desktop_dir}"
mkdir -p "${desktop_dir}"

echo "  -> building metis-desktop (${host_os}/${host_arch})"
go build -trimpath ${build_args[@]+"${build_args[@]}"} -ldflags="$LDFLAGS" -o "${desktop_dir}/metis-desktop${ext}" ./cmd/metis-desktop

if [ "$host_os" = "darwin" ]; then
  app_bundle="${desktop_dir}/Metis.app"
  mkdir -p "${app_bundle}/Contents/MacOS" "${app_bundle}/Contents/Resources"
  cp "${desktop_dir}/metis-desktop" "${app_bundle}/Contents/MacOS/metis-desktop"
  chmod 0755 "${app_bundle}/Contents/MacOS/metis-desktop"
  cp build/darwin/icon.icns "${app_bundle}/Contents/Resources/icon.icns"
  sed "s/__VERSION__/${CLEAN_VERSION}/g" build/darwin/Info.plist > "${app_bundle}/Contents/Info.plist"
  touch "${app_bundle}"
elif [ "$host_os" = "linux" ]; then
  mkdir -p "${desktop_dir}/share/applications" "${desktop_dir}/share/icons/hicolor/scalable/apps"
  cp build/linux/metis-desktop.desktop "${desktop_dir}/share/applications/metis-desktop.desktop"
  cp build/linux/icons/scalable/metis.svg "${desktop_dir}/share/icons/hicolor/scalable/apps/metis.svg"
  for sz in 16 32 48 128 256 512; do
    mkdir -p "${desktop_dir}/share/icons/hicolor/${sz}x${sz}/apps"
    cp "build/linux/icons/${sz}x${sz}/metis.png" "${desktop_dir}/share/icons/hicolor/${sz}x${sz}/apps/metis.png"
  done
elif [ "$host_os" = "windows" ]; then
  cp build/windows/icon.ico "${desktop_dir}/icon.ico"
fi

cp LICENSE NOTICE README.md "${desktop_dir}/"
archive="dist/metis-desktop-${VERSION}-${host_os}-${host_arch}.tar.gz"
tar -czf "${archive}" -C dist "metis-desktop-${VERSION}-${host_os}-${host_arch}"
rm -rf "${desktop_dir}"
echo "  -> packaged ${archive}"
