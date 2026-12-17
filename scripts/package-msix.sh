#!/usr/bin/env bash
# Builds and packages the Metis desktop application and metis CLI as a multi-arch
# Windows Store MSIX bundle (.msixbundle for x64 and arm64) on a Windows host.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

host_os="$(go env GOOS)"
if [ "$host_os" != "windows" ]; then
  echo "ERROR: scripts/package-msix.sh requires Windows (go env GOOS=${host_os})" >&2
  exit 1
fi

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo v0.1.0-dev)}"
COMMIT="${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo unknown)}"

clean_ver="${VERSION#v}"
clean_ver="${clean_ver%%+*}"
clean_ver="${clean_ver%%-*}"
if [[ ! "$clean_ver" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "ERROR: VERSION '${VERSION}' does not yield a Major.Minor.Patch semver core (got '${clean_ver}')" >&2
  exit 1
fi
MSIX_VERSION="${clean_ver}.0"

find_windows_kits_bin() {
  local candidates=()
  local dir
  while IFS= read -r dir; do
    [ -n "$dir" ] || continue
    if [ -x "${dir}/makeappx.exe" ] && [ -x "${dir}/makepri.exe" ]; then
      candidates+=("$dir")
    fi
  done < <(compgen -G "/c/Program Files (x86)/Windows Kits/10/bin/*/x64" 2>/dev/null | sort -V || true)

  if [ "${#candidates[@]}" -gt 0 ]; then
    printf '%s\n' "${candidates[${#candidates[@]}-1]}"
    return 0
  fi

  local makeappx_cmd makepri_cmd
  makeappx_cmd="$(command -v makeappx.exe || command -v makeappx || true)"
  makepri_cmd="$(command -v makepri.exe || command -v makepri || true)"
  if [ -n "$makeappx_cmd" ] && [ -n "$makepri_cmd" ]; then
    dirname "$makeappx_cmd"
    return 0
  fi

  return 1
}

if ! kits_bin="$(find_windows_kits_bin)"; then
  echo "ERROR: Windows Kits 10 SDK tools (makeappx.exe and makepri.exe) not found" >&2
  exit 1
fi

makeappx="${kits_bin}/makeappx.exe"
makepri="${kits_bin}/makepri.exe"
if [ ! -x "$makeappx" ]; then
  makeappx="$(command -v makeappx.exe || command -v makeappx)"
fi
if [ ! -x "$makepri" ]; then
  makepri="$(command -v makepri.exe || command -v makepri)"
fi

if ! command -v cygpath >/dev/null 2>&1; then
  echo "ERROR: cygpath is required on Windows MSYS/Git Bash to invoke Windows SDK tools" >&2
  exit 1
fi

mkdir -p dist
work_dir="dist/msix-work-${VERSION}"
bundle_in_dir="${work_dir}/bundle-in"
bundle_out="dist/metis-desktop-${VERSION}-windows.msixbundle"
rm -rf "${work_dir}" "${bundle_out}"
mkdir -p "${bundle_in_dir}"
trap 'rm -rf "${work_dir}"' EXIT

for pair in "amd64:x64" "arm64:arm64"; do
  goarch="${pair%%:*}"
  msix_arch="${pair##*:}"
  stage_dir="${work_dir}/stage-${msix_arch}"
  priconfig_xml="${work_dir}/priconfig-${msix_arch}.xml"
  msix_out="${bundle_in_dir}/metis-desktop-${VERSION}-windows-${msix_arch}.msix"

  mkdir -p "${stage_dir}/Assets"

  echo "  -> building metis-desktop.exe (windows/${goarch}) for MSIX (${msix_arch})"
  GOOS=windows GOARCH="${goarch}" CGO_ENABLED=0 go build -trimpath \
    -ldflags="-s -w -H=windowsgui -X main.version=${VERSION} -X main.commit=${COMMIT} -X git.packden.us/crueber/metis/internal/updater.DefaultDistribution=msix" \
    -o "${stage_dir}/metis-desktop.exe" ./cmd/metis-desktop

  echo "  -> building metis.exe (windows/${goarch}) for MSIX (${msix_arch})"
  GOOS=windows GOARCH="${goarch}" CGO_ENABLED=0 go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X git.packden.us/crueber/metis/internal/updater.DefaultDistribution=msix" \
    -o "${stage_dir}/metis.exe" ./cmd/metis

  cp build/windows/msix/Assets/* "${stage_dir}/Assets/"
  cp LICENSE NOTICE README.md "${stage_dir}/"

  sed -e "s/__MSIX_VERSION__/${MSIX_VERSION}/g" -e "s/__MSIX_ARCH__/${msix_arch}/g" \
    build/windows/msix/AppxManifest.xml > "${stage_dir}/AppxManifest.xml"

  win_priconfig="$(cygpath -w "${priconfig_xml}")"
  win_stage="$(cygpath -w "${stage_dir}")"
  win_manifest="$(cygpath -w "${stage_dir}/AppxManifest.xml")"
  win_pri="$(cygpath -w "${stage_dir}/resources.pri")"
  win_msix="$(cygpath -w "${msix_out}")"

  MSYS_NO_PATHCONV=1 MSYS2_ARG_CONV_EXCL='*' \
    "${makepri}" createconfig /cf "${win_priconfig}" /dq en-US /o
  MSYS_NO_PATHCONV=1 MSYS2_ARG_CONV_EXCL='*' \
    "${makepri}" new /pr "${win_stage}" /cf "${win_priconfig}" /mn "${win_manifest}" /of "${win_pri}" /o
  MSYS_NO_PATHCONV=1 MSYS2_ARG_CONV_EXCL='*' \
    "${makeappx}" pack /d "${win_stage}" /p "${win_msix}" /o
done

win_bundle_in="$(cygpath -w "${bundle_in_dir}")"
win_bundle_out="$(cygpath -w "${bundle_out}")"

echo "  -> bundling ${bundle_out}"
MSYS_NO_PATHCONV=1 MSYS2_ARG_CONV_EXCL='*' \
  "${makeappx}" bundle /d "${win_bundle_in}" /p "${win_bundle_out}" /o

python3 - "${bundle_out}" "${VERSION}" <<'PY'
import sys
import zipfile

bundle_path, version = sys.argv[1], sys.argv[2]
expected_x64 = f"metis-desktop-{version}-windows-x64.msix"
expected_arm64 = f"metis-desktop-{version}-windows-arm64.msix"
expected_manifest = "AppxMetadata/AppxBundleManifest.xml"

with zipfile.ZipFile(bundle_path, "r") as zf:
    infos = {info.filename: info.file_size for info in zf.infolist()}

for required in (expected_x64, expected_arm64, expected_manifest):
    if required not in infos:
        sys.exit(f"ERROR: {bundle_path} missing required entry: {required} (found: {sorted(infos)})")
    if infos[required] <= 0:
        sys.exit(f"ERROR: {bundle_path} entry {required} is empty")

print(f"verified {bundle_path}: {expected_x64}, {expected_arm64}, {expected_manifest}")
PY

rm -rf "${work_dir}"
echo "  -> packaged ${bundle_out}"
