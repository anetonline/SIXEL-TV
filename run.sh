#!/bin/bash
# run.sh — wrapper that BBS software (Synchronet, Mystic, etc.) calls
# instead of invoking the binary directly. Sets the PATH and env that
# the door needs.
#
# Deploy on the BBS server (NOT on the dev machine):
#   scp run.sh sixeldoor user@bbs:/sbbs/xtrn/ytube/
#   ssh user@bbs
#     sudo chmod +x /sbbs/xtrn/ytube/sixeldoor /sbbs/xtrn/ytube/run.sh
#     sudo vim /sbbs/xtrn/ytube/run.sh   # edit SIXELDOOR_HOSTNAME below!
#
# Then in scfg:
#   Command Line: /sbbs/xtrn/ytube/run.sh %f

# ---- EDIT THIS ----
# The public hostname or IP that your users reach the BBS at. On SyncTERM
# 1.10+ this is only needed as a fallback, for terminals without the native
# audio mixer (older SyncTERM, or any other sixel client) — the door prints
# a URL as http://$SIXELDOOR_HOSTNAME:$PORT/a/<token> for those users to
# open on their phone or a second window, so it MUST resolve from outside
# your LAN.
SIXELDOOR_HOSTNAME="bbs.example.com"

# First port for the fallback audio HTTP server. Each node uses the next free
# one, so open as many as you have nodes (18080-18083 for four).
SIXELDOOR_AUDIO_PORT=18080

# Optional: most frames a second, up to 30. Slow callers get fewer by
# themselves, so there's no need to lower these.
# SIXELDOOR_SIXEL_FPS=5
# SIXELDOOR_JXL_FPS=10

# Optional: wav, opus, vorbis or mp3 for everyone. Normally the door picks.
# export SIXELDOOR_AUDIO_CODEC=opus
# -------------------

# Search common install locations for yt-dlp, ffmpeg, and Deno (the JS
# runtime yt-dlp needs to reliably resolve YouTube formats — see README).
# Synchronet often starts doors with a minimal PATH, so we set an explicit
# one here; note this does NOT source your shell rc files, so anything an
# installer only added there (Deno's does, by default) needs to be added
# here explicitly too. /usr/local/bin is listed first on purpose: the door
# also checks it first internally, so a libjxl-enabled ffmpeg dropped there
# (see README's "Getting a libjxl-enabled ffmpeg") automatically wins over
# a distro package in /usr/bin without editing anything else.
export PATH="/usr/local/bin:/usr/bin:/bin:$HOME/.local/bin:$HOME/.deno/bin:$PATH"

# If you set up bgutil-ytdlp-pot-provider to reduce YouTube HTTP 403s (see
# README's "Fixing intermittent HTTP 403 errors"), it runs as its own
# always-on service on localhost:4416 — nothing to add here, yt-dlp finds
# it on its own once the plugin's installed and the service is running.

export SIXELDOOR_HOSTNAME
export SIXELDOOR_AUDIO_PORT
export SIXELDOOR_SIXEL_FPS
export SIXELDOOR_JXL_FPS

# Exec the door binary with the dropfile argument Synchronet passes us.
exec "$(dirname "$0")/sixeldoor" "$@"
