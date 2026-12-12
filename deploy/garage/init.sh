#!/bin/sh
# Prepares the Garage of the compose "garage" profile for gosync, through
# its admin API: gives the node its storage role, imports the S3 key in
# S3_ACCESS_KEY_ID / S3_SECRET_ACCESS_KEY, creates every bucket named in
# S3_BUCKET and S3_READONLY_BUCKETS (comma-separated) and lets the key use
# them. Safe to run on every start: it skips what is already done.
#
# Runs in a plain alpine container (busybox sh and wget); the Garage image
# has no shell.
set -eu

fail() { echo "garage-init: $*" >&2; exit 1; }

[ -n "${GARAGE_ADMIN_TOKEN:-}" ] || fail "set GARAGE_ADMIN_TOKEN in .env (e.g. openssl rand -hex 32)"
[ -n "${S3_BUCKET:-}" ] || fail "set S3_BUCKET in .env"
echo "${S3_ACCESS_KEY_ID:-}" | grep -Eq '^GK[0-9a-f]{24}$' ||
  fail "S3_ACCESS_KEY_ID must be GK and 24 lowercase hex characters, e.g. echo GK\$(openssl rand -hex 12)"
echo "${S3_SECRET_ACCESS_KEY:-}" | grep -Eq '^[0-9a-f]{64}$' ||
  fail "S3_SECRET_ACCESS_KEY must be 64 lowercase hex characters, e.g. openssl rand -hex 32"
buckets=$(echo "$S3_BUCKET,${S3_READONLY_BUCKETS:-}" | tr ',' ' ')
for b in $buckets; do
  echo "$b" | grep -Eq '^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$' || fail "\"$b\" isn't a valid bucket name"
done

api=${GARAGE_ADMIN_URL:-http://garage:3903}

# get PATH and post PATH JSON print the response body, and fail on an
# HTTP error status.
get() { wget -qO- --header "Authorization: Bearer $GARAGE_ADMIN_TOKEN" "$api$1"; }
post() {
  wget -qO- --header "Authorization: Bearer $GARAGE_ADMIN_TOKEN" \
    --header 'Content-Type: application/json' --post-data "$2" "$api$1"
}
# first_match REGEX: the first match in stdin, as grep -o finds it.
first_match() { grep -o "$1" | head -n 1; }

tries=0
until status=$(get /v2/GetClusterStatus 2>/dev/null); do
  tries=$((tries + 1))
  [ "$tries" -lt 60 ] || fail "no answer from Garage's admin API at $api (is GARAGE_ADMIN_TOKEN the same for both services?)"
  sleep 1
done
node=$(echo "$status" | first_match '"id": *"[0-9a-f]\{64\}"' | first_match '[0-9a-f]\{64\}')
[ -n "$node" ] || fail "couldn't read the node ID from: $status"

# The layout: one node, one zone. Capacity only weighs nodes against each
# other; it isn't a limit.
version=$(get /v2/GetClusterLayout | first_match '"version": *[0-9]*' | first_match '[0-9]*$')
if [ "$version" = 0 ]; then
  post /v2/UpdateClusterLayout "{\"roles\":[{\"id\":\"$node\",\"zone\":\"dc1\",\"capacity\":1000000000000,\"tags\":[]}]}" > /dev/null
  post /v2/ApplyClusterLayout '{"version":1}' > /dev/null
  echo "garage-init: assigned the storage layout"
fi

if key=$(get "/v2/GetKeyInfo?id=$S3_ACCESS_KEY_ID&showSecretKey=true" 2>/dev/null); then
  echo "$key" | grep -q "\"$S3_SECRET_ACCESS_KEY\"" ||
    fail "key $S3_ACCESS_KEY_ID already exists in Garage with a different secret"
else
  post /v2/ImportKey "{\"accessKeyId\":\"$S3_ACCESS_KEY_ID\",\"secretAccessKey\":\"$S3_SECRET_ACCESS_KEY\",\"name\":\"gosync\"}" > /dev/null
  echo "garage-init: imported key $S3_ACCESS_KEY_ID"
fi

for b in $buckets; do
  if ! bucket=$(get "/v2/GetBucketInfo?globalAlias=$b" 2>/dev/null); then
    bucket=$(post /v2/CreateBucket "{\"globalAlias\":\"$b\"}")
    echo "garage-init: created bucket $b"
  fi
  bucket_id=$(echo "$bucket" | first_match '"id": *"[0-9a-f]\{64\}"' | first_match '[0-9a-f]\{64\}')
  [ -n "$bucket_id" ] || fail "couldn't read the bucket ID from: $bucket"
  post /v2/AllowBucketKey "{\"bucketId\":\"$bucket_id\",\"accessKeyId\":\"$S3_ACCESS_KEY_ID\",\"permissions\":{\"read\":true,\"write\":true,\"owner\":false}}" > /dev/null
  echo "garage-init: bucket $b is ready"
done
