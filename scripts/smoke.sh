#!/usr/bin/env bash
# Smoke-tests a running server end to end: health, readiness, register,
# login, device registration, the default library, content upload and
# download (including a 20 MiB file), a sync round trip (folder, file, new
# version, sync plan, events, tree), and the browser features: cookie
# sessions and download links, chunked versions, push tokens, folder sizes,
# tags, search, shared libraries, accounts and, given an admin,
# administration and invitations; on a server with email, signing up by
# email and sign-in codes.
#
#   scripts/smoke.sh [base-url]     (default: http://localhost:${APP_PORT:-8080})
#
# SMOKE_ADMIN_EMAIL and SMOKE_ADMIN_PASSWORD name an admin account (make one
# with gosync-admin invite -admin). With them, it also checks the admin API.
# A server whose sign-up is by invitation (the default) needs them: the
# test's accounts are invited.
#
# With SMOKE_INDEXER=true, it also checks search inside files: set it where
# an indexer with pdftotext reads this server's content (docker compose
# runs one). SMOKE_INDEXER=text skips the PDF, for an indexer without
# pdftotext. It waits up to a minute for the indexer.
#
# On a server with email, it reads what the server sent from Mailpit
# (SMOKE_MAILPIT_URL, e.g. http://localhost:8025, with docker compose
# --profile mail) or from the server's MAIL_DIR (SMOKE_MAIL_DIR). Without
# either it skips what needs the mail, and can't sign in where every
# sign-in needs a code. Its addresses are @example.com, which takes no mail.
#
# Needs curl and jq.
set -euo pipefail

BASE="${1:-http://localhost:${APP_PORT:-8080}}"
API="$BASE/api/v1"
WORK="$(mktemp -d)"
trap 'rm -rf -- "$WORK"' EXIT
BODY_FILE="$WORK/body"
HEADER_FILE="$WORK/headers"

if command -v sha256sum > /dev/null; then sha() { sha256sum "$1" | cut -d' ' -f1; }
else sha() { shasum -a 256 "$1" | cut -d' ' -f1; }; fi

fail() { echo "FAIL: $*" >&2; exit 1; }

# send CURL_ARGS... -> prints the status, with the body in BODY_FILE and
# the headers in HEADER_FILE. Over a rate limit (signing in is limited per
# address, PROTOCOL.md §8), it waits as long as Retry-After says and tries
# again, unless retry=0.
send() {
  local got wait tries=0
  while :; do
    got=$(curl -sS -D "$HEADER_FILE" -o "$BODY_FILE" -w '%{http_code}' "$@") || return 1
    if [[ $got == 429 && ${retry:-1} != 0 ]] && (( tries++ < 3 )); then
      wait=$(sed -n 's/^[Rr]etry-[Aa]fter: *\([0-9]*\).*/\1/p' "$HEADER_FILE" | head -n 1)
      sleep "${wait:-5}"
      continue
    fi
    echo "$got"
    return 0
  done
}

# call METHOD PATH EXPECTED_STATUS [JSON_BODY] [TOKEN] -> prints the body
call() {
  local method=$1 path=$2 want=$3 body=${4:-} token=${5:-}
  local args=(-X "$method" "$API$path" -H 'Content-Type: application/json')
  if [[ -n $body ]]; then args+=(--data "$body"); fi
  if [[ -n $token ]]; then args+=(-H "Authorization: Bearer $token"); fi
  if [[ -n ${DEVICE:-} ]]; then args+=(-H "X-Device-ID: $DEVICE"); fi
  local got retry=1
  if [[ $want == 429 ]]; then retry=0; fi
  got=$(retry=$retry send "${args[@]}") || fail "$method $path: request failed"
  [[ $got == "$want" ]] || fail "$method $path: status $got, want $want: $(cat "$BODY_FILE")"
  cat "$BODY_FILE"
}

have_mail() { [[ -n ${SMOKE_MAIL_DIR:-} || -n ${SMOKE_MAILPIT_URL:-} ]]; }

