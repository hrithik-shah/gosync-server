#!/usr/bin/env bash
# Smoke-tests a running server end to end: health, readiness, register,
# login, device registration and the default library.
#
#   scripts/smoke.sh [base-url]     (default: http://localhost:${APP_PORT:-8080})
#
# Needs curl and jq.
set -euo pipefail

BASE="${1:-http://localhost:${APP_PORT:-8080}}"
API="$BASE/api/v1"
BODY_FILE="$(mktemp)"
trap 'rm -f -- "$BODY_FILE"' EXIT

fail() { echo "FAIL: $*" >&2; exit 1; }

# call METHOD PATH EXPECTED_STATUS [JSON_BODY] [TOKEN] -> prints the body
call() {
  local method=$1 path=$2 want=$3 body=${4:-} token=${5:-}
  local args=(-sS -o "$BODY_FILE" -w '%{http_code}' -X "$method" "$API$path" -H 'Content-Type: application/json')
  if [[ -n $body ]]; then args+=(--data "$body"); fi
  if [[ -n $token ]]; then args+=(-H "Authorization: Bearer $token"); fi
  local got
  got=$(curl "${args[@]}") || fail "$method $path: request failed"
  [[ $got == "$want" ]] || fail "$method $path: status $got, want $want: $(cat "$BODY_FILE")"
  cat "$BODY_FILE"
}

curl -fsS "$BASE/health" > /dev/null || fail "/health"
curl -fsS "$BASE/ready" > /dev/null || fail "/ready (database unreachable?)"

email="smoke-$(date +%s)-$RANDOM@example.com"
password="smoke-test-password"

reg=$(call POST /auth/register 201 "{\"email\":\"$email\",\"password\":\"$password\",\"name\":\"Smoke Test\"}")
library_id=$(jq -r .default_library_id <<<"$reg")

tokens=$(call POST /auth/login 200 "{\"email\":\"$email\",\"password\":\"$password\"}")
access=$(jq -r .access_token <<<"$tokens")

device_id=$(uuidgen 2>/dev/null || cat /proc/sys/kernel/random/uuid)
device_id=$(tr '[:upper:]' '[:lower:]' <<<"$device_id")
call POST /devices 201 "{\"id\":\"$device_id\",\"name\":\"smoke\",\"platform\":\"cli\"}" "$access" > /dev/null

libs=$(call GET /libraries 200 "" "$access")
[[ $(jq -r '.libraries[0].id' <<<"$libs") == "$library_id" ]] || fail "default library not listed: $libs"
[[ $(jq -r '.libraries[0].role' <<<"$libs") == "owner" ]] || fail "caller is not the library owner: $libs"

proto=$(call GET /meta/protocol 200)
[[ $(jq -r '.libraries[0].root_hash' <<<"$libs") == $(jq -r .empty_directory_hash <<<"$proto") ]] \
  || fail "new library's root hash isn't the empty-directory hash"

echo "smoke test passed against $BASE"
