#!/bin/sh
# Keep interactive desktop Chrome alive in its own session so turn-runner's
# end-of-turn process-group cleanup does not close windows opened for the user.
# Headless, CLI, and automated/ephemeral profile launches stay attached.
CHROME_BIN="${YUMIBOT_CHROME_BIN:-/opt/google/chrome/google-chrome.real}"
detach=1
for arg in "$@"; do
  case "$arg" in
    --headless*|--dump-dom|--print-to-pdf*|--screenshot*|--version|-version|--help|--user-data-dir|--user-data-dir=*|--remote-debugging-port|--remote-debugging-port=*|--remote-debugging-pipe)
      detach=0
      ;;
  esac
done

if [ "$detach" = 1 ]; then
  exec setsid -f "$CHROME_BIN" \
    --no-sandbox --disable-dev-shm-usage --disable-gpu --force-renderer-accessibility \
    --test-type --disable-session-crashed-bubble --hide-crash-restore-bubble \
    --no-first-run --no-default-browser-check --password-store=basic \
    "$@" </dev/null >/dev/null 2>&1
fi

exec "$CHROME_BIN" \
  --no-sandbox --disable-dev-shm-usage --disable-gpu --force-renderer-accessibility \
  --test-type --disable-session-crashed-bubble --hide-crash-restore-bubble \
  --no-first-run --no-default-browser-check --password-store=basic \
  "$@"
