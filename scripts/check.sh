#!/usr/bin/env bash
# Runs all fast checks of the repository at the same time. `task check`, the pre-commit hook and the CI use it.
# The programs come from mise.toml.
set -euo pipefail

cd "$(dirname "$0")/.."

logs=$(mktemp -d)
trap 'rm -rf "$logs"' EXIT

# Starts a check in the background. Only a failed one shows its output, at the end.
names=()
pids=()
check() {
  names+=("$1")
  "${@:2}" >"$logs/$1" 2>&1 &
  pids+=("$!")
}

# The files with one of the given patterns, without the deleted ones. The \0 marks the end for read.
files() {
  local file
  git ls-files --cached --others --exclude-standard -- "$@" | while IFS= read -r file; do
    if [[ -f $file ]]; then echo "$file"; fi
  done
  printf '\0'
}

# shellcheck disable=SC2329 # check calls it
shared_dashboard() {
  monitoring/generate-shared.sh monitoring/kapi-admin.dashboard.json "$logs/shared.json"
  diff monitoring/kapi-shared.dashboard.json "$logs/shared.json"
}

if [[ ! -d web/node_modules ]]; then
  echo "error: run \`task web:deps\` first"
  exit 1
fi

# macOS has bash 3.2, which has no mapfile.
# shellcheck disable=SC2312 # when files fails, read gets no \0 and fails too
{
  IFS=$'\n' read -r -d '' -a scripts < <(files '*.sh' .githooks)
  IFS=$'\n' read -r -d '' -a markdown < <(files '*.md')
  IFS=$'\n' read -r -d '' -a javascript < <(files '*.ts' '*.tsx' '*.mjs')
  IFS=$'\n' read -r -d '' -a yaml < <(files '*.yaml' '*.yml')
  IFS=$'\n' read -r -d '' -a css_json < <(files '*.css' '*.json')
  IFS=$'\n' read -r -d '' -a xml < <(files '*.svg' '*.plist')
}

check go golangci-lint run ./...
check go-wasm env GOOS=js GOARCH=wasm golangci-lint run ./cmd/kapi ./internal/activity
check go-mod go mod tidy --diff
check types npm run check --prefix web
check web-tests npm test --prefix web
check javascript oxlint --report-unused-disable-directives-severity=error "${javascript[@]}"
check css-json biome lint --error-on-warnings "${css_json[@]}"
check openapi vacuum lint --ruleset .vacuum.yaml --errors --details --no-banner --no-style api/openapi.yaml api/portal/openapi.yaml
check shellcheck shellcheck "${scripts[@]}"
check shfmt shfmt --diff --indent 2 --case-indent --binary-next-line "${scripts[@]}"
check dockerfile hadolint Dockerfile
check yaml yamllint --strict "${yaml[@]}"
check xml python3 -c 'import sys, xml.dom.minidom as d; [d.parse(f) for f in sys.argv[1:]]' "${xml[@]}"
check taskfile check-jsonschema --builtin-schema vendor.taskfile Taskfile.yml
check renovate check-jsonschema --builtin-schema vendor.renovate .renovaterc.json
check goreleaser goreleaser check --quiet
check workflows actionlint
check workflow-security zizmor --offline --quiet --persona auditor .github
check markdown markdownlint-cli2 "${markdown[@]}"
check links lychee --offline --include-fragments --no-progress "${markdown[@]}"
check spelling typos
check shared-dashboard shared_dashboard
check credentials gitleaks git --log-opts=HEAD --redact --no-banner .
check credentials-staged gitleaks git --pre-commit --staged --redact --no-banner .

fail=0
for i in "${!names[@]}"; do
  if ! wait "${pids[i]}"; then
    echo "error: ${names[i]}"
    sed 's/^/  /' "$logs/${names[i]}"
    fail=1
  fi
done

if ((fail == 0)); then echo "all ${#names[@]} checks passed"; fi
exit "$fail"
