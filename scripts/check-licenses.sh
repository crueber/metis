#!/usr/bin/env bash
# Verifies Go and npm dependencies against the Metis approved permissive-license allow-list.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

echo "Checking dependencies and licenses..."

if [ ! -s "go.mod" ] || [ ! -s "go.sum" ]; then
  echo "ERROR: go.mod and go.sum are required lockfiles." >&2
  exit 1
fi

go mod verify

MOD_GRAPH_FILE="$(mktemp)"
MOD_JSON_FILE="$(mktemp)"
trap 'rm -f "$MOD_GRAPH_FILE" "$MOD_JSON_FILE"' EXIT

go mod graph > "$MOD_GRAPH_FILE"
go list -m -json all > "$MOD_JSON_FILE"

python3 - "$MOD_GRAPH_FILE" "$MOD_JSON_FILE" <<'PY'
from collections import defaultdict, deque
import json
import os
import re
import sys

graph_path, json_path = sys.argv[1], sys.argv[2]

# Approved direct dependencies (ADR-025 / ADR-026 / AGENTS.md invariant 4).
APPROVED_DIRECT = {
    "modernc.org/sqlite": "BSD-3-Clause",
    "github.com/coder/websocket": "ISC",
    "golang.org/x/crypto": "BSD-3-Clause",
    "github.com/google/uuid": "BSD-3-Clause",
    "github.com/wailsapp/wails/v3": "MIT",
    "github.com/coreos/go-oidc/v3": "Apache-2.0",
    "golang.org/x/oauth2": "BSD-3-Clause",
    "github.com/modelcontextprotocol/go-sdk": "Apache-2.0",
    "github.com/jackc/pgx/v5": "MIT",
    "github.com/valkey-io/valkey-go": "Apache-2.0",
}

# Known transitive dependencies with verified permissive licenses.
KNOWN_PERMISSIVE = {
    **APPROVED_DIRECT,
    "github.com/dustin/go-humanize": "MIT",
    "github.com/jackc/pgpassfile": "MIT",
    "github.com/jackc/pgservicefile": "MIT",
    "github.com/mattn/go-isatty": "MIT",
    "github.com/ncruces/go-strftime": "MIT",
    "github.com/remyoudompheng/bigfft": "BSD-3-Clause",
    "golang.org/x/sys": "BSD-3-Clause",
    "modernc.org/libc": "BSD-3-Clause",
    "modernc.org/mathutil": "BSD-3-Clause",
    "modernc.org/memory": "BSD-3-Clause",
}

COPYLEFT_PATTERNS = (
    re.compile(r"GNU GENERAL PUBLIC LICENSE", re.I),
    re.compile(r"GNU AFFERO GENERAL PUBLIC LICENSE", re.I),
    re.compile(r"GNU LESSER GENERAL PUBLIC LICENSE", re.I),
    re.compile(r"SERVER SIDE PUBLIC LICENSE", re.I),
)

with open("go.mod", "r", encoding="utf-8") as fh:
    gomod_lines = fh.read().splitlines()

main_mod = ""
direct_mods = []
indirect_mods = []
in_block = False

for raw_line in gomod_lines:
    comment = ""
    code = raw_line
    if "//" in raw_line:
        code, comment = raw_line.split("//", 1)
    line = code.strip()
    if not line:
        continue
    if line.startswith("module "):
        main_mod = line[len("module "):].strip()
        continue
    if line.startswith("require ("):
        in_block = True
        continue
    if in_block:
        if line == ")":
            in_block = False
            continue
        mod = line.split()[0]
    elif line.startswith("require "):
        mod = line[len("require "):].strip().split()[0]
    else:
        continue

    if "indirect" in comment:
        indirect_mods.append(mod)
    else:
        direct_mods.append(mod)

# Build module graph (unversioned path -> set of child unversioned paths)
edges = defaultdict(set)
with open(graph_path, "r", encoding="utf-8") as fh:
    for raw in fh:
        parts = raw.strip().split()
        if len(parts) != 2:
            continue
        src = parts[0].split("@", 1)[0]
        dst = parts[1].split("@", 1)[0]
        if src != dst:
            edges[src].add(dst)

# Compute reachable modules strictly from APPROVED_DIRECT roots
reachable_from_approved = set(APPROVED_DIRECT.keys())
q = deque(APPROVED_DIRECT.keys())
while q:
    cur = q.popleft()
    for nxt in edges.get(cur, ()):
        if nxt not in reachable_from_approved:
            reachable_from_approved.add(nxt)
            q.append(nxt)

