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
x11vnc -storepasswd "$VNC_PASSWORD" "$passwd_file"
unset VNC_PASSWORD
chmod 0600 "$passwd_file"

Xvfb "$DISPLAY" -screen 0 1600x900x24 -nolisten tcp &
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
dbus-run-session -- startxfce4 &
x11vnc -display "$DISPLAY" -rfbauth "$passwd_file" -rfbport 5900 -forever -shared &
RUNNER_TOKEN="$RUNNER_TOKEN" turn-runner &
unset RUNNER_TOKEN

# Let the container restart if any required service exits.
wait -n
exit 1
