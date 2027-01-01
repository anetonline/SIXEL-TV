# sixeldoor

<img width="1314" height="888" alt="image" src="https://github.com/user-attachments/assets/e9bbcc52-f74c-4c0b-be64-c676f37d9aeb" />



A BBS door that streams YouTube video into a retro CRT-TV drawn with ANSI art.
Video frames render as sixel graphics inside the TV's screen. On SyncTERM
1.10+, real synced audio plays through the terminal's own mixer — no browser
or second device needed. Everyone else (older SyncTERM, or any other
sixel-capable client) automatically falls back to a synced browser-audio URL
instead of silence. Works with any BBS that writes `door32.sys`. Requires
**SyncTERM** (tested); NetRunner/MagiTerm/IGTerm will draw the ANSI UI but
the video area will show sixel escape-sequence garbage, since they don't
decode sixel.

## What's new in 2.1

- **Runs on [OpenDoors](https://github.com/RealDeuce/OpenDoors) 6.5.0** by
  Stephen Hurd (Deuce): caller connection, Telnet handling, time limit, and
  every drop file OpenDoors knows, including `BBSDEV.DRP` and `DOORDROP.INI`.
- **One YouTube lookup per video** instead of two or three. Videos start
  sooner and there are fewer chances of a 403.
- **Works around yt-dlp's `visionos` 403s**, and changes YouTube client by
  itself when a download keeps failing.
- **No more slow motion.** Late frames are skipped, so picture and sound stay
  together on any connection. On a slow one the sound switches from WAV to a
  compressed format by itself.
- The time limit is now applied, with a warning at 5 minutes and 1 minute.
- Keys typed after a video ended by itself are no longer lost.
- A video no longer unpacks itself whole into the temp folder (WAV sound
  alone was 10 MB a minute).
- Live and other in-pieces streams no longer get mixed up with the sound, or
  with what another node is watching.
- Callers can only open sites yt-dlp knows, not addresses on your network.
- Each node gets its own browser audio port, in a row from the first.
- The library shows every entry, ten to a page, and a typo in `streams.json`
  no longer wipes it at the next add.
- The "your terminal can't do sixel" screen now reaches callers on Windows.
- Search results show how long each video is.

**Upgrading from 2.0:** replace the `sixeldoor` program and keep your own
`run.sh`/`run.bat` and `streams.json`. If callers use browser audio on more
than one node, open ports 18080-18095. If you used the 2.0 fix kit, you can
take its `XDG_CONFIG_HOME` line out of `run.sh`.

The sections below still describe some 2.0 details; `packaging/README-deploy.md`
is the up-to-date guide for sysops.

## What's in the box

This is the source repository — it builds five platform binaries (see
Deployment, below), each shipped as its own self-contained zip under
`dist/`. **A deployment zip does NOT contain any of the Go source** (no
`main.go`, no `ml-tv.ans`, no `testdata/`) — only what's needed to run:

- the platform's binary (`sixeldoor` on Linux, `sixeldoor.exe` on Windows)
- its matching `run.sh`/`run.bat` wrapper
- `FILE_ID.DIZ`, labeled for that specific platform/arch
- this `README.md`
- `install-bbs-deps.sh` (Linux package only — installs yt-dlp/ffmpeg/Deno
  on the server)
- `update-yt-dlp-nightly.sh` (Linux) / `update-yt-dlp-nightly.bat` +
  `update-yt-dlp-nightly.ps1` (Windows, ship together) — standalone
  scripts you schedule yourself; see "Fixing intermittent HTTP 403
  errors" below for why this exists and how to wire it up
- `ml-syncterm-install.sh` (Linux package only, since it's a bash script —
  builds a full-featured SyncTERM *client* for players on Linux/BSD; not
  tied to the server's platform, but doesn't run on Windows, so it's
  omitted from the four Windows packages. Windows players: use the
  official prebuilt Windows SyncTERM release — see https://syncterm.net/)

Binaries are prebuilt and statically linked — nothing to compile on the BBS
server itself, no Go toolchain, no shared libraries to install.

The rest of this section is source-repo-only, relevant if you're building
from source rather than using a prebuilt `dist/` zip:

- `run-local.sh` — socat harness that simulates Synchronet by spawning the
  door behind a TCP listener, for testing against a real SyncTERM client
- `testdata/door32.sys` — sample dropfile used by `run-local.sh`
- `ml-tv.ans` — reference copy of the TV cabinet art, by MeaTLoTioN of thE
  qUAntUm wOrmhOlE BBS (see Credits) — baked into the binary at build time
  via `//go:embed` (`main.go`), so it's not needed at deploy time; kept
  here so the raw art can still be opened/edited directly
- `build.sh` — builds all five versions and the Windows setup programs into
  `out/`; its first lines say what it needs
- `internal/odoors/` — the OpenDoors 6.5.0 C library, unmodified, in
  `opendoors/`, and the small bridge that runs it. To update it, replace
  `opendoors/src`, `include` and `VERSION` with a new release's
- `vendor/` — the Go libraries, so it builds offline

## Runtime dependencies

Must be on the BBS server's `$PATH` (or in the hardcoded fallback list in
`findTool`):

- `yt-dlp` — do NOT use distro packages, they rot. `pip install --user
  --upgrade yt-dlp` and keep it current. Even fully up to date, you may
  still see intermittent `HTTP Error 403: Forbidden` from YouTube's
  Proof-of-Origin token enforcement — see "Fixing intermittent HTTP 403
  errors" below; the door's built-in retry logic absorbs most of this
  either way.
- A JavaScript runtime on the server's `$PATH` — Deno by default. Recent
  yt-dlp needs to execute a bit of JS to resolve some YouTube formats'
  signatures; without one, yt-dlp still runs but silently falls back to
  whatever formats it can resolve unaided, and downloads intermittently
  fail with `HTTP Error 403: Forbidden` (the format yt-dlp picked without
  JS support turned out to have an invalid/expired URL). Install per
  yt-dlp's own current instructions: https://github.com/yt-dlp/yt-dlp/wiki/EJS
  — as of writing, `curl -fsSL https://deno.land/install.sh | sh`. Make sure
  wherever it lands (`~/.deno/bin` by default) is actually on the `PATH`
  your `run.sh`/`run.bat` wrapper exports — installers typically only add
  it to interactive shell rc files, which the door's own launch doesn't go
  through.
- `ffmpeg` — any recent version, built with at least `libmp3lame` (needed by
  the browser-audio fallback; `libopus`/`libvorbis` are used for native
  SyncTERM audio when available and fall back to uncompressed WAV if not).
  Used to decode+rescale video and to transcode audio; it never speaks HTTP
  itself for the native path (yt-dlp pipes bytes into ffmpeg's stdin) but
  does for the browser fallback's MP3 stream. **Optional but recommended:**
  a `libjxl`-enabled build (`ffmpeg -encoders | grep libjxl`) — see "Getting
  a libjxl-enabled ffmpeg" under Video rendering, below. Most distro
  packages don't enable this (confirmed: Ubuntu 22.04/24.04's stock
  packages have no libjxl at all); not fatal if missing, the door checks at
  startup and falls back to sixel.

## Building a full-featured SyncTERM client

Everything above is about the BBS *server* side. Players also need a
SyncTERM build with sixel, JPEG XL, and native audio all actually compiled
in — distro-packaged SyncTERM builds are hit or miss on the last two.
`ml-syncterm-install.sh` (included in this repo, originally written by
**MeaTLoTioN of thE qUAntUm wOrmhOlE BBS** — see Credits) builds SyncTERM
from source on the player's own machine (Debian/Ubuntu, Fedora, or Arch)
with the right `-dev` packages installed first so `pkg-config` picks up
both `libjxl` and `libsndfile` automatically, and it double-checks the
build log confirms both actually got detected:

    ./ml-syncterm-install.sh

Run this on whatever machine will be *connecting to* the BBS, not the BBS
server itself.

## Local testing

    ./run-local.sh

The script starts socat on port 2325 spawning the door for each connection,
using `testdata/door32.sys` as the dropfile. Connect with SyncTERM:

    Address:   localhost
    Port:      2325
    Connection: Raw (not Telnet)
    Emulation:  CP437/ANSI

In SyncTERM → Setup → ANSI Music, enable **"All ANSI Music enabled"** to hear
the power-on / channel / error jingles. Music is emitted as `ESC[|MB…<notes>…^N`
sequences (background-play BANSI form) which the most-restrictive SyncTERM
music mode accepts. This is separate from the video-track audio described
below — it's just short UI sound effects.

## Deployment on Synchronet

1. Copy the binary to the server. Convention: `/sbbs/xtrn/sixelyt/`:

        mkdir -p /sbbs/xtrn/sixelyt
        cp sixeldoor /sbbs/xtrn/sixelyt/

2. In `scfg`:

        External Programs → Online Programs (Doors) → (Add)

   Configure:

   | Field                          | Value                                     |
   |--------------------------------|-------------------------------------------|
   | Name                           | `YouTube (Sixel)`                         |
   | Internal Code                  | `SIXELYT`                                 |
   | Access Requirements            | (your policy — e.g. `LEVEL 20`)          |
   | Execution Cost                 | 0                                         |
   | Multiple Concurrent Users      | `Yes`                                     |
   | Intercept I/O                  | `Yes`                                     |
   | BBS Drop File Type             | `DOOR32.SYS`                              |
   | Place Drop File in             | `Node Directory`                          |
   | Native (32-bit) Executable     | `Yes`                                     |
   | Use Shell to Execute Command   | `No`                                      |
   | Startup Directory              | `/sbbs/xtrn/sixelyt`                      |
   | Command Line                   | `/sbbs/xtrn/sixelyt/sixeldoor %f`         |

   `%f` expands to the full path of `door32.sys` in the node directory.

3. Restart the relevant node(s). The door appears under the external-programs
   menu.

### Synchronet terminal-capability gotcha

Synchronet passes the user's terminal emulation in `door32.sys` line 10
(0=ASCII, 1=ANSI, 2=AVATAR, 3=RIP, 4=MaxGfx). None of these distinguish
sixel-capable from non-capable clients. The door sends its own Device
Attributes query (`ESC[c`) at startup and parses the response for sixel
support before drawing anything heavy; if the terminal doesn't answer with
sixel support, it shows a "this door requires SyncTERM" message instead of
garbage. The audio capability probe (see Audio, below) piggybacks on the
same read-with-timeout mechanism right after.

That mechanism is `probeReadTimeout` in `probe_unix.go`, and it matters more
than it looks: `(*os.File).SetReadDeadline` unconditionally refuses fds
inherited via exec on Linux — verified by dup2'ing a real TCP socket onto
fd 0/1/2 and exec'ing a child, exactly replicating how Synchronet launches a
door. Every probe built on that API (an earlier version of both the sixel
and audio probes here) silently skips waiting for a reply in every real
deployment, not just in pty-based local test harnesses, and falls through to
whatever the "no answer" default is. For sixel that default is "assume
capable" (harmless — SyncTERM users capable, and it usually is), but for
audio it was "assume unavailable" — meaning native audio could never
actually be detected on Linux until this was fixed. `probe_unix.go` instead
drives fd 0 directly with `poll(2)`, bypassing `SetReadDeadline` entirely.
Windows keeps the old `SetReadDeadline`-based approach (`probe_windows.go`)
since `transport_windows.go`'s `winSocket` path often bypasses `os.Stdin`
for the real connection anyway — sixel/audio detection on Windows should be
considered best-effort/unverified.

## Deployment on Mystic BBS

Mystic natively supports `door32.sys`. In `mystic.ini` (or via MIS):

    [door]
    name=YouTube (Sixel)
    cmd=/mystic/doors/sixelyt/sixeldoor *DOOR32*
    level=10

`*DOOR32*` is Mystic's token for the dropfile path. Note Mystic uses
stdin/stdout for socket I/O just like Synchronet when the door isn't a
fossil-style door.

## Video rendering

Two paths, same probe-then-pick pattern as audio. The door tries JPEG XL
first and falls back to sixel; check the log for `video renderer: jxl` or
`video renderer: sixel` to see which a given session got.

### JPEG XL (preferred)

SyncTERM's CTerm core can draw JPEG XL images directly
(`SyncTERM:C;DrawJXLBlob`, `video_jxl.go`), as an alternative to sixel.
Measured against a real frame at 440×320: a dithered, 16-color sixel frame
(the *cheapest* sixel option) is 90KB; a visually-clean JPEG XL frame at
`-q:v 85` — full 24-bit color, no palette, no banding — is about 17-20KB.
That's not a quality/bandwidth trade-off, it's strictly better on both
axes, because sixel's 1980s-era palette+RLE approach is just a far less
efficient way to represent a photographic frame than a modern codec is.
ffmpeg's libjxl encoder sustains 30+ fps locally, nowhere near the
bottleneck sixel's own Go-side encode step can be — so `fps` defaults
higher (10) on this path than sixel's (5), since the same connection has
much more headroom per frame.

Used only when both sides support it, checked once per connection:

1. The client's CTerm build (`SyncTERM:Q;JXL` — same probeReadTimeout
   mechanism as sixel/audio detection, reverts to sixel if the terminal
   doesn't answer).
2. This door's own ffmpeg (`ffmpegHasJXL()`, checked once at startup by
   grepping `ffmpeg -encoders` for `libjxl` — most distro ffmpeg packages
   don't enable it by default; check `ffmpeg -encoders | grep libjxl`
   before assuming it's there. No JXL-specific runtime dependency beyond
   ffmpeg itself if it's compiled in).

Unlike sixel, `DrawJXLBlob` positions itself with explicit `DX=`/`DY=`
pixel coordinates in the command itself, computed from the screen hole's
character position × the 8×16 font size — no preceding cursor-move escape
needed.

### Sixel (fallback)

The original path — see Tunable knobs below. Used for any client that
doesn't answer the JXL query (older SyncTERM, or any of the non-SyncTERM
sixel-capable terminals in the door's own compatibility message: foot,
WezTerm, xterm -ti 340, mlterm — none of those speak DrawJXLBlob), or if
this door's own ffmpeg lacks libjxl support.

