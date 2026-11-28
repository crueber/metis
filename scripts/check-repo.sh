#!/usr/bin/env bash
# Verifies repository baseline files, workflows, parity, CODEOWNERS, docs, secrets, and licenses.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

echo "Running repo compliance check..."
status=0
fail() { echo "FAIL: $*" >&2; status=1; }
need() { [ -s "$1" ] || fail "missing or empty required file: $1"; }

# 1. Required baseline files exist & are non-empty
REQUIRED_FILES=(
  "README.md"
  "LICENSE"
  "CODE_OF_CONDUCT.md"
  "AGENTS.md"
  "CONTRIBUTING.md"
  "SECURITY.md"
  "CHANGELOG.md"
  "NOTICE"
  ".env.example"
  ".editorconfig"
  ".gitattributes"
  ".gitignore"
  ".dockerignore"
  "go.mod"
  "go.sum"
  "docs/ARCHITECTURE.md"
  "docs/OPERATIONS.md"
  "docs/DECISIONS/0001-stack-and-dual-target.md"
  "Makefile"
  "scripts/check-repo.sh"
  "scripts/check-licenses.sh"
  "scripts/release.sh"
  ".forgejo/workflows/ci.yml"
  ".forgejo/workflows/nightly.yml"
  ".forgejo/workflows/release.yml"
  ".forgejo/workflows/publish-github.yml"
  ".github/workflows/ci.yml"
  ".github/workflows/nightly.yml"
  ".github/workflows/release.yml"
  ".github/workflows/docker-image.yml"
  ".github/CODEOWNERS"
  ".github/dependabot.yml"
  ".github/PULL_REQUEST_TEMPLATE.md"
  ".github/ISSUE_TEMPLATE/bug.yml"
  ".github/ISSUE_TEMPLATE/feature.yml"
  "Dockerfile"
  "compose.yaml"
  "deploy/nfpm.yaml"
  "deploy/systemd/metis.service"
  "deploy/proxy/Caddyfile"
  "deploy/proxy/nginx.conf"
  "build/config.yml"
)

for f in "${REQUIRED_FILES[@]}"; do
  need "$f"
done

# 2. Shell scripts must be executable
for s in scripts/check-repo.sh scripts/check-licenses.sh scripts/release.sh scripts/install-smoke.sh; do
  [ -x "$s" ] || fail "script is not executable: $s"
done

# 3. LICENSE, CODE_OF_CONDUCT.md, NOTICE, and AGENTS.md compliance
grep -q "MIT License" LICENSE || fail "LICENSE does not contain MIT License text"
grep -q "Copyright (c) 2026 Christopher Rueber" LICENSE || fail "LICENSE missing copyright holder"
grep -q "Political advocacy isn't welcome here" CODE_OF_CONDUCT.md || fail "CODE_OF_CONDUCT.md does not match standard template"
grep -q "License:" NOTICE || fail "NOTICE does not document third-party licenses"

for section in "Commands" "Invariants" "Working Rules" "Stop Conditions" "Definition Of Done" "Report Format"; do
  grep -qi "## .*${section}" AGENTS.md || fail "AGENTS.md missing section: ${section}"
done