# Load cached module metadata for license file checks
mod_dirs = {}
with open(json_path, "r", encoding="utf-8") as fh:
    raw_json = fh.read()
dec = json.JSONDecoder()
idx = 0
while idx < len(raw_json):
    while idx < len(raw_json) and raw_json[idx].isspace():
        idx += 1
    if idx >= len(raw_json):
        break
    obj, idx = dec.raw_decode(raw_json, idx)
    if obj.get("Path") and obj.get("Dir"):
        mod_dirs[obj["Path"]] = obj["Dir"]

errors = []

for mod in direct_mods:
    if mod not in APPROVED_DIRECT:
        errors.append(f"unapproved direct Go module in go.mod: {mod}")

for mod in indirect_mods:
    if mod not in KNOWN_PERMISSIVE and mod not in reachable_from_approved:
        errors.append(f"indirect Go module not reachable from approved dependencies: {mod}")
    d = mod_dirs.get(mod)
    if d and os.path.isdir(d):
        for fname in os.listdir(d):
            if "LICEN" not in fname.upper() and "COPYING" not in fname.upper():
                continue
            fpath = os.path.join(d, fname)
            if not os.path.isfile(fpath):
                continue
            try:
                text = open(fpath, "r", encoding="utf-8", errors="ignore").read()
            except OSError:
                continue
            for pat in COPYLEFT_PATTERNS:
                if pat.search(text):
                    errors.append(f"forbidden copyleft license text ({pat.pattern}) in {mod}/{fname}")

with open("NOTICE", "r", encoding="utf-8") as fh:
    notice = fh.read()

all_mods = set(direct_mods) | set(indirect_mods)
for mod in APPROVED_DIRECT:
    if mod in all_mods and mod not in notice:
        errors.append(f"approved dependency '{mod}' missing from NOTICE")

if errors:
    for err in errors:
        print(f"ERROR: {err}", file=sys.stderr)
    sys.exit(1)

print(f"Verified {len(direct_mods)} direct and {len(indirect_mods)} indirect Go modules against permissive license allow-list.")
PY

# npm dependency license scan (e2e Playwright harness)
if [ ! -s "e2e/package-lock.json" ]; then
  echo "ERROR: e2e/package-lock.json is required for the npm license scan." >&2
  exit 1
fi

python3 - e2e/package-lock.json <<'PY'
import json
import re
import sys

path = sys.argv[1]

# Permissive SPDX licenses approved for the npm tree.
ALLOWED_LICENSES = {
    "MIT", "ISC", "Apache-2.0", "BSD-2-Clause", "BSD-3-Clause",
    "0BSD", "CC0-1.0", "Unlicense", "Python-2.0",
}

def license_tokens(value):
    if not isinstance(value, str):
        return []
    tokens = re.split(r"\s+(?:OR|AND)\s+", value.strip().strip("()"))
    return [token.strip() for token in tokens if token.strip()]


with open(path, encoding="utf-8") as fh:
    lock = json.load(fh)

packages = lock.get("packages")
if not isinstance(packages, dict) or not packages:
    print(f"ERROR: {path} has no packages mapping", file=sys.stderr)
    sys.exit(1)

errors = []
counts = {"prod": {}, "dev": {}}
count = 0

for pkg_path, meta in sorted(packages.items()):
    if not pkg_path:
        continue  # root project entry has no license of its own
    count += 1
    name = pkg_path.rsplit("node_modules/", 1)[-1]
    if not isinstance(meta, dict):
        errors.append(f"{name}: lockfile entry is not an object")
        continue

    version = meta.get("version", "?")
    is_dev = bool(meta.get("dev"))
    tokens = license_tokens(meta.get("license"))
    if not tokens:
        errors.append(f"{name}@{version}: missing license field in {path}")
        continue

    unapproved = [token for token in tokens if token not in ALLOWED_LICENSES]
    if unapproved:
        errors.append(
            f"{name}@{version}: license '{meta.get('license')}' is not on the allow-list"
        )
        continue

    bucket = counts["dev" if is_dev else "prod"]
    for token in tokens:
        bucket[token] = bucket.get(token, 0) + 1

if errors:
    for err in errors:
        print(f"ERROR: {err}", file=sys.stderr)
    sys.exit(1)

summary = []
for bucket_name in ("prod", "dev"):
    bucket = counts[bucket_name]
    if bucket:
        detail = ", ".join(f"{lic} x{n}" for lic, n in sorted(bucket.items()))
        summary.append(f"{bucket_name}: {detail}")
print(f"Verified {count} npm packages against permissive license allow-list ({'; '.join(summary)}).")
PY

echo "Licenses check: ok"
