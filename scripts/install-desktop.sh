#!/bin/sh
# Install, update, or uninstall Metis Desktop in a user-local XDG prefix (~/.local)
# so desktop launchers such as Omarchy Walker, GNOME, and KDE pick it up automatically.
set -eu

REPO="crueber/metis"
PREFIX="${HOME}/.local"
VERSION=""
FROM_ARCHIVE=""
FROM_DIR=""
WITH_CLI=0
UNINSTALL=0

usage() {
  cat <<'EOF'
Usage: install-desktop.sh [OPTIONS]

Install, update, or uninstall Metis Desktop under a user-local prefix (~/.local).

Options:
  --version <tag>       Release tag to download (e.g. v0.3.0; defaults to latest)
  --from-archive <path> Install from a local metis-desktop-*.tar.gz archive
  --from-dir <path>     Install from an extracted desktop bundle directory
  --prefix <dir>        Target prefix (default: ~/.local)
  --with-cli            Also install the metis CLI binary when downloading a release
  --uninstall           Remove Metis Desktop binaries, .desktop entry, and icons
  -h, --help            Show this help message
EOF
}

say() {
  printf '%s\n' "$*"
}

err() {
  printf 'ERROR: %s\n' "$*" >&2
  exit 1
}

need_cmd() {
  command -v "$1" >/dev/null 2>&1 || err "Required command '$1' was not found in PATH."
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --version)
      [ "$#" -ge 2 ] || err "--version requires an argument"
      VERSION="$2"
      shift 2
      ;;
    --from-archive)
      [ "$#" -ge 2 ] || err "--from-archive requires a path"
      FROM_ARCHIVE="$2"
      shift 2
      ;;
    --from-dir)
      [ "$#" -ge 2 ] || err "--from-dir requires a path"
      FROM_DIR="$2"
      shift 2
      ;;
    --prefix)
      [ "$#" -ge 2 ] || err "--prefix requires a directory path"
      PREFIX="$2"
      shift 2
      ;;
    --with-cli)
      WITH_CLI=1
      shift
      ;;
    --uninstall)
      UNINSTALL=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      err "Unknown option: $1 (run with --help for usage)"
      ;;
  esac
done

[ -n "$PREFIX" ] || err "--prefix must not be empty"
BIN_DIR="${PREFIX}/bin"
SHARE_DIR="${PREFIX}/share"
DESKTOP_FILE="${SHARE_DIR}/applications/metis-desktop.desktop"
ICON_ROOT="${SHARE_DIR}/icons/hicolor"

refresh_desktop_caches() {
  if command -v update-desktop-database >/dev/null 2>&1; then
    update-desktop-database "${SHARE_DIR}/applications" >/dev/null 2>&1 || true
  fi
  if command -v gtk-update-icon-cache >/dev/null 2>&1; then
    gtk-update-icon-cache -f -t "${ICON_ROOT}" >/dev/null 2>&1 || true
  fi
}

if [ "$UNINSTALL" -eq 1 ]; then
  rm -f "${BIN_DIR}/metis-desktop" "${DESKTOP_FILE}" "${ICON_ROOT}/scalable/apps/metis.svg"
  for sz in 16 32 48 128 256 512; do
    rm -f "${ICON_ROOT}/${sz}x${sz}/apps/metis.png"
  done
  refresh_desktop_caches
  say "Removed Metis Desktop from ${PREFIX}."
  say "User data in ${METIS_DATA_DIR:-${HOME}/.config/Metis} was preserved."
  exit 0
fi

detect_linux_arch() {
  os_name="$(uname -s)"
  [ "$os_name" = "Linux" ] || err "This installer targets Linux desktop systems (detected: ${os_name})."
  raw_arch="$(uname -m)"
  case "$raw_arch" in
    x86_64|amd64)
      printf 'amd64\n'
      ;;
    *)
      err "Unsupported CPU architecture '${raw_arch}'. Prebuilt Linux desktop bundles currently target amd64/x86_64."
      ;;
  esac
}

sha256_file() {
  file_path="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$file_path" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$file_path" | awk '{print $1}'
  else
    err "Neither sha256sum nor shasum is available to verify download checksums."
  fi
}

verify_checksum() {
  sums_file="$1"
  artifact_name="$2"
  artifact_path="$3"
  expected="$(awk -v target="$artifact_name" '$2 == target || $2 == ("*" target) { print $1; exit }' "$sums_file")"
  [ -n "$expected" ] || err "SHA256SUMS does not contain an entry for ${artifact_name}."
  actual="$(sha256_file "$artifact_path")"
  [ "$actual" = "$expected" ] || err "Checksum mismatch for ${artifact_name} (expected ${expected}, got ${actual})."
}

