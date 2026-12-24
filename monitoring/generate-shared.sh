#!/usr/bin/env bash
set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
IN="${1:-$DIR/kapi-admin.dashboard.json}"
OUT="${2:-$DIR/kapi-shared.dashboard.json}"

jq '
  .uid = "kapi-shared" |
  .title = "AI Server Usage (shared)" |
  del(.templating) |
  # Strip adminOnly rows and panels recursively
  .panels |= (
    map(select((.adminOnly // false) | not)) |
    map(if has("panels") then .panels |= map(select((.adminOnly // false) | not)) else . end)
  ) |
  # Strip template filter clauses recursively across top-level and collapsed rows
  walk(
    if type == "object" and has("expr") and (.expr | type == "string") then
      .expr |= (
        gsub("user=~\"\\$user\",?\\s*"; "") |
        gsub("client=~\"\\$client\",?\\s*"; "") |
        gsub("model=~\"\\$model\",?\\s*"; "") |
        gsub(",\\s*\\}"; "}") |
        gsub("\\{\\s*,"; "{")
      )
    else .
    end
  ) |
  # Fail closed if any non-macro variable or currency/pricing field survived
  if (
    tostring |
    gsub("\\$__(range|range_s|rate_interval|interval)"; "") |
    test("\\$[a-zA-Z{]|price_usd|price_eur|currencyUSD|currencyEUR|openrouter|kapi_pool_user_|kapi_user_energy_kwh"; "i")
  ) then
    error("Shared dashboard leaked a template variable or admin-only cost field")
  else .
  end
' "$IN" > "$OUT"
