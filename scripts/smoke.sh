#!/usr/bin/env bash
# Smoke-tests a running server end to end: health, readiness, register,
# login, device registration, the default library, and a metadata sync
# round trip (folder, file, new version, sync plan, events, tree).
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
  if [[ -n ${DEVICE:-} ]]; then args+=(-H "X-Device-ID: $DEVICE"); fi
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

# ── Phase 1: metadata sync ──
DEVICE=$device_id
lib="/libraries/$library_id"
root_id=$(jq -r '.libraries[0].root_directory_id' <<<"$libs")
empty_hash=$(jq -r .empty_directory_hash <<<"$proto")
new_id() { tr '[:upper:]' '[:lower:]' <<<"$(uuidgen 2>/dev/null || cat /proc/sys/kernel/random/uuid)"; }
now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
hash1=$(printf 'one' | shasum -a 256 2>/dev/null | cut -d' ' -f1 || printf 'one' | sha256sum | cut -d' ' -f1)
hash2=$(printf 'two' | shasum -a 256 2>/dev/null | cut -d' ' -f1 || printf 'two' | sha256sum | cut -d' ' -f1)

dir_id=$(new_id)
call POST "$lib/directories" 201 "{\"id\":\"$dir_id\",\"parent_id\":\"$root_id\",\"name\":\"Smoke\"}" "$access" > /dev/null

file_id=$(new_id)
v1=$(new_id)
call POST "$lib/files" 201 "{\"id\":\"$file_id\",\"parent_id\":\"$dir_id\",\"name\":\"hello.txt\",\"version\":{\"id\":\"$v1\",\"size\":3,\"content_hash\":\"$hash1\",\"mtime\":\"$now\"}}" "$access" > /dev/null

v2=$(new_id)
ver=$(call POST "$lib/files/$file_id/versions" 201 "{\"id\":\"$v2\",\"size\":3,\"content_hash\":\"$hash2\",\"mtime\":\"$now\",\"parent_version_ids\":[\"$v1\"]}" "$access")
[[ $(jq -r '.file.heads | length' <<<"$ver") == 1 ]] || fail "new version should replace its parent as the only head: $ver"
[[ $(jq -r .seq <<<"$ver") == 3 ]] || fail "expected the third event in the library: $ver"

plan=$(call POST "$lib/sync/plan" 200 "{\"cursor_seq\":0,\"root_hash\":\"$empty_hash\"}" "$access")
[[ $(jq -r .mode <<<"$plan") == events ]] || fail "fresh client should replay events: $plan"
root_hash=$(jq -r .root_hash <<<"$plan")
[[ $root_hash != "$empty_hash" ]] || fail "root hash didn't change after writes"

events=$(call GET "$lib/sync/events?after=0" 200 "" "$access")
[[ $(jq -r '[.events[].type] | join(",")' <<<"$events") == "dir_created,file_created,version_created" ]] \
  || fail "unexpected event log: $events"

tree=$(call POST "$lib/sync/tree" 200 "{\"directories\":[{\"id\":\"$root_id\"}]}" "$access")
[[ $(jq -r '.directories[0].hash' <<<"$tree") == "$root_hash" ]] || fail "tree root hash differs from plan: $tree"

plan=$(call POST "$lib/sync/plan" 200 "{\"cursor_seq\":3,\"root_hash\":\"$root_hash\"}" "$access")
[[ $(jq -r .mode <<<"$plan") == up_to_date ]] || fail "caught-up client should be up to date: $plan"

echo "smoke test passed against $BASE"
