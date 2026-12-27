#!/usr/bin/env bash
set -euo pipefail

BASE_URL=${1:-${BASE_URL:-http://127.0.0.1:8090}}
BASE_URL=${BASE_URL%/}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

fail() {
    echo "FAIL: GET $path — $*" >&2
    exit 1
}

get() {
    path=$1
    local status
    status=$(curl --disable --noproxy '*' --silent --show-error --max-time 10 \
        --dump-header "$tmp/headers" --output "$tmp/body" \
        --write-out '%{http_code}' "$BASE_URL$path")
    [[ $status == "$2" ]] || fail "expected HTTP $2, got $status"
}

header() {
    grep -Eiq "^$1:[[:space:]]*$2[[:space:]]*$" "$tmp/headers" || fail "missing or invalid $1"
}

get / 200
header Content-Type 'text/html(;.*)?'
header X-Content-Type-Options nosniff
header Cache-Control no-store

get /api/auth/status 200
header Content-Type 'application/json(;.*)?'
grep -Eq '"initialized"[[:space:]]*:[[:space:]]*(true|false)' "$tmp/body" || fail 'missing initialized flag'

get '/oauth/callback?code=smoke-test&state=smoke-test' 200
header Content-Type 'text/html(;.*)?'
header Referrer-Policy no-referrer
header Content-Security-Policy ".*script-src[[:space:]]+'nonce-[^']+'.*"
if grep -Fq 'smoke-test' "$tmp/body" "$tmp/headers"; then
    fail 'callback echoed code or state'
fi

for endpoint in /api/bootstrap /api/sandbox /api/admin/invites; do
    get "$endpoint" 401
done

echo "PASS: all YumiBot v3 smoke checks passed against ${BASE_URL}"
