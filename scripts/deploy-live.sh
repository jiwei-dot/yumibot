#!/usr/bin/env bash
set -euo pipefail
set +x
export PATH=/home/jiwei/.local/node/bin:/home/jiwei/.local/go/bin:$PATH
export CGO_ENABLED=0
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."

fail() {
    printf 'FAIL  %s\n' "$*" >&2
    exit 1
}

CASES=B01,B02,B03,B11,B12,B14,B15,B16,B17,B18
with_image=false
while (($#)); do
    case "$1" in
        --with-image) with_image=true ;;
        --skip-image) with_image=false ;;
        --cases)
            [[ -n ${2:-} ]] || fail "--cases needs a comma-separated list"
            CASES=$2
            shift ;;
        --cases=*) CASES=${1#*=} ;;
        --help|-h)
            echo "Usage: scripts/deploy-live.sh [--skip-image|--with-image] [--cases B01,B11,...]"
            echo "Default cases ($CASES) include paid vision calls. Image rebuild is opt-in."
            exit 0 ;;
        *) fail "unknown option $1" ;;
    esac
    shift
done
[[ $CASES =~ ^B(0[1-9]|1[0-8])(,B(0[1-9]|1[0-8]))*$ ]] || fail "expected comma-separated case IDs B01 through B18"

# Refuse to restart units pointed at another checkout.
units=(yumibot-asr yumibot-gatewayd yumibot-sandboxd)
for unit in "${units[@]}"; do
    dir=$(systemctl --user show -p WorkingDirectory --value "$unit")
    [[ $dir -ef . ]] || fail "run from the checkout configured for $unit"
done
[[ -r data/v3/.env ]] || fail "missing data/v3/.env"
unset GATEWAY_MASTER_KEY GATEWAY_CONTROL_SECRET
if ! $with_image; then
    docker image inspect yumibot-sandbox:latest >/dev/null || fail "missing sandbox image, use --with-image"
fi

echo '[1/3] Testing Go, ASR and web'
go test ./internal/live/... ./internal/server/... ./internal/archcheck/... ./cmd/turn-runner/...
go vet ./...
PYTHONPATH="$PWD/data/v3/asr/site${PYTHONPATH:+:$PYTHONPATH}" python3 -B -m unittest discover -s services/asr
(
    cd web
    npm ci
    npm run build
    npm test
)

echo '[2/3] Building and restarting local services'
mkdir -p bin
stage=$(mktemp -d bin/.deploy-live.XXXXXXXX)
trap 'rm -rf -- "$stage"' EXIT
go build -o "$stage/gatewayd" ./cmd/gatewayd
go build -o "$stage/sandboxd" ./cmd/sandboxd
if $with_image; then
    # Keep credentials, user data and unrelated files out of the build context.
    tar -cf - go.mod cmd/turn-runner internal/contract docker |
        docker build -f docker/Dockerfile.sandbox -t yumibot-sandbox:latest -
fi
for daemon in gatewayd sandboxd; do
    mv -f -- "$stage/$daemon" "bin/$daemon"
done
systemctl --user restart "${units[@]}"
curl --disable --noproxy '*' -fsS --retry 30 --retry-delay 1 --retry-connrefused \
    --max-time 3 --output /dev/null http://127.0.0.1:8095/health
for unit in "${units[@]}"; do
    systemctl --user is-active --quiet "$unit" || fail "$unit is inactive"
done

echo '[3/3] Running mandatory real-device gates'
# Import only the control secret. Never export the master key to the benchmark.
GATEWAY_CONTROL_SECRET=$(
    source data/v3/.env >/dev/null 2>&1 || exit 1
    printf '%s' "${GATEWAY_CONTROL_SECRET:-}"
) || fail "could not load data/v3/.env"
[[ ${#GATEWAY_CONTROL_SECRET} -ge 32 ]] || fail "missing or invalid control secret"
export GATEWAY_CONTROL_SECRET
unset http_proxy https_proxy all_proxy HTTP_PROXY HTTPS_PROXY ALL_PROXY GATEWAY_PROXY_LOCAL_URL
export NO_PROXY=127.0.0.1,localhost,172.17.0.1 no_proxy=127.0.0.1,localhost,172.17.0.1
export GATEWAY_CONTROL_ADDR=127.0.0.1:9091 GATEWAY_PROXY_ADDR=172.17.0.1:9090
mkdir -p out
REPORT_PATH=$(mktemp out/live-bench.XXXXXXXX.json)
echo "Report: $REPORT_PATH"
go run ./scripts/live-bench --cases "$CASES" --enforce-gates --json "$REPORT_PATH" ||
    fail "real-device verification failed after restart (report: $REPORT_PATH)"
echo 'PASS  Local deployment verified'
