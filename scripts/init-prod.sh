#!/usr/bin/env bash
# First-time setup. Run as the user who will manage Compose.
set -euo pipefail
set -C
umask 077
cd "$(dirname "$0")/.."

die() { echo "Error: $*" >&2; exit 1; }

secure=true
if [[ $# == 1 && $1 == --local-http ]]; then
    secure=false
elif (( $# )); then
    die "Usage: $0 [--local-http]"
fi

[[ ! -e .env && ! -L .env ]] || die "Refusing to overwrite .env. Keep the original keys for existing data."
for tool in docker openssl stat install; do
    command -v "$tool" >/dev/null || die "Missing prerequisite: $tool"
done
docker compose version >/dev/null || die "Install the Docker Compose plugin"
docker_gid=$(stat -c %g /var/run/docker.sock)
bridge=$(docker network inspect bridge --format '{{(index .IPAM.Config 0).Gateway}}')
[[ $bridge =~ ^[0-9]+(\.[0-9]+){3}$ ]] || die "Docker bridge has no IPv4 gateway"

# Elevate directory creation only. Never change ownership of existing data.
admin=()
if (( EUID != 0 )); then admin=(sudo); fi
if [[ ! -d /srv/yumibot/data ]]; then
    "${admin[@]}" install -d -m 0700 -o 1000 -g 1000 /srv/yumibot/data
fi
if [[ ! -d /srv/yumibot/skills ]]; then
    "${admin[@]}" install -d -m 0755 /srv/yumibot/skills
fi

master_key=$(openssl rand -base64 32)
control_secret=$(openssl rand -hex 32)
cat > .env <<ENV
GATEWAY_MASTER_KEY=$master_key
GATEWAY_CONTROL_SECRET=$control_secret
DOCKER_GID=$docker_gid
DOCKER_BRIDGE_IP=$bridge
SECURE_COOKIES=$secure
ENV
docker compose config --quiet

echo 'Created .env. Back it up securely with the database.'
echo 'Build and start: docker compose up -d --build'
echo 'On a dedicated ECS/VPS host, run: sudo deploy/aliyun-firewall.sh'
if "$secure"; then
    echo 'Configure your domain in deploy/Caddyfile.example and load it in Caddy.'
    echo 'Restrict initial access to yourself and open https://your-domain.example.com to register the first admin.'
else
    echo 'Local HTTP only. Open http://127.0.0.1:8090 to register the first admin.'
fi
echo 'Create invite codes for teammates in Settings → Users & quotas.'
