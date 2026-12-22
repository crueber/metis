#!/usr/bin/env bash
# Verifies repository baseline files, workflows, parity, CODEOWNERS, docs, secrets, licenses,
# lockfile currency, and generated assets.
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
  "scripts/package-desktop.sh"
  "scripts/install-desktop.sh"
  ".forgejo/workflows/ci.yml"
  ".forgejo/workflows/nightly.yml"
  ".forgejo/workflows/release.yml"
  ".forgejo/workflows/docker-image.yml"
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
  "deploy/nfpm-desktop.yaml"
  "deploy/scripts/desktop-postinstall.sh"
  "deploy/systemd/metis.service"
  "deploy/proxy/Caddyfile"
  "deploy/proxy/nginx.conf"
  "build/config.yml"
)

for f in "${REQUIRED_FILES[@]}"; do
  need "$f"
done

# 2. Shell scripts must be executable
for s in scripts/check-repo.sh scripts/check-licenses.sh scripts/release.sh scripts/package-desktop.sh scripts/install-desktop.sh scripts/install-smoke.sh deploy/scripts/desktop-postinstall.sh; do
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
grep -qiE "^## +Questions" AGENTS.md || fail "AGENTS.md missing '## Questions' section"
for wording in "Invariants" "Working Rules" "Definition Of Done" "Report Format"; do
  grep -qi -- "$wording" AGENTS.md || fail "AGENTS.md missing required wording: ${wording}"
done

# 4. Workflow YAML parsing and per-job structure.
# A missing parser is a hard failure: workflow validation is never skipped.
YAML_PARSER=""
if python3 -c 'import yaml' >/dev/null 2>&1; then
  YAML_PARSER="python"
elif command -v yq >/dev/null 2>&1; then
  YAML_PARSER="yq"
else
  fail "no YAML parser available (need python3 with PyYAML, or yq); refusing to skip workflow validation"
fi