# mail_to ADDRESS -> prints the newest email to ADDRESS: its subject, a
# blank line, and its text.
mail_to() {
  local to=$1 file id
  if [[ -n ${SMOKE_MAIL_DIR:-} ]]; then
    file=$(grep -lxF "To: $to" "$SMOKE_MAIL_DIR"/*.txt 2>/dev/null | sort | tail -n 1) || true
    [[ -n $file ]] || fail "no email to $to in $SMOKE_MAIL_DIR"
    sed -n 's/^Subject: //p' "$file" | head -n 1
    echo
    sed '1,/^$/d' "$file"
  elif [[ -n ${SMOKE_MAILPIT_URL:-} ]]; then
    id=$(curl -fsS --get --data-urlencode "query=to:$to" --data limit=1 "$SMOKE_MAILPIT_URL/api/v1/search" |
      jq -r '.messages[0].ID // empty') || fail "searching Mailpit at $SMOKE_MAILPIT_URL"
    [[ -n $id ]] || fail "no email to $to in Mailpit"
    curl -fsS "$SMOKE_MAILPIT_URL/api/v1/message/$id" | jq -r '.Subject, "", .Text' | tr -d '\r'
  else
    fail "reading the server's email needs SMOKE_MAILPIT_URL or SMOKE_MAIL_DIR"
  fi
}

# mailed_code ADDRESS -> the sign-in code in the newest email to ADDRESS.
mailed_code() {
  local subject
  # Read it all before taking the first line, so mail_to isn't cut off mid-write.
  subject=$(mail_to "$1") || exit 1
  subject=${subject%%$'\n'*}
  grep -o '[0-9]\{6\}$' <<<"$subject" || fail "no sign-in code in the email to $1: $subject"
}

# sign_in EMAIL [PASSWORD] -> prints the tokens. Where the account needs
# one, it answers with the code emailed to it (PROTOCOL.md §18.6).
sign_in() {
  local got
  got=$(send -X POST "$API/auth/login" -H 'Content-Type: application/json' \
    --data "$(jq -nc --arg e "$1" --arg p "${2:-$password}" '{email: $e, password: $p}')") || fail "login: request failed"
  case $got in
    200) cat "$BODY_FILE" ;;
    202)
      local challenge code
      challenge=$(jq -r .challenge "$BODY_FILE")
      code=$(mailed_code "$1") || exit 1
      call POST /auth/login/code 200 "$(jq -nc --arg c "$challenge" --arg k "$code" '{challenge: $c, code: $k}')" ;;
    *) fail "login as $1: status $got: $(cat "$BODY_FILE")" ;;
  esac
}

curl -fsS "$BASE/health" > /dev/null || fail "/health"
curl -fsS "$BASE/ready" > /dev/null || fail "/ready (database unreachable?)"

password="smoke-test-password"
meta=$(call GET /meta/protocol 200)
open=$(jq -r .open_registration <<<"$meta")
email_on=$(jq -r '.email // false' <<<"$meta")
codes_required=$(jq -r '.two_factor_required // false' <<<"$meta")
if [[ $codes_required == true ]] && ! have_mail; then
  fail "every sign-in needs an emailed code on this server: set SMOKE_MAILPIT_URL or SMOKE_MAIL_DIR to read them"
fi
admin=
if [[ -n ${SMOKE_ADMIN_EMAIL:-} && -n ${SMOKE_ADMIN_PASSWORD:-} ]]; then
  admin=$(jq -r .access_token <<<"$(sign_in "$SMOKE_ADMIN_EMAIL" "$SMOKE_ADMIN_PASSWORD")")
  [[ $(jq -r .role <<<"$(call GET /account 200 "" "$admin")") == admin ]] || fail "$SMOKE_ADMIN_EMAIL isn't an admin"
fi
walk_in="{\"email\":\"walk-in@example.com\",\"password\":\"$password\",\"name\":\"Walk-in\"}"
if [[ $open != true ]]; then
  [[ -n $admin ]] || fail "signing up needs an invitation on this server: set SMOKE_ADMIN_EMAIL and SMOKE_ADMIN_PASSWORD to an admin's (make one with gosync-admin invite -admin)"
  # (PROTOCOL.md §18.4)
  [[ $(jq -r .code <<<"$(call POST /auth/register 403 "$walk_in")") == registration_closed ]] || fail "walk-in sign-up wasn't refused"
elif [[ $email_on == true ]]; then
  [[ -n $admin ]] || have_mail || fail "signing up here is from an emailed link: set SMOKE_ADMIN_EMAIL and SMOKE_ADMIN_PASSWORD, or SMOKE_MAILPIT_URL or SMOKE_MAIL_DIR"
  # (§18.5)
  [[ $(jq -r .code <<<"$(call POST /auth/register 403 "$walk_in")") == email_link_required ]] || fail "sign-up without the emailed link wasn't refused"
fi

# new_account EMAIL NAME: signs up, from an invitation unless sign-up is
# open and without email: the admin's, or one emailed to the address;
# prints the registration.
new_account() {
  local body token
  body=$(jq -nc --arg e "$1" --arg p "$password" --arg n "$2" '{email: $e, password: $p, name: $n}')
  if [[ $open != true || $email_on == true ]]; then
    if [[ -n $admin ]]; then
      token=$(jq -r .token <<<"$(call POST /admin/invitations 201 "$(jq -nc --arg e "$1" '{email: $e}')" "$admin")")
    else
      call POST /auth/signup 202 "$(jq -nc --arg e "$1" '{email: $e}')" > /dev/null
      token=$(mail_to "$1" | sed -n 's|.*/#/invite/\([A-Za-z0-9_-]*\).*|\1|p' | tail -n 1) || exit 1
      [[ -n $token ]] || fail "no sign-up link in the email to $1"
    fi
    body=$(jq -c --arg i "$token" '. + {invitation: $i}' <<<"$body")
  fi
  call POST /auth/register 201 "$body"
}

email="smoke-$(date +%s)-$RANDOM@example.com"
reg=$(new_account "$email" "Smoke Test")
library_id=$(jq -r .default_library_id <<<"$reg")

tokens=$(sign_in "$email")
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
# The server refuses versions of one file from one device closer together
# than this (PROTOCOL.md §13.6); pace waits it out.
min_interval_ms=$(jq -r .min_version_interval_ms <<<"$proto")
pace() { sleep "$(awk "BEGIN { print ($min_interval_ms + 150) / 1000 }")"; }

# ── Phase 2: content ──
# upload FILE EXPECTED_STATUS -> prints the body
upload() {
  local file=$1 want=$2 hash got
  hash=$(sha "$file")
  got=$(curl -sS -o "$BODY_FILE" -w '%{http_code}' -X PUT "$API$lib/blobs/$hash" \
    -H 'Content-Type: application/octet-stream' -H "Authorization: Bearer $access" \
    --data-binary "@$file") || fail "upload $file: request failed"
  [[ $got == "$want" ]] || fail "upload $file: status $got, want $want: $(cat "$BODY_FILE")"
  cat "$BODY_FILE"
}
# download PATH EXPECTED_STATUS OUT [curl args...]
download() {
  local path=$1 want=$2 out=$3 got
  shift 3
  got=$(curl -sS -o "$out" -w '%{http_code}' "$API$lib$path" -H "Authorization: Bearer $access" "$@") \
    || fail "GET $path: request failed"
  [[ $got == "$want" ]] || fail "GET $path: status $got, want $want: $(cat "$out")"
}

printf 'one' > "$WORK/one"
printf 'two' > "$WORK/two"
head -c $((20 << 20)) /dev/urandom > "$WORK/big"
hash1=$(sha "$WORK/one")
hash2=$(sha "$WORK/two")
hash_big=$(sha "$WORK/big")

missing=$(call POST "$lib/blobs/missing" 200 "{\"hashes\":[\"$hash1\",\"$hash2\"]}" "$access")
[[ $(jq -r '.missing | length' <<<"$missing") == 2 ]] || fail "new library should be missing both hashes: $missing"
upload "$WORK/one" 201 > /dev/null
upload "$WORK/one" 200 > /dev/null
upload "$WORK/big" 201 > /dev/null
missing=$(call POST "$lib/blobs/missing" 200 "{\"hashes\":[\"$hash1\",\"$hash2\"]}" "$access")
[[ $(jq -r '.missing | join(",")' <<<"$missing") == "$hash2" ]] || fail "only the second hash should be missing: $missing"

dir_id=$(new_id)
call POST "$lib/directories" 201 "{\"id\":\"$dir_id\",\"parent_id\":\"$root_id\",\"name\":\"Smoke\"}" "$access" > /dev/null

file_id=$(new_id)
v1=$(new_id)
call POST "$lib/files" 201 "{\"id\":\"$file_id\",\"parent_id\":\"$dir_id\",\"name\":\"hello.txt\",\"version\":{\"id\":\"$v1\",\"size\":3,\"content_hash\":\"$hash1\",\"mtime\":\"$now\"}}" "$access" > /dev/null

v2=$(new_id)
v2_body="{\"id\":\"$v2\",\"size\":3,\"content_hash\":\"$hash2\",\"mtime\":\"$now\",\"parent_version_ids\":[\"$v1\"]}"
pace
err=$(call POST "$lib/files/$file_id/versions" 409 "$v2_body" "$access")
[[ $(jq -r .code <<<"$err") == content_missing ]] || fail "a version needs its content uploaded first: $err"
upload "$WORK/two" 201 > /dev/null
pace
ver=$(call POST "$lib/files/$file_id/versions" 201 "$v2_body" "$access")
[[ $(jq -r '.file.heads | length' <<<"$ver") == 1 ]] || fail "new version should replace its parent as the only head: $ver"
[[ $(jq -r .seq <<<"$ver") == 3 ]] || fail "expected the third event in the library: $ver"

download "/files/$file_id/content" 200 "$WORK/got"
[[ $(cat "$WORK/got") == two ]] || fail "file content: got $(cat "$WORK/got"), want two"
download "/files/$file_id/versions/$v1/content" 200 "$WORK/got"
[[ $(cat "$WORK/got") == one ]] || fail "first version's content: got $(cat "$WORK/got"), want one"
download "/files/$file_id/content" 206 "$WORK/got" -H 'Range: bytes=1-'
[[ $(cat "$WORK/got") == wo ]] || fail "ranged download: got $(cat "$WORK/got"), want wo"

big_id=$(new_id)
call POST "$lib/files" 201 "{\"id\":\"$big_id\",\"parent_id\":\"$dir_id\",\"name\":\"big.bin\",\"version\":{\"id\":\"$(new_id)\",\"size\":$((20 << 20)),\"content_hash\":\"$hash_big\",\"mtime\":\"$now\"}}" "$access" > /dev/null
download "/files/$big_id/content" 200 "$WORK/got"
[[ $(sha "$WORK/got") == "$hash_big" ]] || fail "20 MiB download doesn't match the upload"

libs=$(call GET /libraries 200 "" "$access")
[[ $(jq -r '.libraries[0].bytes_used' <<<"$libs") == $((6 + (20 << 20))) ]] || fail "bytes_used should count each content once: $libs"

plan=$(call POST "$lib/sync/plan" 200 "{\"cursor_seq\":0,\"root_hash\":\"$empty_hash\"}" "$access")
[[ $(jq -r .mode <<<"$plan") == events ]] || fail "fresh client should replay events: $plan"
root_hash=$(jq -r .root_hash <<<"$plan")
[[ $root_hash != "$empty_hash" ]] || fail "root hash didn't change after writes"

events=$(call GET "$lib/sync/events?after=0" 200 "" "$access")
[[ $(jq -r '[.events[].type] | join(",")' <<<"$events") == "dir_created,file_created,version_created,file_created" ]] \
  || fail "unexpected event log: $events"

tree=$(call POST "$lib/sync/tree" 200 "{\"directories\":[{\"id\":\"$root_id\"}]}" "$access")
[[ $(jq -r '.directories[0].hash' <<<"$tree") == "$root_hash" ]] || fail "tree root hash differs from plan: $tree"

plan=$(call POST "$lib/sync/plan" 200 "{\"cursor_seq\":4,\"root_hash\":\"$root_hash\"}" "$access")
[[ $(jq -r .mode <<<"$plan") == up_to_date ]] || fail "caught-up client should be up to date: $plan"

# ── Phase 3: browser sessions and download links ──
# A browser session: the refresh token travels only in the cookie.
headers=$HEADER_FILE
cookie_of() { sed -n 's/^[Ss]et-[Cc]ookie: gosync_refresh=\([^;]*\);.*/\1/p' "$headers" | tr -d '\r'; }
code=$(send -X POST "$API/auth/login" -H 'Content-Type: application/json' \
  --data "{\"email\":\"$email\",\"password\":\"$password\",\"refresh_in_cookie\":true}")
if [[ $code == 202 ]]; then # every sign-in needs a code here; the cookie comes with the code
  challenge=$(jq -r .challenge "$BODY_FILE")
  sign_code=$(mailed_code "$email") || exit 1
  code=$(send -X POST "$API/auth/login/code" -H 'Content-Type: application/json' \
    --data "$(jq -nc --arg c "$challenge" --arg k "$sign_code" '{challenge: $c, code: $k, refresh_in_cookie: true}')")
fi
[[ $code == 200 ]] || fail "cookie login: status $code: $(cat "$BODY_FILE")"
[[ $(jq -r '.refresh_token // "absent"' "$BODY_FILE") == absent ]] || fail "cookie login returned a refresh token in the body"
grep -qi '^set-cookie: gosync_refresh=.*HttpOnly' "$headers" || fail "session cookie isn't HttpOnly: $(cat "$headers")"
session=$(cookie_of)
[[ -n $session ]] || fail "no session cookie"
code=$(curl -sS -D "$headers" -o "$BODY_FILE" -w '%{http_code}' -X POST "$API/auth/refresh" -H 'Content-Type: application/json' \
  -H "Cookie: gosync_refresh=$session" --data '{}')
[[ $code == 200 ]] || fail "cookie refresh: status $code: $(cat "$BODY_FILE")"
[[ -n $(cookie_of) && $(cookie_of) != "$session" ]] || fail "cookie refresh didn't rotate the session"
web_access=$(jq -r .access_token "$BODY_FILE")

# A download link works without an Authorization header.
link=$(call POST "$lib/files/$file_id/versions/$v2/download-link" 200 "" "$web_access")
url=$(jq -r .url <<<"$link")
[[ $url == /api/v1/downloads/* ]] || fail "unexpected download link: $link"
code=$(curl -sS -D "$headers" -o "$WORK/got" -w '%{http_code}' "$BASE$url")
[[ $code == 200 && $(cat "$WORK/got") == two ]] || fail "download link: status $code, body $(cat "$WORK/got")"
grep -qi '^referrer-policy: no-referrer' "$headers" || fail "download link response lacks Referrer-Policy"

# Stars are per user and need no device: star the folder and the file,
# list them, then unstar one.
DEVICE= call PUT "$lib/directories/$dir_id/star" 204 "" "$web_access" > /dev/null
DEVICE= call PUT "$lib/files/$file_id/star" 204 "" "$web_access" > /dev/null
stars=$(call GET "/stars?library_id=$library_id" 200 "" "$web_access")
[[ $(jq -r '[.stars[] | .type] | join(",")' <<<"$stars") == file,directory ]] || fail "unexpected stars: $stars"
[[ $(jq -r '.stars[0].path[0].id' <<<"$stars") == "$root_id" ]] || fail "star path doesn't start at the root: $stars"
DEVICE= call DELETE "$lib/files/$file_id/star" 204 "" "$web_access" > /dev/null
[[ $(call GET /stars 200 "" "$web_access" | jq '.stars | length') == 1 ]] || fail "unstar didn't stick"

# ── Phase 4: chunked versions, squashing, version pacing ──
[[ $(jq -r .chunk_scheme <<<"$proto") == gosync-fastcdc-v1 ]] || fail "unexpected chunk scheme: $proto"
# A 6 MiB file as three chunks (real clients cut with FastCDC; the server
# only checks that the chunks exist and add up).
head -c $((6 << 20)) /dev/urandom > "$WORK/chunked"
# slice FILE SKIP_MIB COUNT_MIB OUT (dd, not tail | head: under pipefail a
# reader that stops early kills the script with SIGPIPE)
slice() { dd if="$1" of="$4" bs=1048576 skip="$2" count="$3" 2> /dev/null; }
slice "$WORK/chunked" 0 2 "$WORK/c0"
slice "$WORK/chunked" 2 3 "$WORK/c1"
slice "$WORK/chunked" 5 1 "$WORK/c2"
chunks="["
for c in c0 c1 c2; do
  upload "$WORK/$c" 201 > /dev/null
  chunks+="{\"hash\":\"$(sha "$WORK/$c")\",\"size\":$(wc -c < "$WORK/$c" | tr -d ' ')},"
done
chunks="${chunks%,}]"
chunked_id=$(new_id)
c1v=$(new_id)
call POST "$lib/files" 201 "{\"id\":\"$chunked_id\",\"parent_id\":\"$dir_id\",\"name\":\"chunked.bin\",\"version\":{\"id\":\"$c1v\",\"size\":$((6 << 20)),\"content_hash\":\"$(sha "$WORK/chunked")\",\"mtime\":\"$now\",\"chunks\":$chunks}}" "$access" > /dev/null
list=$(call GET "$lib/files/$chunked_id/versions/$c1v/chunks" 200 "" "$access")
[[ $(jq -r '[.chunks[].offset] | join(",")' <<<"$list") == "0,$((2 << 20)),$((5 << 20))" ]] || fail "unexpected chunk list: $list"
download "/files/$chunked_id/content" 200 "$WORK/got"
[[ $(sha "$WORK/got") == "$(sha "$WORK/chunked")" ]] || fail "chunked download doesn't match the upload"
download "/files/$chunked_id/content" 206 "$WORK/got" -H "Range: bytes=$(((2 << 20) - 2))-$(((2 << 20) + 1))"
dd if="$WORK/chunked" of="$WORK/want" bs=1 skip=$(((2 << 20) - 2)) count=4 2> /dev/null
cmp -s "$WORK/got" "$WORK/want" \
  || fail "ranged download across a chunk boundary is wrong"
download "/blobs/$(sha "$WORK/c1")" 200 "$WORK/got"
[[ $(sha "$WORK/got") == "$(sha "$WORK/c1")" ]] || fail "chunk download doesn't match"

# Too soon after the last version: 429 with when to retry.
printf 'edited' > "$WORK/edited"
upload "$WORK/edited" 201 > /dev/null
c2v=$(new_id)
edit_body="{\"id\":\"$c2v\",\"size\":6,\"content_hash\":\"$(sha "$WORK/edited")\",\"mtime\":\"$now\",\"parent_version_ids\":[\"$c1v\"],\"squash\":true}"
if (( min_interval_ms > 0 )); then
  err=$(call POST "$lib/files/$chunked_id/versions" 429 "$edit_body" "$access")
  [[ $(jq -r .details.reason <<<"$err") == version_rate ]] || fail "expected the version-rate limit: $err"
  pace
fi
# Squashing replaces the device's own recent version instead of adding one.
ver=$(call POST "$lib/files/$chunked_id/versions" 201 "$edit_body" "$access")
[[ $(jq -r .squashed_version_id <<<"$ver") == "$c1v" ]] || fail "version wasn't squashed: $ver"
hist=$(call GET "$lib/files/$chunked_id/versions" 200 "" "$access")
[[ $(jq -r '[.versions[].id] | join(",")' <<<"$hist") == "$c2v" ]] || fail "history should hold only the new version: $hist"
err=$(call GET "$lib/files/$chunked_id/versions/$c1v/content" 410 "" "$access")
[[ $(jq -r .details.squashed_into <<<"$err") == "$c2v" ]] || fail "squashed version should point at its replacement: $err"

# ── Phase 5b: push tokens ──
# Stored whether or not the server has APNs configured (PROTOCOL.md §15).
push_token=$(printf '%064x' "$RANDOM")
DEVICE= call PUT "/devices/$device_id/push-tokens/fileprovider" 204 \
  "{\"token\":\"$push_token\",\"environment\":\"sandbox\"}" "$access" > /dev/null
DEVICE= call PUT "/devices/$device_id/push-tokens/app" 400 \
  "{\"token\":\"not-hex\",\"environment\":\"sandbox\"}" "$access" > /dev/null
DEVICE= call DELETE "/devices/$device_id/push-tokens/fileprovider" 204 "" "$access" > /dev/null

# ── Phase 6: folder sizes and shared libraries ──
# A folder's size totals its files' newest heads and its subfolders
# (PROTOCOL.md §17).
dir=$(call GET "$lib/directories/$dir_id" 200 "" "$access")
kids=$(call GET "$lib/directories/$dir_id/children" 200 "" "$access")
want_size=$(jq '[.entries[] | if .type == "file" then (.file.heads | max_by(.seq) | .size) else .directory.size end] | add // 0' <<<"$kids")
[[ $(jq .size <<<"$dir") == "$want_size" ]] || fail "folder size $(jq .size <<<"$dir"), its entries add up to $want_size"
info=$(call GET "$lib" 200 "" "$access")
(( $(jq .size <<<"$info") >= want_size && $(jq .file_count <<<"$info") > 0 )) || fail "library size missing: $info"

# Tags (§19): tagging emits file_tagged and leaves the Merkle hash alone. A
# new tag takes the library's spelling, and the library suggests the tags
# in use.
tagged=$(call PATCH "$lib/files/$file_id/tags" 200 '{"add":["Smoke"," smoke ","Q3"]}' "$access")
[[ $(jq -c .file.tags <<<"$tagged") == '["Smoke","Q3"]' ]] || fail "unexpected file tags: $tagged"
events=$(call GET "$lib/sync/events?after=$(jq .head_seq <<<"$info")" 200 "" "$access")
[[ $(jq -r '[.events[].type] | join(",")' <<<"$events") == file_tagged ]] || fail "tagging didn't emit file_tagged: $events"
after=$(call GET "$lib" 200 "" "$access")
[[ $(jq -r .root_hash <<<"$after") == "$(jq -r .root_hash <<<"$info")" ]] || fail "tagging changed the root hash"
tagged=$(call PATCH "$lib/directories/$dir_id/tags" 200 '{"add":["smoke"]}' "$access")
[[ $(jq -c .directory.tags <<<"$tagged") == '["Smoke"]' ]] || fail "a new tag didn't take the library's spelling: $tagged"
in_use=$(call GET "$lib/item-tags" 200 "" "$access")
[[ $(jq -c '.tags[0]' <<<"$in_use") == '{"name":"Smoke","count":2}' ]] || fail "unexpected tags in use: $in_use"
tagged=$(call PATCH "$lib/files/$file_id/tags" 200 '{"remove":["q3"]}' "$access")
[[ $(jq -c .file.tags <<<"$tagged") == '["Smoke"]' ]] || fail "removing a tag: $tagged"

# Search (§20): by name, by tag and type, with where each item is. A word
# of under 3 characters can't use the name index, so it's refused.
found=$(call GET "/search?q=HELLO" 200 "" "$access")
[[ $(jq -c '[.results[] | "\(.type) \([.path[].name] | join("/"))/\(.file.name)"]' <<<"$found") == '["file /Smoke/hello.txt"]' ]] \
  || fail "searching by name: $found"
found=$(call GET "/search?tag=smoke&type=text&library_id=$library_id" 200 "" "$access")
[[ $(jq -r '.results[0].file.id' <<<"$found") == "$file_id" && $(jq '.results | length' <<<"$found") == 1 ]] \
  || fail "searching by tag and type: $found"
found=$(call GET "/search?q=smo&type=folder" 200 "" "$access")
[[ $(jq -r '.results[0].directory.id' <<<"$found") == "$dir_id" ]] || fail "searching for a folder: $found"
call GET "/search?q=he" 400 "" "$access" > /dev/null

# Search inside files (§20.3): a text file and a PDF, once the indexer has
# read them, with a snippet of the text.
# make_pdf TEXT OUT: a one-page PDF showing TEXT.
make_pdf() {
  local text=$1 out=$2 stream i o offsets=()
  stream="BT /F1 24 Tf 72 720 Td ($text) Tj ET"
  local objs=(
    "<< /Type /Catalog /Pages 2 0 R >>"
    "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"
    "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>"
    "<< /Length ${#stream} >>"$'\n'"stream"$'\n'"$stream"$'\n'"endstream"
    "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"
  )
  printf '%%PDF-1.4\n' > "$out"
  for i in "${!objs[@]}"; do
    offsets+=("$(($(wc -c < "$out")))")
    printf '%d 0 obj\n%s\nendobj\n' $((i + 1)) "${objs[$i]}" >> "$out"
  done
  local xref=$(($(wc -c < "$out")))
  {
    printf 'xref\n0 %d\n0000000000 65535 f \n' $((${#objs[@]} + 1))
    for o in "${offsets[@]}"; do printf '%010d 00000 n \n' "$o"; done
    printf 'trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n' $((${#objs[@]} + 1)) "$xref"
  } >> "$out"
}
if [[ ${SMOKE_INDEXER:-} == true || ${SMOKE_INDEXER:-} == text ]]; then
  word="smk$(date +%s)$RANDOM"
  printf 'Minutes: the %s review is on Thursday.\n' "$word" > "$WORK/minutes"
  make_pdf "A letter about the $word plan" "$WORK/letter"
  files=(minutes:minutes.txt) want='["minutes.txt content"]'
  if [[ $SMOKE_INDEXER == true ]]; then files+=(letter:letter.pdf) want='["letter.pdf content","minutes.txt content"]'; fi
  for f in "${files[@]}"; do
    upload "$WORK/${f%%:*}" 201 > /dev/null
    call POST "$lib/files" 201 "{\"id\":\"$(new_id)\",\"parent_id\":\"$dir_id\",\"name\":\"${f#*:}\",\"version\":{\"id\":\"$(new_id)\",\"size\":$(($(wc -c < "$WORK/${f%%:*}"))),\"content_hash\":\"$(sha "$WORK/${f%%:*}")\",\"mtime\":\"$now\"}}" "$access" > /dev/null
  done
  for _ in $(seq 1 60); do
    found=$(call GET "/search?q=$word" 200 "" "$access")
    [[ $(jq '.results | length' <<<"$found") == "${#files[@]}" ]] && break
    sleep 1
  done
  [[ $(jq -c '[.results[] | "\(.file.name) \(.match)"] | sort' <<<"$found") == "$want" ]] \
    || fail "searching inside files (is an indexer running, with pdftotext unless SMOKE_INDEXER=text?): $found"
  [[ $(jq -r '.results[] | select(.file.name == "minutes.txt") | .snippet' <<<"$found") == "Minutes: the $word review is on Thursday." ]] \
    || fail "unexpected snippet: $found"
  if [[ $SMOKE_INDEXER == true ]]; then
    [[ $(jq -r '.results[] | select(.file.name == "letter.pdf") | .snippet' <<<"$found") == "A letter about the $word plan" ]] \
      || fail "unexpected snippet of the PDF: $found"
  fi
  found=$(call GET "/search?q=${word:0:8}+thursday&content=false" 200 "" "$access")
  [[ $(jq '.results | length' <<<"$found") == 0 ]] || fail "content=false still searched inside files: $found"
else
  echo "content search checks skipped: set SMOKE_INDEXER=true (or text) where an indexer reads this server's content"
fi

# Share a new library with a second account as a reader (§16).
email2="smoke2-$(date +%s)-$RANDOM@example.com"
DEVICE= new_account "$email2" "Smoke Reader" > /dev/null
access2=$(jq -r .access_token <<<"$(sign_in "$email2")")
shared=$(DEVICE= call POST /libraries 201 '{"name":"Smoke shared"}' "$access")
shared_id=$(jq -r .id <<<"$shared")
shared_root=$(jq -r .root_directory_id <<<"$shared")
DEVICE= call POST "/libraries/$shared_id/members" 201 "{\"email\":\"$email2\",\"role\":\"reader\"}" "$access" > /dev/null
DEVICE= call PATCH "/libraries/$shared_id/tags" 200 '{"add":["Family"]}' "$access" > /dev/null
seen=$(DEVICE= call GET /libraries 200 "" "$access2")
[[ $(jq -r --arg id "$shared_id" '.libraries[] | select(.id == $id) | "\(.role) \(.tags | join(","))"' <<<"$seen") == "reader Family" ]] \
  || fail "the reader doesn't see the shared library and its tags: $seen"
DEVICE= call PATCH "/libraries/$shared_id/tags" 403 '{"add":["Mine"]}' "$access2" > /dev/null
found=$(DEVICE= call GET "/search?q=hello" 200 "" "$access2")
[[ $(jq '.results | length' <<<"$found") == 0 ]] || fail "search found another account's file: $found"
DEVICE= call POST "/libraries/$shared_id/directories" 403 \
  "{\"id\":\"$(new_id)\",\"parent_id\":\"$shared_root\",\"name\":\"nope\"}" "$access2" > /dev/null
members=$(DEVICE= call GET "/libraries/$shared_id/members" 200 "" "$access2")
[[ $(jq '.members | length' <<<"$members") == 2 ]] || fail "expected two members: $members"
reader_id=$(jq -r '.members[] | select(.role == "reader") | .user.id' <<<"$members")
DEVICE= call DELETE "/libraries/$shared_id/members/$reader_id" 204 "" "$access" > /dev/null
DEVICE= call GET "/libraries/$shared_id" 404 "" "$access2" > /dev/null
DEVICE= call DELETE "/libraries/$shared_id" 204 "" "$access" > /dev/null
DEVICE= call DELETE "/libraries/$library_id" 409 "" "$access" > /dev/null # the last one left

# ── Accounts and administration (§18) ──
acct=$(DEVICE= call GET /account 200 "" "$access")
[[ $(jq -r .role <<<"$acct") == user && $(jq -r .email <<<"$acct") == "$email" ]] || fail "account: $acct"
libs=$(DEVICE= call GET /libraries 200 "" "$access")
owned=$(jq '[.libraries[] | select(.role == "owner") | .bytes_used] | add' <<<"$libs")
[[ $(jq .used_bytes <<<"$acct") == "$owned" ]] || fail "used_bytes isn't the libraries' bytes_used, $owned: $acct"
DEVICE= call GET /admin/users 403 "" "$access" > /dev/null

if [[ -n $admin ]]; then
  found=$(DEVICE= call GET "/admin/users?q=$email" 200 "" "$admin")
  [[ $(jq .total <<<"$found") == 1 && $(jq .users[0].used_bytes <<<"$found") == "$owned" ]] || fail "admin user list: $found"
  user_id=$(jq -r .users[0].id <<<"$found")
  # A quota below what the account uses refuses its next upload.
  DEVICE= call PATCH "/admin/users/$user_id" 200 '{"quota_bytes":1}' "$admin" > /dev/null
  printf 'over quota' > "$WORK/over"
  [[ $(jq -r .details.scope <<<"$(upload "$WORK/over" 403)") == owner ]] || fail "upload over the account quota"
  DEVICE= call PATCH "/admin/users/$user_id" 200 '{"quota_bytes":null}' "$admin" > /dev/null
  # Library metadata, never files.
  meta=$(DEVICE= call GET "/admin/libraries/$library_id" 200 "" "$admin")
  [[ $(jq -r .owner.email <<<"$meta") == "$email" && $(jq '.members | length' <<<"$meta") == 1 ]] || fail "library metadata: $meta"
  DEVICE= call GET "$lib" 404 "" "$admin" > /dev/null
  # Disabling ends access at once; deleting removes the account.
  user2_id=$(jq -r .users[0].id <<<"$(DEVICE= call GET "/admin/users?q=$email2" 200 "" "$admin")")
  DEVICE= call PATCH "/admin/users/$user2_id" 200 '{"disabled":true}' "$admin" > /dev/null
  DEVICE= call GET /account 403 "" "$access2" > /dev/null
  call POST /auth/login 403 "{\"email\":\"$email2\",\"password\":\"$password\"}" > /dev/null
  deleted=$(DEVICE= call DELETE "/admin/users/$user2_id" 200 "" "$admin")
  [[ $(jq .deleted_libraries <<<"$deleted") == 1 ]] || fail "deleting the second account: $deleted"
  DEVICE= call DELETE "/admin/users/$user_id" 200 "" "$admin" > /dev/null
  DEVICE= call GET /account 401 "" "$access" > /dev/null
  # Invitations (§18.4): inviting again replaces the link; withdrawing ends it.
  email3="smoke3-$(date +%s)-$RANDOM@example.com"
  first=$(DEVICE= call POST /admin/invitations 201 "{\"email\":\"$email3\",\"role\":\"admin\",\"quota_bytes\":1000}" "$admin")
  [[ $(jq -r .invitation.role <<<"$first") == admin && $(jq .invitation.quota_bytes <<<"$first") == 1000 ]] || fail "invitation: $first"
  second=$(DEVICE= call POST /admin/invitations 201 "{\"email\":\"$email3\"}" "$admin")
  call POST /auth/invitation 404 "{\"invitation\":\"$(jq -r .token <<<"$first")\"}" > /dev/null
  listed=$(DEVICE= call GET "/admin/invitations?q=$email3" 200 "" "$admin")
  [[ $(jq .total <<<"$listed") == 1 && $(jq -r .invitations[0].role <<<"$listed") == user ]] || fail "invitations: $listed"
  DEVICE= call DELETE "/admin/invitations/$(jq -r .invitation.id <<<"$second")" 204 "" "$admin" > /dev/null
  call POST /auth/invitation 404 "{\"invitation\":\"$(jq -r .token <<<"$second")\"}" > /dev/null
  if [[ $email_on == true ]] && have_mail; then
    # Emailed, with the same link (§18.5).
    [[ $(jq .emailed <<<"$second") == true ]] || fail "invitation not emailed: $second"
    invitation_mail=$(mail_to "$email3") || exit 1
    grep -qF "/#/invite/$(jq -r .token <<<"$second")" <<<"$invitation_mail" || fail "the emailed invitation has another link"
  fi
  echo "admin checks passed"
fi

# ── Email (PROTOCOL.md §18.5–18.6) ──
if [[ $open != true ]]; then
  # Closed sign-up answers first, with email or without.
  [[ $(jq -r .code <<<"$(call POST /auth/signup 403 '{"email":"walk-in@example.com"}')") == registration_closed ]] \
    || fail "sign-up by email on a server whose sign-up is closed"
elif [[ $email_on != true ]]; then
  [[ $(jq -r .code <<<"$(call POST /auth/signup 409 '{"email":"walk-in@example.com"}')") == email_disabled ]] \
    || fail "sign-up by email on a server without email"
elif ! have_mail; then
  call POST /auth/signup 202 "{\"email\":\"smoke-walk-in-$RANDOM@example.com\"}" > /dev/null
  echo "email checks skipped: set SMOKE_MAILPIT_URL or SMOKE_MAIL_DIR to read the server's email"
fi
if [[ $email_on == true ]] && have_mail; then
  email4="smoke4-$(date +%s)-$RANDOM@example.com"
  DEVICE= new_account "$email4" "Smoke Mail" > /dev/null
  access4=$(jq -r .access_token <<<"$(sign_in "$email4")")
  # Sign-in codes: on with the password, then needed to sign in.
  DEVICE= call PATCH /account 403 '{"two_factor":true,"password":"not the password"}' "$access4" > /dev/null
  [[ $(jq .two_factor <<<"$(DEVICE= call PATCH /account 200 "{\"two_factor\":true,\"password\":\"$password\"}" "$access4")") == true ]] \
    || fail "turning sign-in codes on"
  challenge=$(jq -r .challenge <<<"$(call POST /auth/login 202 "{\"email\":\"$email4\",\"password\":\"$password\"}")")
  sign_code=$(mailed_code "$email4") || exit 1
  wrong=$([[ $sign_code == 000000 ]] && echo 111111 || echo 000000)
  [[ $(jq -r .details.reason <<<"$(call POST /auth/login/code 401 "{\"challenge\":\"$challenge\",\"code\":\"$wrong\"}")") == invalid_code ]] \
    || fail "a wrong sign-in code"
  call POST /auth/login/code 200 "{\"challenge\":\"$challenge\",\"code\":\"$sign_code\"}" > /dev/null
  call POST /auth/login/code 401 "{\"challenge\":\"$challenge\",\"code\":\"$sign_code\"}" > /dev/null
  if [[ $codes_required == true ]]; then
    DEVICE= call PATCH /account 409 "{\"two_factor\":false,\"password\":\"$password\"}" "$access4" > /dev/null
  else
    DEVICE= call PATCH /account 200 "{\"two_factor\":false,\"password\":\"$password\"}" "$access4" > /dev/null
    call POST /auth/login 200 "{\"email\":\"$email4\",\"password\":\"$password\"}" > /dev/null
  fi
  call POST /auth/verify-email 404 '{"token":"no-such-link"}' > /dev/null
  echo "email checks passed"
fi

echo "smoke test passed against $BASE"
