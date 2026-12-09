#!/usr/bin/env bash
# Prepare a release commit and annotated semver tag (default: patch) when HEAD
# is untagged, updating build/config.yml and CHANGELOG.md in place.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

dry_run=0
bump=""
for arg in "$@"; do
  case "$arg" in
    --dry-run)
      dry_run=1
      ;;
    patch|minor|major|none)
      if [ -n "$bump" ]; then
        echo "ERROR: multiple bump modes specified ($bump and $arg)" >&2
        exit 2
      fi
      bump="$arg"
      ;;
    -h|--help)
      echo "Usage: $0 [patch|minor|major|none] [--dry-run]"
      exit 0
      ;;
    *)
      echo "ERROR: unsupported argument '$arg' (expected patch, minor, major, none, or --dry-run)" >&2
      exit 2
      ;;
  esac
done

bump="${bump:-patch}"
if [ "$bump" = "none" ]; then
  echo "Release bump skipped (bump=none)."
  exit 0
fi

existing="$(git tag --points-at HEAD 'v[0-9]*.[0-9]*.[0-9]*' | head -n 1 || true)"
if [ -n "$existing" ]; then
  echo "HEAD is already tagged (${existing}); skipping auto-tag."
  exit 0
fi

latest="$(git tag -l 'v[0-9]*.[0-9]*.[0-9]*' --sort=-v:refname | head -n 1 || true)"
if [ -z "$latest" ]; then
  latest="v0.0.0"
fi

IFS=. read -r major minor patch <<< "${latest#v}"
case "$bump" in
  patch)
    patch=$((patch + 1))
    ;;
  minor)
    minor=$((minor + 1))
    patch=0
    ;;
  major)
    major=$((major + 1))
    minor=0
    patch=0
    ;;
esac

next_ver="${major}.${minor}.${patch}"
next_tag="v${next_ver}"

if git rev-parse -q --verify "refs/tags/${next_tag}" >/dev/null 2>&1; then
  echo "ERROR: tag ${next_tag} already exists" >&2
  exit 1
fi

if [ "$dry_run" -eq 1 ]; then
  echo "DRY RUN: would prepare ${next_tag} from ${latest}"
  exit 0
fi

if [ -n "$(git status --porcelain)" ]; then
  echo "ERROR: working tree has uncommitted changes; commit or stash before preparing a release" >&2
  exit 1
fi

if [ ! -f build/config.yml ]; then
  echo "ERROR: build/config.yml not found" >&2
  exit 1
fi

cfg_tmp="$(mktemp)"
awk -v ver="$next_ver" '
  BEGIN { replaced = 0 }
  /^  version:[[:space:]]*"/ && !replaced {
    printf "  version: \"%s\"\n", ver
    replaced = 1
    next
  }
  { print }
  END {
    if (!replaced) exit 2
  }
' build/config.yml > "$cfg_tmp"
mv "$cfg_tmp" build/config.yml

if [ ! -f CHANGELOG.md ]; then
  echo "ERROR: CHANGELOG.md not found" >&2
  exit 1
fi

today="$(date -u +%Y-%m-%d)"
has_unreleased="$(awk '
  /^## \[Unreleased\][[:space:]]*$/ { in_unrel = 1; next }
  in_unrel && /^## \[/ { exit }
  in_unrel && /[^[:space:]]/ { found = 1; exit }
  END { print (found ? "1" : "0") }
' CHANGELOG.md)"

block_tmp="$(mktemp)"
{
  echo ""
  echo "## [${next_ver}] - ${today}"
  if [ "$has_unreleased" != "1" ]; then
    echo "### Changed"
    range="${latest}..HEAD"
    if [ "$latest" = "v0.0.0" ] && ! git rev-parse -q --verify "refs/tags/v0.0.0" >/dev/null 2>&1; then
      range="HEAD"
    fi
    commits="$(git log "$range" --no-merges --pretty=format:'- %s' | grep -v '^- chore(release): ' || true)"
    if [ -z "$commits" ]; then
      commits="$(git log "$range" --pretty=format:'- %s' | grep -v '^- chore(release): ' || true)"
    fi
    if [ -n "$commits" ]; then
      printf '%s\n' "$commits"
    else
      echo "- Maintenance and release updates."
    fi
  fi
} > "$block_tmp"

cl_tmp="$(mktemp)"
awk -v bf="$block_tmp" '
  BEGIN { inserted = 0 }
  /^## \[Unreleased\][[:space:]]*$/ && !inserted {
    print
    while ((getline line < bf) > 0) print line
    close(bf)
    inserted = 1
    next
  }
  { print }
  END {
    if (!inserted) exit 2
  }
' CHANGELOG.md > "$cl_tmp"
mv "$cl_tmp" CHANGELOG.md
rm -f "$block_tmp"

if [ -z "$(git config user.name || true)" ]; then
  git config user.name "Metis Release Bot"
fi
if [ -z "$(git config user.email || true)" ]; then
  git config user.email "noreply@packden.us"
fi

git add build/config.yml CHANGELOG.md
git commit -m "chore(release): prepare ${next_tag}"
git tag -a "${next_tag}" -m "Release ${next_tag}"

echo "PREPARED_TAG=${next_tag}"
if [ -n "${GITHUB_OUTPUT:-}" ]; then
  echo "tag=${next_tag}" >> "$GITHUB_OUTPUT"
fi