shopt -s nullglob
WORKFLOW_FILES=(.github/workflows/*.yml .forgejo/workflows/*.yml)
shopt -u nullglob
[ "${#WORKFLOW_FILES[@]}" -gt 0 ] || fail "no workflow files found under .github/workflows or .forgejo/workflows"

WF_JSON_DIR="$(mktemp -d)"
trap 'rm -rf "$WF_JSON_DIR"' EXIT

for wf in "${WORKFLOW_FILES[@]}"; do
  [ -e "$wf" ] || continue
  json_out="${WF_JSON_DIR}/$(printf '%s' "$wf" | tr '/' '_').json"
  case "$YAML_PARSER" in
    python)
      python3 -c 'import json, sys, yaml
with open(sys.argv[1], encoding="utf-8") as fh:
    json.dump(yaml.safe_load(fh), sys.stdout)' "$wf" > "$json_out" || fail "YAML parse failed: $wf"
      ;;
    yq)
      yq -o=json '.' "$wf" > "$json_out" || fail "YAML parse failed: $wf"
      ;;
  esac

  if [[ "$wf" == .github/workflows/* ]]; then
    grep -q "^permissions:" "$wf" || fail "$wf missing top-level permissions:"
  else
    ! grep -qE "^[[:space:]]*permissions:" "$wf" || fail "$wf defines unsupported Forgejo permissions: field"
  fi
  grep -q "^jobs:" "$wf" || fail "$wf missing jobs:"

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

# Per-job keys and workflow command allow-list, validated against parsed YAML.
if [ -n "$YAML_PARSER" ] && [ "${#WORKFLOW_FILES[@]}" -gt 0 ]; then
  python3 - "$WF_JSON_DIR" <<'PY' || status=1
import json
import os
import re
import sys

json_dir = sys.argv[1]

REQUIRED_JOB_KEYS = ("runs-on", "timeout-minutes", "steps")

# Allow-list: the only accepted command that bypasses make. `make build-server` targets the
# host platform, so ci.yml cross-compiles Windows with an explicit GOOS/GOARCH invocation.
ALLOWED_GO_BYPASS = (
    re.compile(
        r"^GOOS=windows\s+GOARCH=amd64\s+CGO_ENABLED=0\s+go\s+build\s+-trimpath\s+"
        r"-o\s+dist/metis-windows-amd64\.exe\s+\./cmd/metis$"
    ),
)
GO_BYPASS_RE = re.compile(r"(?:^|[;&|]|\s)go\s+(?:test|build|vet)\b")

paths = sorted(
    os.path.join(json_dir, name) for name in os.listdir(json_dir) if name.endswith(".json")
)
if not paths:
    print("FAIL: no parsed workflow documents were produced", file=sys.stderr)
    sys.exit(1)

failed = False
job_count = 0

for path in paths:
    label = os.path.basename(path)[:-5].replace("_", "/")
    with open(path, encoding="utf-8") as fh:
        doc = json.load(fh)

    if not isinstance(doc, dict):
        print(f"FAIL: {label} is not a YAML mapping", file=sys.stderr)
        failed = True
        continue

    jobs = doc.get("jobs")
    if not isinstance(jobs, dict) or not jobs:
        print(f"FAIL: {label} missing or empty jobs: mapping", file=sys.stderr)
        failed = True
        continue

    for job_name, job in jobs.items():
        job_count += 1
        if not isinstance(job, dict):
            print(f"FAIL: {label}: job '{job_name}' is not a mapping", file=sys.stderr)
            failed = True
            continue

        for key in REQUIRED_JOB_KEYS:
            if key not in job:
                print(f"FAIL: {label}: job '{job_name}' missing {key}:", file=sys.stderr)
                failed = True

        runs_on = job.get("runs-on")
        if runs_on is not None and not isinstance(runs_on, (str, list)):
            print(f"FAIL: {label}: job '{job_name}' runs-on: is not a string or list", file=sys.stderr)
            failed = True

        timeout = job.get("timeout-minutes")
        if timeout is not None and (isinstance(timeout, bool) or not isinstance(timeout, int) or timeout <= 0):
            print(f"FAIL: {label}: job '{job_name}' timeout-minutes: is not a positive integer", file=sys.stderr)
            failed = True

        steps = job.get("steps")
        if steps is not None and (not isinstance(steps, list) or not steps):
            print(f"FAIL: {label}: job '{job_name}' steps: is not a non-empty list", file=sys.stderr)
            failed = True

        if not isinstance(steps, list):
            continue
        for step_index, step in enumerate(steps, 1):
            if not isinstance(step, dict):
                print(f"FAIL: {label}: job '{job_name}' step {step_index} is not a mapping", file=sys.stderr)
                failed = True
                continue
            script = step.get("run")
            if not isinstance(script, str):
                continue
            for line in script.splitlines():
                code = line.split(" #", 1)[0].strip()
                if not code or code.startswith("#"):
                    continue
                if not GO_BYPASS_RE.search(code):
                    continue
                if any(p.match(code) for p in ALLOWED_GO_BYPASS):
                    continue
                print(
                    f"FAIL: {label}: job '{job_name}' runs a bare go test/build/vet command "
                    f"that bypasses make: {code}",
                    file=sys.stderr,
                )
                failed = True

if failed:
    sys.exit(1)

print(f"Validated {job_count} jobs across {len(paths)} workflow files (runs-on, timeout-minutes, steps).")
PY
fi

if command -v actionlint >/dev/null 2>&1; then
  actionlint .github/workflows/*.yml || fail "actionlint failed on .github/workflows"
fi

# 5. Makefile parity with CI, local/CI gate parity, and Forgejo vs GitHub workflow parity
python3 - <<'PY' || status=1
import glob
import re
import sys

with open("Makefile", "r", encoding="utf-8") as fh:
    makefile_text = fh.read()

declared_targets = set(re.findall(r"^([a-zA-Z0-9_-]+):", makefile_text, re.MULTILINE))


def make_targets(text):
    """Return every target passed to make, including lists like `make fmt-check assets-check`."""
    targets = set()
    for line in text.splitlines():
        for match in re.finditer(r"\bmake\s+([^\n#|&;]*)", line):
            for token in match.group(1).split():
                if re.fullmatch(r"[a-zA-Z0-9_-]+", token):
                    targets.add(token)
    return targets


required_targets = {
    "help", "dev", "dev-server", "fmt", "fmt-check", "lint", "test", "test-slow",
    "cover-check", "fuzz", "bench", "e2e", "security", "assets", "assets-check",
    "build", "build-server", "build-desktop", "docker-build", "docker-up",
    "docker-down", "package", "install-smoke", "check", "repo-check", "release", "publish",
}
missing_targets = sorted(required_targets - declared_targets)
if missing_targets:
    print(f"FAIL: Makefile missing required targets: {', '.join(missing_targets)}", file=sys.stderr)
    sys.exit(1)

wf_files = sorted(glob.glob(".forgejo/workflows/*.yml") + glob.glob(".github/workflows/*.yml"))
for wf in wf_files:
    with open(wf, "r", encoding="utf-8") as fh:
        wf_text = fh.read()
    for target in sorted(make_targets(wf_text)):
        if target not in declared_targets:
            print(f"FAIL: {wf} invokes 'make {target}' which is not in Makefile", file=sys.stderr)
            sys.exit(1)

# Local gate (`make check`) vs CI gate parity. `make check` must cover every target CI
# expects, and the coverage gate must be enforced locally or by CI (never silently dropped).
check_match = re.search(r"^check:[ \t]*([^\n#]*)", makefile_text, re.MULTILINE)
check_prereqs = set(check_match.group(1).split()) if check_match else set()
if not check_prereqs:
    print("FAIL: Makefile 'check' target has no prerequisites", file=sys.stderr)
    sys.exit(1)

with open(".github/workflows/ci.yml", "r", encoding="utf-8") as fh:
    ci_targets = make_targets(fh.read())

missing_in_ci = []
for prereq in sorted(check_prereqs):
    if prereq in ci_targets:
        continue
    # `cover-check` runs the full test suite plus coverage thresholds, so it satisfies
    # the local gate's `test` prerequisite without running the suite twice.
    if prereq == "test" and "cover-check" in ci_targets:
        continue
    missing_in_ci.append(prereq)
if missing_in_ci:
    print(
        f"FAIL: CI does not run 'make check' prerequisite(s): {', '.join(missing_in_ci)}",
        file=sys.stderr,
    )
    sys.exit(1)

if "cover-check" not in check_prereqs:
    if {"cover-check", "repo-check"} <= ci_targets:
        print("NOTE: Makefile 'check' omits cover-check; CI's check job runs both cover-check and repo-check.")
        print("NOTE: Makefile follow-up: check: fmt-check assets-check lint test repo-check cover-check")
    else:
        print(
            "FAIL: coverage gate is neither part of 'make check' nor run by the CI check job",
            file=sys.stderr,
        )
        sys.exit(1)

def strip_github_permissions(text):
    """Strip GitHub-only top-level permissions blocks before Forgejo parity comparison."""
    return re.sub(r"^permissions:\n(?:[ \t]+[^\n]+\n)+\n?", "", text, count=1, flags=re.MULTILINE)


# Forgejo vs GitHub ci.yml parity
with open(".forgejo/workflows/ci.yml", "r", encoding="utf-8") as f1, \
     open(".github/workflows/ci.yml", "r", encoding="utf-8") as f2:
    f_ci = f1.read().replace("runs-on: docker", "runs-on: ubuntu-latest")
    g_ci = strip_github_permissions(f2.read())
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
    g_nightly = strip_github_permissions(f2.read())
if f_nightly != g_nightly:
    print("FAIL: .forgejo/workflows/nightly.yml and .github/workflows/nightly.yml diverged", file=sys.stderr)
    sys.exit(1)
PY

# 6. CODEOWNERS paths exist, docs relative links resolve, and no secret patterns in tree
python3 - <<'PY' || status=1
import glob
import os
import re
import subprocess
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

# Markdown relative link verification for every tracked *.md file.
tracked = subprocess.run(["git", "ls-files", "*.md"], capture_output=True, text=True)
if tracked.returncode != 0:
    print("FAIL: git ls-files '*.md' failed; cannot enumerate tracked documentation", file=sys.stderr)
    sys.exit(1)
doc_files = [path for path in tracked.stdout.splitlines() if path]
if not doc_files:
    print("FAIL: no tracked Markdown files found", file=sys.stderr)
    sys.exit(1)

link_re = re.compile(r"\[[^\]]+\]\(([^)]+)\)")
broken_links = []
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
                    broken_links.append((doc, lineno, target, resolved))

if broken_links:
    for doc, lineno, target, resolved in broken_links:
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

print(f"Verified {len(doc_files)} tracked Markdown files, CODEOWNERS paths, and secret patterns.")
PY

# 7. Generated files must be current (fails closed, never regenerated here)
echo "Checking generated JS assets are current..."
if ! go run ./scripts/minify_js.go -check; then
  fail "web/static is stale or the minifier failed; run 'make assets' and commit web/static"
fi

# 8. Lockfile currency
echo "Checking Go lockfiles..."
if ! go mod verify; then
  fail "go mod verify failed"
fi
if ! tidy_output="$(go mod tidy -diff 2>&1)"; then
  printf '%s\n' "$tidy_output" >&2
  fail "go.mod/go.sum are not tidy; run 'go mod tidy' and commit the result"
fi

if [ -f "e2e/package-lock.json" ]; then
  if command -v npm >/dev/null 2>&1; then
    echo "Checking e2e npm lockfile currency..."
    NPM_CMD=(npm ci --dry-run --ignore-scripts --prefix e2e)
    if command -v timeout >/dev/null 2>&1; then
      NPM_CMD=(timeout 120 "${NPM_CMD[@]}")
    elif command -v gtimeout >/dev/null 2>&1; then
      NPM_CMD=(gtimeout 120 "${NPM_CMD[@]}")
    fi
    if ! "${NPM_CMD[@]}"; then
      fail "e2e/package-lock.json is out of sync with e2e/package.json or npm resolution failed"
    fi
  else
    echo "NOTICE: npm not found; skipping e2e lockfile currency check"
  fi
else
  fail "e2e/package-lock.json is required (e2e/package.json exists)"
fi

# 9. Dependency & license allow-list check
bash scripts/check-licenses.sh || status=1

if [ "$status" -eq 0 ]; then
  echo "repo-check: ok"
fi
exit "$status"
