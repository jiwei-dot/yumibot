#!/usr/bin/env bash
# IPv4 policy for a dedicated YumiBot ECS host with Docker's iptables backend.
# All Docker bridges (including yumibot_gateway) retain public HTTPS egress.
# For a private proxy, apply after Compose starts, e.g.
# sudo OUTBOUND_PROXY_HOST=10.1.2.3 OUTBOUND_PROXY_PORT=3128 deploy/aliyun-firewall.sh
set -euo pipefail

die() { echo "Error: $*" >&2; exit 1; }

chain=YUMIBOT-SANDBOX-GUARD
dry_run=false
remove=false
for arg in "$@"; do
    case "$arg" in
        --dry-run) dry_run=true ;;
        --remove) remove=true ;;
        *) die "Usage: $0 [--dry-run] [--remove]" ;;
    esac
done
if ! "$dry_run" && (( EUID != 0 )); then
    die "Run as root or use --dry-run"
fi

# Only interpolate single IPv4 addresses into the restore input, never CIDRs.
check_ipv4() {
    local octet
    [[ $1 =~ ^[0-9]{1,3}(\.[0-9]{1,3}){3}$ ]] || die "Expected an IPv4 address: $1"
    for octet in ${1//./ }; do
        if [[ $octet == 0?* ]] || (( octet > 255 )); then
            die "Invalid IPv4 address: $1"
        fi
    done
}

if ! "$remove"; then
    bridge=${DOCKER_BRIDGE_IP:-$(docker network inspect bridge --format '{{(index .IPAM.Config 0).Gateway}}')}
    check_ipv4 "$bridge"
    if [[ -n ${OUTBOUND_PROXY_HOST:-} ]]; then
        check_ipv4 "$OUTBOUND_PROXY_HOST"
        port=${OUTBOUND_PROXY_PORT:-3128}
        if [[ ! $port =~ ^[1-9][0-9]{0,4}$ ]] || (( port > 65535 )); then
            die "Invalid proxy port"
        fi
        network=$(docker network inspect "${COMPOSE_PROJECT_NAME:-yumibot}_gateway" --format '{{.Id}}')
        [[ $network =~ ^[a-f0-9]{64}$ ]] || die "Cannot identify the gateway bridge"
    fi
fi

# DOCKER-USER sees forwarded packets after DNAT. INPUT covers services
# listening on the host itself, including sandboxd's C4 listener.
hooks=(DOCKER-USER INPUT)
interfaces=(br-+ docker0)
existing=
if ! "$dry_run"; then
    # Serialize concurrent invocations across the read/restore transaction.
    exec 9<"$0"
    flock 9
    existing=$(iptables --wait -S)
    if "$remove"; then
        grep -Fxq -- "-N $chain" <<< "$existing" || exit 0
    else
        grep -Fxq -- '-N DOCKER-USER' <<< "$existing" || die "Start Docker with the iptables backend first"
    fi
fi

rules() {
    echo '*filter'
    if ! "$remove"; then
        echo ":$chain - [0:0]"
    fi
    # Delete just our jumps, including duplicates, before inserting at the top.
    for hook in "${hooks[@]}"; do
        for iface in "${interfaces[@]}"; do
            jump="$hook -i $iface -j $chain"
            if "$dry_run" && "$remove"; then
                echo "-D $jump"
            else
                while read -r rule; do
                    if [[ $rule == "-A $jump" ]]; then echo "-D $jump"; fi
                done <<< "$existing"
            fi
            if ! "$remove"; then
                echo "-I $hook 1 -i $iface -j $chain"
            fi
        done
    done
    echo "-F $chain"
    if "$remove"; then
        echo "-X $chain"
    else
        echo "-A $chain -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT"
        echo "-A $chain -p tcp -d $bridge -m multiport --dports 9090,8091 -j ACCEPT"
        # C3 may already be translated to gatewayd's private container IP.
        echo "-A $chain -p tcp -m conntrack --ctorigdst $bridge --ctorigdstport 9090 -j ACCEPT"
        echo "-A $chain -d 100.100.100.200/32 -j DROP"
        echo "-A $chain -d 169.254.169.254/32 -j DROP"
        if [[ -n ${OUTBOUND_PROXY_HOST:-} ]]; then
            echo "-A $chain -i br-${network:0:12} -p tcp -d $OUTBOUND_PROXY_HOST --dport $port -j ACCEPT"
        fi
        for subnet in 100.64.0.0/10 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16; do
            echo "-A $chain -d $subnet -j DROP"
        done
        echo "-A $chain -j RETURN"
    fi
    echo COMMIT
}

# Replace our rules in one transaction without flushing Docker's filter table.
if "$dry_run"; then
    rules
else
    rules | iptables-restore --wait --noflush
fi