resolve_latest_tag() {
  need_cmd curl
  latest_url="https://github.com/${REPO}/releases/latest"
  final_url="$(curl -fsSL -o /dev/null -w '%{url_effective}' "$latest_url")" || err "Failed to query ${latest_url}"
  tag="${final_url##*/}"
  case "$tag" in
    v[0-9]*)
      printf '%s\n' "$tag"
      ;;
    *)
      err "Could not determine latest release tag from redirect URL: ${final_url}"
      ;;
  esac
}

atomic_install_bin() {
  src="$1"
  dst="$2"
  tmp="${dst}.tmp.$$"
  cp "$src" "$tmp"
  chmod 0755 "$tmp"
  mv -f "$tmp" "$dst"
}

TMP_DIR=""
cleanup() {
  if [ -n "$TMP_DIR" ] && [ -d "$TMP_DIR" ]; then
    rm -rf "$TMP_DIR"
  fi
}
trap cleanup EXIT

BUNDLE_DIR=""
CLI_BIN_SRC=""

if [ -n "$FROM_DIR" ]; then
  [ -d "$FROM_DIR" ] || err "--from-dir path does not exist: ${FROM_DIR}"
  BUNDLE_DIR="$FROM_DIR"
elif [ -n "$FROM_ARCHIVE" ]; then
  [ -f "$FROM_ARCHIVE" ] || err "--from-archive file does not exist: ${FROM_ARCHIVE}"
  need_cmd tar
  TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/metis-desktop-install.XXXXXX")"
  tar -xzf "$FROM_ARCHIVE" -C "$TMP_DIR"
  BUNDLE_DIR="$(find "$TMP_DIR" -mindepth 1 -maxdepth 2 -type f -name 'metis-desktop' -exec dirname {} \; | head -n 1)"
  [ -n "$BUNDLE_DIR" ] || err "Archive ${FROM_ARCHIVE} does not contain a metis-desktop binary."
else
  # Auto-local mode when executed inside an extracted release bundle.
  SCRIPT_DIR=""
  if [ -n "${0:-}" ] && [ "$0" != "sh" ] && [ -e "$0" ]; then
    SCRIPT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" 2>/dev/null && pwd || true)"
  fi
  if [ -z "$VERSION" ] && [ -n "$SCRIPT_DIR" ] && \
     [ -f "${SCRIPT_DIR}/metis-desktop" ] && \
     [ -f "${SCRIPT_DIR}/share/applications/metis-desktop.desktop" ]; then
    BUNDLE_DIR="$SCRIPT_DIR"
  else
    ARCH="$(detect_linux_arch)"
    need_cmd curl
    need_cmd tar
    if [ -z "$VERSION" ]; then
      say "Resolving latest Metis release tag..."
      VERSION="$(resolve_latest_tag)"
    fi
    TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/metis-desktop-install.XXXXXX")"
    ARCHIVE_NAME="metis-desktop-${VERSION}-linux-${ARCH}.tar.gz"
    BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"
    say "Downloading ${ARCHIVE_NAME} and SHA256SUMS (${VERSION})..."
    curl -fsSL -o "${TMP_DIR}/SHA256SUMS" "${BASE_URL}/SHA256SUMS" || err "Failed to download SHA256SUMS for ${VERSION}."
    curl -fsSL -o "${TMP_DIR}/${ARCHIVE_NAME}" "${BASE_URL}/${ARCHIVE_NAME}" || err "Failed to download ${ARCHIVE_NAME}."
    verify_checksum "${TMP_DIR}/SHA256SUMS" "${ARCHIVE_NAME}" "${TMP_DIR}/${ARCHIVE_NAME}"

    if [ "$WITH_CLI" -eq 1 ]; then
      CLI_NAME="metis-linux-${ARCH}"
      say "Downloading ${CLI_NAME}..."
      curl -fsSL -o "${TMP_DIR}/${CLI_NAME}" "${BASE_URL}/${CLI_NAME}" || err "Failed to download ${CLI_NAME}."
      verify_checksum "${TMP_DIR}/SHA256SUMS" "${CLI_NAME}" "${TMP_DIR}/${CLI_NAME}"
      CLI_BIN_SRC="${TMP_DIR}/${CLI_NAME}"
    fi

    tar -xzf "${TMP_DIR}/${ARCHIVE_NAME}" -C "$TMP_DIR"
    BUNDLE_DIR="${TMP_DIR}/metis-desktop-${VERSION}-linux-${ARCH}"
    [ -d "$BUNDLE_DIR" ] || BUNDLE_DIR="$(find "$TMP_DIR" -mindepth 1 -maxdepth 2 -type f -name 'metis-desktop' -exec dirname {} \; | head -n 1)"
    [ -n "$BUNDLE_DIR" ] || err "Extracted archive did not contain metis-desktop."
  fi
