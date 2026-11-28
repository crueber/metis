#!/usr/bin/env bash
# Enforces per-package Go statement coverage thresholds via -coverprofile.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

mkdir -p reports
COVER_FILE="${COVER_FILE:-reports/coverage.out}"

echo "==> Running tests with coverage profile (${COVER_FILE})"
go test -covermode=atomic -coverprofile="${COVER_FILE}" ./...

python3 - "${COVER_FILE}" <<'PY'
import re
import subprocess
import sys

cover_file = sys.argv[1]
out = subprocess.check_output(["go", "tool", "cover", "-func=" + cover_file], text=True)

# Plan §2.1 & ADR-029 strict floors on critical packages + tiered ratchet floors preventing regression.
THRESHOLDS = {
    "git.packden.us/crueber/metis/internal/acl": 100.0,
    "git.packden.us/crueber/metis/internal/block": 90.0,
    "git.packden.us/crueber/metis/internal/view": 85.0,
    "git.packden.us/crueber/metis/internal/mailer": 85.0,
    "git.packden.us/crueber/metis/internal/ids": 80.0,
    "git.packden.us/crueber/metis/internal/search": 80.0,
    "git.packden.us/crueber/metis/internal/audit": 80.0,
    "git.packden.us/crueber/metis/internal/auth": 80.0,
    "git.packden.us/crueber/metis/internal/metrics": 80.0,
    "git.packden.us/crueber/metis/internal/blob": 78.0,
    "git.packden.us/crueber/metis/internal/comment": 75.0,
    "git.packden.us/crueber/metis/internal/jobs": 72.0,
    "git.packden.us/crueber/metis/internal/server": 70.0,
    "git.packden.us/crueber/metis/internal/notify": 68.0,
    "git.packden.us/crueber/metis/internal/app": 67.0,
    "git.packden.us/crueber/metis/internal/config": 67.0,
    "git.packden.us/crueber/metis/internal/realtime": 65.0,
    "git.packden.us/crueber/metis/cmd/metis": 65.0,
    "git.packden.us/crueber/metis/cmd/metis-desktop": 64.0,
    "git.packden.us/crueber/metis/internal/page": 63.5,
    "git.packden.us/crueber/metis/internal/dbview": 63.0,
    "git.packden.us/crueber/metis/internal/store": 54.0,
}

# Parse per-package coverage directly from coverage.out blocks for exactness.
pkg_total = {}
pkg_covered = {}
with open(cover_file, "r", encoding="utf-8") as fh:
    for line in fh:
        if line.startswith("mode:") or not line.strip():
            continue
        loc, rest = line.split(":", 1)
        pkg = loc.rsplit("/", 1)[0]
        parts = rest.strip().split()
        stmts = int(parts[1])
        cnt = int(parts[2])
        pkg_total[pkg] = pkg_total.get(pkg, 0) + stmts
        if cnt > 0:
            pkg_covered[pkg] = pkg_covered.get(pkg, 0) + stmts

failed = False
for pkg, floor in sorted(THRESHOLDS.items()):
    tot = pkg_total.get(pkg, 0)
    cov = pkg_covered.get(pkg, 0)
    pct = (100.0 * cov / tot) if tot > 0 else 0.0
    mark = "OK" if pct + 1e-9 >= floor else "FAIL"
    print(f"  [{mark:4s}] {pkg:<46s} {pct:5.1f}% (min {floor:5.1f}%)")
    if mark == "FAIL":
        failed = True

total_line = [ln for ln in out.splitlines() if ln.startswith("total:")]
if total_line:
    print("  " + total_line[-1])

if failed:
    print("ERROR: coverage gate failed (one or more packages below threshold).", file=sys.stderr)
    sys.exit(1)
print("coverage-check: ok")
PY
