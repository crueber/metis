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
  xattr -cr "${app_bundle}"
  codesign --force --deep --sign - "${app_bundle}"
  codesign --verify --deep --strict --verbose=2 "${app_bundle}"
elif [ "$host_os" = "linux" ]; then
  cp scripts/install-desktop.sh "${desktop_dir}/install-desktop.sh"
  chmod 0755 "${desktop_dir}/install-desktop.sh"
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
COPYFILE_DISABLE=1 tar -czf "${archive}" -C dist "metis-desktop-${VERSION}-${host_os}-${host_arch}"

if [ "$host_os" = "linux" ]; then
  if command -v nfpm >/dev/null 2>&1; then
    for pkg in archlinux deb rpm; do
      echo "  -> packaging desktop ${pkg} (${host_arch}) via nfpm"
      nfpm_cfg="$(mktemp -t metis-desktop-nfpm-XXXXXX.yaml)"
      sed \
        -e "s|\${METIS_ARCH}|${host_arch}|g" \
        -e "s|\${METIS_VERSION}|${CLEAN_VERSION}|g" \
        -e "s|\${METIS_DESKTOP_BIN}|${desktop_dir}/metis-desktop|g" \
        deploy/nfpm-desktop.yaml > "$nfpm_cfg"
      nfpm package -f "$nfpm_cfg" -p "$pkg" -t "dist/"
      rm -f "$nfpm_cfg"
    done
  elif [ "${REQUIRE_NFPM:-0}" = "1" ]; then
    rm -rf "${desktop_dir}"
    echo "ERROR: nfpm is required for Linux desktop packaging (REQUIRE_NFPM=1) but was not found in PATH." >&2
    exit 1
  else
    echo "Note: nfpm not installed; skipping Linux desktop .pkg.tar.zst/.deb/.rpm generation."
  fi
fi

if [ "$host_os" = "darwin" ]; then
  dmg_stage="dist/metis-desktop-${VERSION}-${host_os}-${host_arch}-dmg"
  dmg_path="dist/metis-desktop-${VERSION}-${host_os}-${host_arch}.dmg"
  rm -rf "${dmg_stage}" "${dmg_path}"
  mkdir -p "${dmg_stage}"
  cp -R "${app_bundle}" "${dmg_stage}/Metis.app"
  xattr -cr "${dmg_stage}/Metis.app"
  codesign --verify --deep --strict "${dmg_stage}/Metis.app"
  ln -s /Applications "${dmg_stage}/Applications"

  dmg_attempt=1
  dmg_created=0
  while [ "$dmg_attempt" -le 3 ]; do
    if hdiutil create -volname "Metis ${CLEAN_VERSION}" -srcfolder "${dmg_stage}" -ov -format UDZO "${dmg_path}"; then
      dmg_created=1
      break
    fi
    if [ "$dmg_attempt" -lt 3 ]; then
      echo "  -> hdiutil create attempt ${dmg_attempt} failed, retrying in 3s..." >&2
      sleep 3
    fi
    dmg_attempt=$((dmg_attempt + 1))
  done
  if [ "$dmg_created" -ne 1 ]; then
    rm -rf "${dmg_stage}"
    echo "ERROR: failed to create ${dmg_path} after 3 attempts" >&2
    exit 1
  fi
  hdiutil verify "${dmg_path}"
  rm -rf "${dmg_stage}"
  echo "  -> packaged ${dmg_path}"
fi

rm -rf "${desktop_dir}"
echo "  -> packaged ${archive}"
