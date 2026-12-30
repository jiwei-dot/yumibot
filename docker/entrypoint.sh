#!/bin/bash
set -euo pipefail
: "${RUNNER_TOKEN:?RUNNER_TOKEN required}"
: "${VNC_PASSWORD:?VNC_PASSWORD required}"

# Keep both secrets out of the desktop session and its children.
export -n RUNNER_TOKEN VNC_PASSWORD
umask 077
export XDG_RUNTIME_DIR
XDG_RUNTIME_DIR=$(mktemp -d)
passwd_file="$XDG_RUNTIME_DIR/passwd"
printf '%s\n' "$VNC_PASSWORD" | tigervncpasswd -f > "$passwd_file"
unset VNC_PASSWORD
chmod 0600 "$passwd_file"

Xtigervnc "$DISPLAY" -geometry 1600x900 -depth 24 -nolisten tcp -noreset \
    -rfbport 5900 -localhost=0 -SecurityTypes VncAuth -PasswordFile "$passwd_file" \
    -AlwaysShared=1 -AcceptSetDesktopSize=1 &
for ((i=0; i<100; i++)); do
    if xdpyinfo -display "$DISPLAY" >/dev/null 2>&1; then
        break
    fi
    sleep 0.1
done
xdpyinfo -display "$DISPLAY" >/dev/null
# Clear stale Chrome profile locks left behind by prior container hostnames.
rm -f "$HOME/.config/google-chrome/SingletonLock" \
      "$HOME/.config/google-chrome/SingletonSocket" \
      "$HOME/.config/google-chrome/SingletonCookie"
export ACCESSIBILITY_ENABLED=1 GTK_MODULES=gail:atk-bridge QT_ACCESSIBILITY=1 NO_AT_BRIDGE=0
dbus-run-session -- sh -c '
    # The private runtime directory and inherited umask keep this file 0600.
    printf "%s\n" "$DBUS_SESSION_BUS_ADDRESS" > "$XDG_RUNTIME_DIR/dbus.addr"
    if [ -x /usr/libexec/at-spi-bus-launcher ]; then
        /usr/libexec/at-spi-bus-launcher --launch-immediately --a11y=1 &
    fi
    exec startxfce4
' &

# Apps opened by the runner need the same bus as apps opened from XFCE.
for ((i=0; i<50; i++)); do
    if [[ -s "$XDG_RUNTIME_DIR/dbus.addr" ]]; then
        IFS= read -r DBUS_SESSION_BUS_ADDRESS < "$XDG_RUNTIME_DIR/dbus.addr" || true
        export DBUS_SESSION_BUS_ADDRESS
        break
    fi
    sleep 0.02
done
RUNNER_TOKEN="$RUNNER_TOKEN" turn-runner &
unset RUNNER_TOKEN

# Let the container restart if any required service exits.
wait -n
exit 1