### Getting a libjxl-enabled ffmpeg

Most distro ffmpeg packages don't ship a `libjxl` encoder — FFmpeg didn't
gain one until version 6.1 (late 2023), newer than what most LTS distros
carry, and even 6.1+ packages often don't enable it by default. Confirmed
on a real deployment: Ubuntu 22.04's stock `ffmpeg 4.4.2` has no libjxl at
all, and no config flag fixes that — it needs a genuinely newer build.

Easiest fix on any platform: grab a static build with `libjxl` already
compiled in from [BtbN/FFmpeg-Builds](https://github.com/BtbN/FFmpeg-Builds)
— no source compile, no distro package wrangling, and its `-gpl` builds
also include `libmp3lame`/`libopus`/`libvorbis` (all three audio encoders
this door needs — see Audio, below).

**Linux:**

    wget https://github.com/BtbN/FFmpeg-Builds/releases/download/latest/ffmpeg-master-latest-linux64-gpl.tar.xz
    tar xf ffmpeg-master-latest-linux64-gpl.tar.xz
    sudo cp ffmpeg-master-latest-linux64-gpl/bin/ffmpeg /usr/local/bin/ffmpeg
    sudo chmod +x /usr/local/bin/ffmpeg

`findTool` in `main.go` checks `/usr/local/bin/ffmpeg` *before*
`/usr/bin/ffmpeg`, so dropping the new binary there is enough to take over
from a distro package — no `$PATH` or `run.sh` edit needed. Confirm with
`ffmpeg -encoders | grep libjxl`, then restart the door (it caches the
libjxl check once at startup, so an already-running instance won't pick up
a newly-installed ffmpeg until restarted).

**Windows:** download `ffmpeg-master-latest-win64-gpl.zip` from the same
[releases page](https://github.com/BtbN/FFmpeg-Builds/releases), unzip it,
and copy `bin\ffmpeg.exe` to wherever `run.bat`'s `FFMPEG_DIR` points (by
default, next to `sixeldoor.exe`). Verify with
`ffmpeg -encoders | findstr libjxl`. (32-bit Windows: BtbN doesn't publish
32-bit Windows builds; a 32-bit build without a source ffmpeg build of your
own will stay on sixel, which is fully functional — see Sixel, above.)

## Stream library

Alongside search and pasting a URL/video ID, users can pick from a small
persisted list of saved streams — a "channel guide" that survives between
sessions, curated by whoever's allowed to edit it. Idea and original
suggestion: MeaTLoTioN of thE qUAntUm wOrmhOlE BBS (see Credits).

At the main prompt:

- `L` / `lib` / `library` — shows the saved list (same numbered
  channel-guide UI as search results — press `1`-`9`/`0` to play, `Q` to
  back out) and plays whichever entry you pick.
- `A` / `add` — prompts for a URL or video ID, resolves its title via
  yt-dlp automatically, and appends it to the library.
- `E` / `edit` — shows the library, lets you pick an entry, then
  `D`elete, `R`ename, or give it a new `U`RL (title re-resolves
  automatically).

Viewing and playing from the library is open to everyone. Adding and
editing are gated behind a minimum security level — `[A]dd`/`[E]dit`
only even *appear* in the prompt's hint for users who qualify, so the
door never advertises a command that'd just bounce with a permission
error. Configure the threshold (BBS packages' numeric security-level
scales vary; Synchronet sysops commonly sit around 90-100) via:

    SIXELDOOR_LIBRARY_EDIT_SECLEVEL=90     # default; matches userInfo.secLevel from door32.sys/DOOR.SYS

Storage is a flat JSON file, human-readable and hand-editable if you'd
rather manage it that way — `[{"title": "...", "url": "..."}, ...]`.
Defaults to `streams.json` next to the running binary; override with:

    SIXELDOOR_LIBRARY_PATH=/path/to/streams.json

### Mouse support: channel up/down buttons

Two small glyphs in the TV art (row 8 and row 10, columns 66-67 — right
above MeaTLoTioN's "mL" signature plate) are clickable "channel"
buttons: click one, and the door jumps to the previous/next stream
library entry and starts playing it immediately, TV-remote style — an
even faster path than opening `[L]ibrary` and picking from the list.
**Up/Down arrow keys do the exact same thing**, as a keyboard-only
equivalent (and the only way to test this without a mouse-capable
client) — both feed into the same handler.

This rides on standard XTerm-compatible mouse tracking (confirmed
against [syncterm.net/cterm.html](https://syncterm.net/cterm.html),
"Mouse Reporting Modes") — SGR encoding (mode 1006) for unambiguous
coordinates, click reporting (mode 1000) enabled once per session, right
after the sixel/JXL/audio capability probes finish. It's not a
SyncTERM-specific extension like the Audio/Graphics APCs used elsewhere
in this door, and it's purely additive: a client that doesn't support
mouse reporting simply never sends the sequences the door watches for,
so nothing about keyboard-only behavior changes for it.

If the library is empty when a button's pressed, the status row shows a
brief "library is empty" message instead of doing nothing silently.

Idea and button placement in the art: MeaTLoTioN of thE qUAntUm
wOrmhOlE BBS (see Credits).

## Tunable knobs

In `main.go`:

| Constant       | Default | Effect                                              |
|----------------|---------|-----------------------------------------------------|
| `videoWidth`   | 440     | Sixel pixel width — matches the ml-tv.ans screen hole. |
| `videoHeight`  | 320     | Sixel pixel height.                                 |
| `fps` (newPlayer) | 5 (sixel) / 10 (JXL) | Target framerate, set in `newPlayer` based on which renderer got picked — JXL's much smaller frames mean the same connection can sustain a higher one. Framerate is also how much *source* video one delivered frame represents — see the playback-speed note below before bumping either value. |
| `colors`       | 32      | Sixel palette size. Higher looks better but costs more CPU/frame and more bytes/frame. |
| `screenTop/Bot/Left/Right` | 3/22/9/63 | Screen-hole bounds inside ml-tv.ans; only change if the art changes. |

**`fps` sets playback speed, not just smoothness — this matters more than it
looks.** ffmpeg samples the *source* video at `fps` frames per second of
source time, and every one of those sampled frames has to reach the client
before the door moves on, however long that actually takes. If the
connection can only deliver frames slower than `fps`, the video doesn't drop
frames to catch up — it just takes longer than the source's real length to
get through all of them, i.e. it plays in slow motion. A 3-minute song
sampled at 8fps is 1440 frames; delivered at an actual 5fps, that's 288
real seconds (4:48) to play a 3:00 song. Set `fps` at or below your
connection's *actual measured delivery rate* (frame count ÷ wall-clock
playback duration, from the door's own logs — not the encode-cost budget
below) and the slow-motion effect goes away, because the number of frames
sampled now matches what can actually be delivered in real time. This is
what actually happened on a real deployment: achieved delivery sat around
5fps regardless of the `fps` target being 8, so every video played roughly
1.6x too slow until `fps` was dropped to 5 to match.

Set this per-deployment with `SIXELDOOR_SIXEL_FPS` / `SIXELDOOR_JXL_FPS` env
vars (whichever renderer is active) rather than editing the source — no
rebuild needed. This isn't sixel-specific: the same effect showed up on a
real 64-bit Windows box using JXL, where actual delivery sat around 4-7fps
against JXL's 10fps default; there's no way to predict a given box's/
connection's sustainable rate in advance, it has to be measured from that
deployment's own log the same way (frame count ÷ wall-clock playback
duration) and set to match.

Encode cost is the second, smaller consideration — it only matters if `fps`
is high enough to make it the bottleneck instead of network delivery.
Benchmarked (median-cut quantize + Floyd–Steinberg dither, at 440×320) at
roughly 70ms/frame for 24 colors and 100ms/frame for 32 colors. ffmpeg's
decode+scale+PPM stage is essentially never the bottleneck (measured
>500fps sustained locally); the Go sixel encode step is, once you're not
network-bound. If you bump `fps` above what your connection can actually
deliver (check CPU with `top`/`htop` during playback — if `sixeldoor` isn't
pegging a core, you're network-bound, not encode-bound), also check that
`colors` still fits inside the new per-frame time budget.

A flat framerate ceiling that doesn't move with frame size also *looks*
like the signature of Nagle's algorithm interacting with the peer's
delayed-ACK timer (a fixed per-write latency penalty independent of
payload size). Tried disabling Nagle (`TCP_NODELAY`) on the BBS connection
to test that — reverted on a real deployment where video got *worse*
(much slower) right after, without confirmation it ever helped. Plausible
explanation: if the actual bottleneck is round-trip latency rather than
Nagle-style batching, forcing every small write (each video frame is two —
a cursor-position escape, then the sixel data) out as its own packet can
cost more than it saves. If you want to try this yourself, it's a two-line

A flat framerate ceiling that doesn't move with frame size also *looks*
like the signature of Nagle's algorithm interacting with the peer's
delayed-ACK timer (a fixed per-write latency penalty independent of
payload size). Tried disabling Nagle (`TCP_NODELAY`) on the BBS connection
to test that — reverted on a real deployment where video got *worse*
(much slower) right after, without confirmation it ever helped. Plausible
explanation: if the actual bottleneck is round-trip latency rather than
Nagle-style batching, forcing every small write (each video frame is two —
a cursor-position escape, then the sixel data) out as its own packet can
cost more than it saves. If you want to try this yourself, it's a two-line
`unix.SetsockoptInt(fd, unix.IPPROTO_TCP, unix.TCP_NODELAY, 1)` (see the
removed code in git history / `probe_unix.go`'s prior version) — just
verify it actually helps on your specific network path before keeping it,
rather than assuming.

Video and audio are paced independently, which means they can drift apart
if video can't sustain real-time delivery: audio plays at SyncTERM's own
accurate sample clock once queued, but video is only as fast as this door
can push frames out, so a bandwidth-bound video can end up noticeably
behind by the end of a long song. We tried making audio pace itself off
the video player's actual measured delivery progress instead of a wall
clock (closing that gap automatically) — twice, and reverted both times:
a tight per-chunk gate stalled audio in lockstep with every bit of video
jitter (network hiccups, slow writes), starving SyncTERM's channel —
audible as crackling/breakup. A looser drift-only guard was safer in
principle but could still stall audio for a long stretch waiting on a
video that hadn't even started yet (e.g. still retrying a failed
download after a 403), which read as "no sound at all" on a real test.
Audio pacing is back to a plain wall clock — no dependency on video's
timing, jitter, or startup delay, which is what actually keeps sound
reliable. The tradeoff: on a badly bandwidth-bound connection, audio can
still finish before video catches up. If you want to revisit this, any
fix needs to tolerate video not having started at all yet, not just
video being temporarily slow.

## Audio

Two tiers, tried in order. The door picks one per connection and shows which
on the status row ("SOUND: WAV" / "AUDIO <url>" / "SILENT").

### 1. Native SyncTERM 1.10+ audio (primary)

SyncTERM 1.10+ exposes a real PCM audio mixer to BBS doors over an
Application Program Command (APC) protocol — 256 decoded-audio "patch slots"
and 16 mixer channels per session, documented at
[syncterm.net/cterm.html, "Audio APCs"](https://syncterm.net/cterm.html).
This door uses it directly:

1. On connect, right after confirming sixel support, it probes for
   `libsndfile` support and asks which container/codec pairing the client's
   libsndfile build can decode, in order of preference: **WAV/PCM16 → Opus →
   Vorbis → MP3**.
2. When a video plays, ffmpeg transcodes the YouTube audio track into short
   standalone chunks in that codec (`candidateCodecs[i].segDur` seconds
   each — 1.5s for WAV, 6s for the compressed fallbacks). Each chunk is
   base64-encoded and sent as a `LoadBlob` into a scratch patch slot, then
   `Queue`d onto a dedicated mixer channel.
3. SyncTERM plays queued chunks back-to-back on its own sample clock, so
   once a chunk is queued its timing no longer depends on network speed —
   the door just needs to stay a couple of chunks ahead of wall-clock time,
   which it does with a small pacing loop. This is deliberately a plain
   wall clock, not gated on the video player's progress — see the
   framerate/drift note below for why that was tried and reverted (twice).
4. Stopping playback (ENTER/Q/Ctrl-C) flushes the audio channel immediately,
   same as the video cutting out.
5. If a chunk's yt-dlp call fails outright (0 bytes — YouTube throttling an
   IP that's made a lot of requests is common and purely transient), it
   retries up to `audioMaxAttempts` times with a short backoff before
   giving up on that attempt.

**Why WAV, not Opus, is preferred despite the bandwidth cost (~10x)**: each
chunk has to be independently decodable, since `LoadBlob` decodes one
complete, standalone container per call — that resets a *compressed*
codec's internal state at every chunk boundary, which was audible as
periodic crackling in practice on a real SyncTERM session. Confirmed by
reading SyncTERM's own mixer source
([`audio_apc.c`](https://gitlab.com/SynchronetBBS/sbbs/-/blob/master/src/syncterm/audio_apc.c)):
consecutive queued buffers are concatenated with no automatic smoothing at
all. Raw PCM has no encoder state to reset, so back-to-back WAV chunks
reconstruct the exact original continuous waveform — nothing to smooth in
the first place. (We also tried `Queue`'s crossfade flags, `I=`/`X`, to
patch over the compressed-codec seam instead of switching codecs — that
made it *worse*: per `audio_apc.c`, a proper crossfade needs a second,
deliberately-silent buffer queued behind the real one to trigger the
outgoing buffer's fade-out; a bare `X` on a normal `Queue` call fades the
new buffer in with no matched fade-out on the old one, so for a moment both
play at once, transiently louder right at the seam. If your deployment is
bandwidth-constrained enough that WAV isn't viable, swap the order in
`candidateCodecs` — Opus/Vorbis/MP3 will still work, just with that
periodic click at each `segDur` boundary.)

If the client doesn't have SyncTERM 1.10+ compiled with libsndfile support
(check via SyncTERM's Program Settings, which lists enabled audio backends),
or simply never answers the capability probe within 2 seconds, the door
falls through to tier 2 instead of going silent.

### 2. Browser audio (fallback)

For everyone else — older SyncTERM, or any other sixel-capable terminal —
the door stands up a small HTTP server that transcodes the audio track to
MP3 on the fly and shows a URL on screen (row 24) to open on a phone or
second window.

**Sync**: the naive version of this always starts the stream at 0:00, so
opening the link N seconds after playback started puts audio N seconds
behind the video. Instead, the door records the wall-clock moment each video
starts playing; when the browser connects, it computes how much time has
passed and skips the transcoded output ahead by that much (`ffmpeg -ss`,
decode-and-discard since a live pipe isn't seekable) before streaming — so
audio picks up close to wherever the video already is instead of restarting
from the beginning. It's not frame-accurate, but it's close enough that
video and audio don't drift apart the way they used to.

Requires `SIXELDOOR_HOSTNAME` (and optionally `SIXELDOOR_AUDIO_PORT`, default
18080) set in the environment — see `run.sh`/`run.bat`. Without a reachable
hostname configured, this tier is unavailable too and playback is silent.

ANSI Music (the `sfxPowerOn`/`sfxTune`/`sfxError`/`sfxStop` jingles) is
unrelated to both tiers — that's still the old single-voice MML beeper used
only for short UI sound effects, independent of either audio path.

## Fixing intermittent HTTP 403 errors (YouTube PO Tokens)

Even with a current yt-dlp and a working JS runtime, expect occasional
`ERROR: unable to download video data: HTTP Error 403: Forbidden` in the
door's log — look for `player: attempt N/5 produced no frames, retrying`
right after it; the door already retries each pipeline up to 5 times,
which absorbs most of this on its own. The underlying cause: YouTube
increasingly requires a **Proof-of-Origin (PO) Token** on the actual media
fetch, not just on the initial metadata call, and yt-dlp has no PO token
provider configured by default. Confirm this is what you're seeing with
`yt-dlp -v <url> 2>&1 | head -20` — `[pot] PO Token Providers: none` means
yes.

Fix: install the [bgutil-ytdlp-pot-provider](https://github.com/Brainicism/bgutil-ytdlp-pot-provider)
plugin, which supplies tokens on yt-dlp's behalf.

    pip install --user --upgrade bgutil-ytdlp-pot-provider

That alone lets yt-dlp *generate* a token per request (its "script" mode,
using the same Deno runtime from Runtime dependencies above), but running
its HTTP server mode is more reliable — a persistent process with one
long-lived session, instead of a cold-start-per-request script:

    cd ~
    git clone https://github.com/Brainicism/bgutil-ytdlp-pot-provider.git
    cd bgutil-ytdlp-pot-provider/server
    deno install                 # pulls its npm deps via Deno

Run the server (`deno run -A src/main.ts`, listens on `:4416` by default)
as a real service so it survives reboots and restarts if it crashes.

**Linux (systemd):**

    sudo tee /etc/systemd/system/bgutil-pot-provider.service > /dev/null <<'EOF'
    [Unit]
    Description=bgutil yt-dlp PO Token Provider
    After=network.target

    [Service]
    Type=simple
    User=YOUR_BBS_USER
    WorkingDirectory=/home/YOUR_BBS_USER/bgutil-ytdlp-pot-provider/server
    ExecStart=/home/YOUR_BBS_USER/.deno/bin/deno run -A src/main.ts
    Restart=on-failure
    RestartSec=5

    [Install]
    WantedBy=multi-user.target
    EOF
    sudo systemctl daemon-reload
    sudo systemctl enable --now bgutil-pot-provider
    curl -s http://127.0.0.1:4416/ping   # {"server_uptime":...,"version":...} confirms it's up

**Windows:** no systemd equivalent, but the same `deno run -A src\main.ts`
command works. Install it as a proper Windows service with
[NSSM](https://nssm.cc/):

    nssm install bgutil-pot-provider "C:\Users\you\.deno\bin\deno.exe" "run -A src\main.ts"
    nssm set bgutil-pot-provider AppDirectory "C:\Users\you\bgutil-ytdlp-pot-provider\server"
    nssm start bgutil-pot-provider

or, for a small/personal BBS where a full service is overkill, drop a
shortcut to `deno.exe run -A src\main.ts` (with "Start in" set to the
`server` folder) into the `shell:startup` folder so it launches in the
background on login.

No configuration on sixeldoor's or yt-dlp's side is needed beyond that —
the plugin auto-detects the running server on `127.0.0.1:4416`, and
`yt-dlp -v`'s output will switch from `bgutil:script-deno`/`script-node` to
`bgutil:http` once it's up.

**Managing expectations:** in testing, this closed some but not all of the
gap — single-attempt success hovered around 50-80% whether or not a PO
token provider was configured, which looks like inherent noise in
YouTube's server-side bot-scoring rather than something fully closeable
client-side. The door's built-in 5x retry is what actually delivers a
reliable experience in practice; treat the PO token provider as a modest
improvement layered on top of that, not a full fix.

### When it's not noise: a real yt-dlp extractor break, and how to recover

The 50-80%-with-retries picture above describes *normal* background noise.
Separately, on a real deployment, yt-dlp **stable** went from that normal
noise to **0% success on every video, every attempt** for over a month
(confirmed: stable@2026.07.04, unchanged upstream that entire time) — a
genuine YouTube-side extractor break, not something a PO token provider or
this door's retry logic can paper over, because the download itself failed
every single time, not just often.

The fix in that case was switching to yt-dlp's **nightly** channel, which
had already fixed the break (confirmed against the yt-dlp issue tracker —
this is a widely-reported, actively-tracked category of problem, e.g.
[yt-dlp/yt-dlp#17368](https://github.com/yt-dlp/yt-dlp/issues/17368)).
Nightly moves faster than stable specifically because it isn't trying to
be reliable across every site yt-dlp supports — it just ships whatever's
merged, including same-day YouTube extractor fixes.

**How to tell the difference:** if `player: attempt N/5 produced no
frames, retrying` shows up in the log but full playback still succeeds
sometimes, that's the normal 50-80% noise above — no action needed. If
*every single attempt, on every video, always* fails with `HTTP Error 403:
Forbidden` (test directly: `yt-dlp -v <any recent YouTube URL>` a few
times in a row — 0/5 or worse is the signal, not 3/5), that's this
category of problem instead.

**Fix it, and keep it fixed going forward:** this package ships
`update-yt-dlp-nightly.sh` (Linux) / `update-yt-dlp-nightly.bat` +
`update-yt-dlp-nightly.ps1` (Windows, ship together) — standalone
scripts, not wired into `install-bbs-deps.sh` or run automatically by
anything. How and when they run is a sysop decision; see each script's
own header comment for copy-paste scheduling examples (systemd timer,
cron, Windows Task Scheduler, or your BBS software's own event
scheduler — e.g. Synchronet's Timed Events).

Run it once by hand first, to fix a break immediately and confirm it
works before scheduling anything:

    sudo ./update-yt-dlp-nightly.sh          # Linux
    update-yt-dlp-nightly.bat                # Windows

What it does: replaces `/usr/local/bin/yt-dlp` (Linux) or `yt-dlp.exe`
next to itself by default (Windows) with the current yt-dlp nightly
build, as a **standalone binary** — not a `pip install`. That distinction
matters and cost real time to work out: `pip install --user` only
updates the account you ran it as, and if that's not the same account
that actually launches the door (a dedicated BBS service account is
common, and different from whichever account a sysop happens to be SSHed
in as), the live door keeps running the old, broken version even though
the upgrade "succeeded" on the command line. A standalone binary at a
fixed path has no such per-account ambiguity — confirm the door is
actually using it via the `yt-dlp=...` log line printed at door startup,
which since this version also includes the running yt-dlp's version. On
Linux this also sidesteps a separate real problem: older system `pip3`
(e.g. stock Ubuntu 22.04, ~22.0.2) fails outright trying to build
yt-dlp's modern `pyproject.toml`-based source distribution
("metadata-generation-failed") — no such issue with a prebuilt
executable.

Once confirmed working, schedule it (daily is a reasonable starting
cadence) so the next time this class of break happens, the door recovers
on its own instead of needing a sysop to notice, diagnose, and fix it
under time pressure.

Trade-off, stated plainly: nightly is explicitly not the vetted-stable
channel, and an occasional nightly build could introduce its own
regression. Scheduling this trades that small, usually-short-lived risk
for not being stuck fully broken against YouTube for weeks at a time —
reasonable for a door whose whole purpose depends on YouTube extraction
working. If a nightly update ever makes things worse: Linux, `pip3
install --upgrade yt-dlp` (add `--break-system-packages` if needed) gets
you back to stable; Windows, grab the current stable `yt-dlp.exe` from
https://github.com/yt-dlp/yt-dlp/releases/latest and swap it back in the
same way. Either way, then investigate before re-enabling the schedule.

## Security considerations

- yt-dlp is a network-facing program that parses hostile input (YouTube's
  responses). Keep it updated.
- ffmpeg takes arbitrary bytes from yt-dlp's stdout. Not strictly hostile
  since yt-dlp validates, but you're still exposing ffmpeg's demuxers to
  the internet.
- Each session spawns its own yt-dlp + ffmpeg processes (one pair for video,
  a second pair for audio — native on SyncTERM 1.10+, or the browser
  fallback's transcode otherwise). A sysop running this publicly should
  impose concurrency limits (Synchronet's "Maximum Concurrent Users" field)
  and watch CPU.
- The browser-audio fallback server (`startAudioServer`) is a plain HTTP
  listener with no auth — tokens are random but the endpoint itself is
  reachable by anyone who can hit the port. It only relays a transcode of a
  YouTube URL the door itself chose, so the exposure is bandwidth/CPU
  (someone hammering `/a/<guessed-or-leaked-token>`), not arbitrary command
  execution. Keep `SIXELDOOR_AUDIO_PORT` behind the same firewall posture as
  the rest of the BBS.

## Credits

- **sixeldoor** itself — by **StingRay (Jerry Reed)** of **A-Net Online
  BBS** / **ANetSoftware**.
  - Web: https://a-net.online
  - Telnet: telnet://bbs.a-net.online:1337
  - SSH: ssh://bbs.a-net.online:1338
  - GitHub: https://github.com/anetonline
- **TV cabinet ANSI art** (`ml-tv.ans`) and the **SyncTERM client build
  script** (`ml-syncterm-install.sh`) — originally by **MeaTLoTioN of thE
  qUAntUm wOrmhOlE BBS**.
- **Stream library feature and mouse-clickable channel buttons** (see
  above) — idea, original suggestion, and button placement in the art by
  **MeaTLoTioN of thE qUAntUm wOrmhOlE BBS**.

## License

MIT, do as you please.