# 4. Workflow YAML syntax, structure, permissions, and pinned SHAs
for wf in .github/workflows/*.yml .forgejo/workflows/*.yml; do
  [ -e "$wf" ] || continue

  if command -v yq >/dev/null 2>&1; then
    yq eval '.' "$wf" >/dev/null 2>&1 || fail "YAML parse failed: $wf"
  elif python3 -c "import yaml" 2>/dev/null; then
    python3 -c "import yaml, sys; yaml.safe_load(open(sys.argv[1]))" "$wf" || fail "YAML parse failed: $wf"
  fi

  grep -q "^permissions:" "$wf" || fail "$wf missing top-level permissions:"
  grep -q "^jobs:" "$wf" || fail "$wf missing jobs:"
  for key in runs-on timeout-minutes steps; do
    grep -qE "^[[:space:]]+${key}:" "$wf" || fail "$wf missing ${key}:"
  done

  # Every uses: action reference must be pinned to a 40-char commit SHA
  while IFS= read -r uses_line; do
    ref="${uses_line#*uses:}"
    ref="${ref%%#*}"
    ref="$(echo "$ref" | xargs)"
    if [[ ! "$ref" =~ @[0-9a-f]{40}$ ]]; then
      fail "$wf has unpinned action reference: $ref"
    fi
  done < <(grep -E "^[[:space:]]*(-[[:space:]]+)?uses:[[:space:]]+" "$wf" || true)

  # Fail if CI masks errors with || true
  if grep -qE "make[[:space:]]+.*\|\|[[:space:]]*true" "$wf"; then
    fail "$wf masks make command failure with '|| true'"
  fi
done

if command -v actionlint >/dev/null 2>&1; then
  actionlint .github/workflows/*.yml || fail "actionlint failed on .github/workflows"
fi

# 5. Makefile parity with CI & Forgejo vs GitHub workflow parity
python3 - <<'PY' || status=1
import glob
import re
import sys

with open("Makefile", "r", encoding="utf-8") as fh:
    makefile_text = fh.read()

declared_targets = set(re.findall(r"^([a-zA-Z0-9_-]+):", makefile_text, re.MULTILINE))

required_targets = {
    "help", "dev", "dev-server", "fmt", "fmt-check", "lint", "test", "test-slow",
    "bench", "build", "build-server", "build-desktop", "docker-build", "docker-up",
    "docker-down", "package", "check", "repo-check", "release", "publish",
}
missing_targets = sorted(required_targets - declared_targets)
if missing_targets:
    print(f"FAIL: Makefile missing required targets: {', '.join(missing_targets)}", file=sys.stderr)
    sys.exit(1)

wf_files = sorted(glob.glob(".forgejo/workflows/*.yml") + glob.glob(".github/workflows/*.yml"))
for wf in wf_files:
    with open(wf, "r", encoding="utf-8") as fh:
        wf_text = fh.read()
    for target in re.findall(r"\bmake\s+([a-zA-Z0-9_-]+)", wf_text):
        if target not in declared_targets:
            print(f"FAIL: {wf} invokes 'make {target}' which is not in Makefile", file=sys.stderr)
            sys.exit(1)

# Forgejo vs GitHub ci.yml parity
with open(".forgejo/workflows/ci.yml", "r", encoding="utf-8") as f1, \
     open(".github/workflows/ci.yml", "r", encoding="utf-8") as f2:
    f_ci = f1.read().replace("runs-on: docker", "runs-on: ubuntu-latest")
    g_ci = f2.read()
if f_ci != g_ci:
    print("FAIL: .forgejo/workflows/ci.yml and .github/workflows/ci.yml diverged", file=sys.stderr)
    sys.exit(1)

# Forgejo vs GitHub nightly.yml parity (allowing runner label + upload-artifact v3/v4 SHA)
with open(".forgejo/workflows/nightly.yml", "r", encoding="utf-8") as f1, \
     open(".github/workflows/nightly.yml", "r", encoding="utf-8") as f2:
    f_nightly = (
        f1.read()
        .replace("runs-on: docker", "runs-on: ubuntu-latest")
        .replace(
            "actions/upload-artifact@a8a3f3ad30e3422c9c7b888a15615d19a852ae32 # v3.1.3",
            "actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02 # v4.6.2",
        )
    )
    g_nightly = f2.read()
if f_nightly != g_nightly:
    print("FAIL: .forgejo/workflows/nightly.yml and .github/workflows/nightly.yml diverged", file=sys.stderr)
    sys.exit(1)
PY

# 6. CODEOWNERS paths exist, docs relative links resolve, and no secret patterns in tree
python3 - <<'PY' || status=1
import glob
import os
import re
import sys

# CODEOWNERS path verification
with open(".github/CODEOWNERS", "r", encoding="utf-8") as fh:
    for lineno, raw in enumerate(fh, 1):
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        parts = line.split()
        if len(parts) < 2:
            print(f"FAIL: .github/CODEOWNERS:{lineno} missing owner", file=sys.stderr)
            sys.exit(1)
        pattern = parts[0]
        if pattern == "*":
            continue
        rel = pattern.lstrip("/")
        matches = glob.glob(rel.rstrip("/")) or glob.glob(rel)
        if not matches:
            print(f"FAIL: .github/CODEOWNERS:{lineno} path '{pattern}' matches nothing", file=sys.stderr)
            sys.exit(1)

# Markdown relative link verification
doc_files = [
    "README.md",
    "CONTRIBUTING.md",
    "SECURITY.md",
    "AGENTS.md",
    "docs/ARCHITECTURE.md",
    "docs/OPERATIONS.md",
    "docs/DECISIONS/0001-stack-and-dual-target.md",
]
link_re = re.compile(r"\[[^\]]+\]\(([^)]+)\)")
for doc in doc_files:
    base_dir = os.path.dirname(doc) or "."
    with open(doc, "r", encoding="utf-8") as fh:
        for lineno, line in enumerate(fh, 1):
            for target in link_re.findall(line):
                target = target.split("#", 1)[0].strip()
                if not target or target.startswith(("http://", "https://", "mailto:", "file://")):
                    continue
                resolved = os.path.normpath(os.path.join(base_dir, target))
                if not os.path.exists(resolved):
                    print(f"FAIL: {doc}:{lineno} broken relative link '{target}' (resolved: {resolved})", file=sys.stderr)
                    sys.exit(1)

# Secret pattern scan across tracked/workspace source & config files
secret_patterns = [
    ("AWS Access Key", re.compile(r"AKIA[0-9A-Z]{16}")),
    ("Private Key Header", re.compile(r"-----BEGIN (?:RSA|EC|OPENSSH|DSA|PGP) PRIVATE KEY-----")),
    ("GitHub Classic Token", re.compile(r"ghp_[A-Za-z0-9]{36}")),
    ("GitHub Fine-Grained Token", re.compile(r"github_pat_[A-Za-z0-9_]{20,}")),
    ("Slack Token", re.compile(r"xox[baprs]-[A-Za-z0-9-]{10,}")),
]
skip_dirs = {".git", "dist", "data", "reports", ".opencode"}
for root, dirs, files in os.walk("."):
    dirs[:] = [d for d in dirs if d not in skip_dirs]
    for name in files:
        if name == "check-repo.sh":
            continue
        path = os.path.join(root, name)
        try:
            with open(path, "r", encoding="utf-8") as fh:
                data = fh.read()
        except (UnicodeDecodeError, OSError):
            continue
        for label, pat in secret_patterns:
            if pat.search(data):
                print(f"FAIL: potential {label} found in {path}", file=sys.stderr)
                sys.exit(1)

# Ensure example/config templates do not embed non-empty secrets
for cfg_file in (".env.example", "compose.yaml"):
    with open(cfg_file, "r", encoding="utf-8") as fh:
        for lineno, line in enumerate(fh, 1):
            if re.match(r"^\s*(?:METIS_SECRET_KEY|METIS_SMTP_PASSWORD)\s*[:=]\s*['\"]?[A-Za-z0-9+/=_-]{8,}", line):
                print(f"FAIL: {cfg_file}:{lineno} contains hardcoded secret value", file=sys.stderr)
                sys.exit(1)
PY

# 7. Dependency & license allow-list check
bash scripts/check-licenses.sh || status=1

if [ "$status" -eq 0 ]; then
  echo "repo-check: ok"
fi
exit "$status"
