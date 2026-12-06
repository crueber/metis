#!/usr/bin/env bash
# Generates the optimized WebP screenshots used by the GitHub Pages site.
#
# Source of truth for product screenshots stays in docs/screenshots/ (canonical
# README assets). Marketing-only captures live in site/assets/shots/raw/.
# Output is committed so Pages can deploy site/ without running this script.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

if ! command -v cwebp >/dev/null 2>&1; then
  echo "ERROR: cwebp is required (brew install webp)" >&2
  exit 1
fi

OUT="site/assets/shots"
mkdir -p "$OUT"

# name|source|title
SHOTS=(
  "hero-dark|docs/screenshots/hero-dark.png|Block editor in dark theme"
  "hero-light|docs/screenshots/hero-light.png|Block editor in light theme"
  "collection-dark|docs/screenshots/collection-dark.png|Collection board view"
  "collection-light|docs/screenshots/collection-light.png|Collection table view"
  "diagram-dark|docs/screenshots/diagram-dark.png|Interactive diagram editor"
  "comments-dark|docs/screenshots/comments-dark.png|Block-anchored comments"
  "workspace-switcher-dark|docs/screenshots/workspace-switcher-dark.png|Workspace switcher"
)

# Optional marketing captures. These are skipped when not present so the
# script still works from a clean checkout of docs/screenshots only.
OPTIONAL=(
  "collection-board-dark|Collection board view"
  "whiteboard-dark|Workshop whiteboard"
  "home-dark|Workspace home"
  "search-dark|Quick Find"
  "mcp-settings-dark|Hosted MCP settings"
  "share-dark|Share dialog"
  "inbox-dark|Inbox"
  "editor-light|Editor in light theme"
)

render() {
  local src="$1"
  local name="$2"
  [ -f "$src" ] || return 0
  cwebp -quiet -q 80 -resize 1920 0 "$src" -o "$OUT/${name}-1920.webp"
  cwebp -quiet -q 78 -resize 1280 0 "$src" -o "$OUT/${name}-1280.webp"
  printf '  %-28s %s\n' "$name" "$(du -h "$OUT/${name}-1920.webp" | cut -f1)"
}

echo "Building site screenshots:"
for entry in "${SHOTS[@]}"; do
  IFS='|' read -r name src _ <<<"$entry"
  render "$src" "$name"
done

for entry in "${OPTIONAL[@]}"; do
  IFS='|' read -r name _ <<<"$entry"
  render "site/assets/shots/raw/${name}.png" "$name"
done

# Prefer a named, marketing-clean re-capture when one exists.
for name in collection-light collection-dark; do
  if [ -f "site/assets/shots/raw/${name}.png" ]; then
    render "site/assets/shots/raw/${name}.png" "$name"
  fi
done

# Wide feature crops for the bento cards (roughly 2.33:1, sourced from the
# same 2560x1600 captures). Coordinates are intentionally explicit.
crop() {
  local name="$1" src="$2" x="$3" y="$4" w="$5" h="$6"
  [ -f "$src" ] || return 0
  cwebp -quiet -q 82 -crop "$x" "$y" "$w" "$h" -resize 1600 0 "$src" -o "$OUT/${name}.webp"
  printf '  %-28s %s\n' "$name" "$(du -h "$OUT/${name}.webp" | cut -f1)"
}

echo "Building feature crops:"
crop "detail-diagram" "docs/screenshots/diagram-dark.png" 360 260 1840 790
crop "detail-comments" "docs/screenshots/comments-dark.png" 620 0 1940 832
crop "detail-search" "site/assets/shots/raw/search-dark.png" 260 40 2260 970
crop "detail-whiteboard" "site/assets/shots/raw/whiteboard-dark.png" 800 520 1600 710

echo "Done. Output: $OUT"
