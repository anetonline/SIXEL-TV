#!/bin/bash
# Run the sixel door behind a TCP listener for local SyncTERM testing.
# SyncTERM connects: localhost:2325, connection type RAW.
set -e
cd "$(dirname "$0")"

# Stop any previous instance on 2325
pkill -f 'socat TCP-LISTEN:2325' 2>/dev/null || true
sleep 0.3

# Build if needed
if [ ! -x sixeldoor ] || [ main.go -nt sixeldoor ]; then
    go build -o sixeldoor .
fi

# Ensure newer yt-dlp takes precedence, and that yt-dlp can find a JS
# runtime (Deno by default — see README) to reliably resolve YouTube
# formats; without one, downloads intermittently 403.
export PATH="$HOME/.local/bin:$HOME/.deno/bin:$PATH"

# For the browser-audio fallback (only used by terminals without SyncTERM
# 1.10+'s native audio mixer): advertise URLs as http://localhost:18080/a/…
export SIXELDOOR_HOSTNAME=localhost
export SIXELDOOR_AUDIO_PORT=18080

exec socat TCP-LISTEN:2325,reuseaddr,fork \
    EXEC:"$PWD/sixeldoor $PWD/testdata/door32.sys",pty,stderr,setsid,sighup,sane