fi

[ -f "${BUNDLE_DIR}/metis-desktop" ] || err "Missing metis-desktop binary in ${BUNDLE_DIR}."
[ -f "${BUNDLE_DIR}/share/applications/metis-desktop.desktop" ] || err "Missing share/applications/metis-desktop.desktop in ${BUNDLE_DIR}."

mkdir -p "${BIN_DIR}" "${SHARE_DIR}/applications" "${ICON_ROOT}/scalable/apps"
for sz in 16 32 48 128 256 512; do
  mkdir -p "${ICON_ROOT}/${sz}x${sz}/apps"
done

atomic_install_bin "${BUNDLE_DIR}/metis-desktop" "${BIN_DIR}/metis-desktop"
if [ -n "$CLI_BIN_SRC" ]; then
  atomic_install_bin "${CLI_BIN_SRC}" "${BIN_DIR}/metis"
fi

if [ -f "${BUNDLE_DIR}/share/icons/hicolor/scalable/apps/metis.svg" ]; then
  cp "${BUNDLE_DIR}/share/icons/hicolor/scalable/apps/metis.svg" "${ICON_ROOT}/scalable/apps/metis.svg"
  chmod 0644 "${ICON_ROOT}/scalable/apps/metis.svg"
fi
for sz in 16 32 48 128 256 512; do
  icon_src="${BUNDLE_DIR}/share/icons/hicolor/${sz}x${sz}/apps/metis.png"
  if [ -f "$icon_src" ]; then
    cp "$icon_src" "${ICON_ROOT}/${sz}x${sz}/apps/metis.png"
    chmod 0644 "${ICON_ROOT}/${sz}x${sz}/apps/metis.png"
  fi
done

# Rewrite Exec= to the absolute installed binary path so Hyprland/Walker launches cleanly
# even when ~/.local/bin is absent from the GUI session PATH.
awk -v exec_bin="${BIN_DIR}/metis-desktop" '
  substr($0, 1, 5) == "Exec=" { print "Exec=" exec_bin; next }
  { print }
' "${BUNDLE_DIR}/share/applications/metis-desktop.desktop" > "${DESKTOP_FILE}.tmp.$$"
chmod 0644 "${DESKTOP_FILE}.tmp.$$"
mv -f "${DESKTOP_FILE}.tmp.$$" "${DESKTOP_FILE}"

refresh_desktop_caches

say "Installed Metis Desktop to ${BIN_DIR}/metis-desktop"
say "Registered launcher entry at ${DESKTOP_FILE}"
if [ -n "$CLI_BIN_SRC" ]; then
  say "Installed Metis CLI to ${BIN_DIR}/metis"
fi

# Best-effort check for GTK 3 and WebKitGTK 4.1 runtime libraries on Linux hosts.
if [ "$(uname -s)" = "Linux" ]; then
  missing_rt=0
  if command -v ldd >/dev/null 2>&1; then
    if ldd "${BIN_DIR}/metis-desktop" 2>/dev/null | grep -q 'not found'; then
      missing_rt=1
    fi
  elif command -v ldconfig >/dev/null 2>&1; then
    ld_list="$(ldconfig -p 2>/dev/null || true)"
    case "$ld_list" in
      *libwebkit2gtk-4.1.so*|*libgtk-3.so*) ;;
      *) missing_rt=1 ;;
    esac
  fi

  if [ "$missing_rt" -eq 1 ]; then
    say ""
    say "NOTE: Missing GTK 3 / WebKitGTK 4.1 runtime libraries detected. Install them with:"
    say "  - Omarchy / Arch Linux: sudo pacman -S --needed gtk3 webkit2gtk-4.1"
    say "  - Debian / Ubuntu:      sudo apt install libgtk-3-0 libwebkit2gtk-4.1-0"
    say "  - Fedora / RHEL:        sudo dnf install gtk3 webkit2gtk4.1"
  fi
fi

case ":${PATH}:" in
  *":${BIN_DIR}:"*) ;;
  *)
    say ""
    say "NOTE: ${BIN_DIR} is not in your current shell PATH."
    say "Walker and GUI app pickers will still launch Metis via ${DESKTOP_FILE}."
    ;;
esac
