package main

import (
	"bytes"
	"io"
	"log"
	"os/exec"
	"regexp"
	"sync"
	"time"
)

// ---------- JPEG XL video rendering (SyncTERM 1.10+ Graphics APCs) ----------
//
// SyncTERM's CTerm core can draw JPEG XL images directly (SyncTERM:C;
// DrawJXLBlob) as an alternative to sixel. Verified experimentally: at
// roughly the same visual quality, JXL frames run 4-6x smaller than a
// dithered, palette-limited sixel frame at 440x320 (full 24-bit color, no
// banding, ~16-20KB vs sixel's 90KB+ for even a 16-color palette), and
// ffmpeg's libjxl encoder sustains 30+ fps locally — nowhere near the
// bottleneck sixel's own Go-side encode step can be. On a connection where
// video is bandwidth-bound (see README), this is a real two-for-one: better
// per-frame quality AND less data to push per frame, not a trade-off.
//
// Unlike sixel, DrawJXLBlob positions itself with explicit DX/DY pixel
// coordinates in the command itself — no preceding cursor-position escape
// needed. JXL support is optional and runtime-dependent on both ends: the
// client's CTerm build (query via SyncTERM:Q;JXL) and this door's own
// ffmpeg (needs a libjxl-enabled build). Falls back to the sixel path
// (player.runOnceSixel) if either is missing.

// jxlReportRe matches CTerm's JXL support query reply: "CSI = 1 ; pR - n"
// (note the literal "-" before "n" — confirmed against the raw manual HTML,
// not just its rendered text, since a transcription slip here would matter).
var jxlReportRe = regexp.MustCompile(`\x1b\[=1;(\d)-n`)

// jxlSupportsResponse reports whether resp contains a positive JXL support
// reply (pR=1) from SyncTERM:Q;JXL.
func jxlSupportsResponse(resp []byte) bool {
	m := jxlReportRe.FindSubmatch(resp)
	return m != nil && string(m[1]) == "1"
}

// probeJXLSupport asks the terminal whether its CTerm core supports drawing
// JPEG XL images. Returns false (safe default: use sixel) if the terminal
// doesn't answer within the timeout.
//
// r and w must be the real BBS transport (openBBSTransport's result) —
// see probeSixel's doc comment in main.go for why this matters (same
// underlying bug, same fix, shared probeReadTimeout).
func probeJXLSupport(r *bbsConn, w io.Writer) bool {
	sendAPC(w, "SyncTERM:Q;JXL")
	buf := probeReadTimeout(r, 2*time.Second, jxlSupportsResponse)
	log.Printf("jxl probe: raw response %q", buf)
	return jxlSupportsResponse(buf)
}

// ffmpegHasJXL reports whether this door's own ffmpeg binary was built with
// libjxl encoding support. Checked once at startup and cached — the result
// can't change during the process lifetime.
var ffmpegHasJXLOnce struct {
	sync.Once
	ok bool
}

func ffmpegHasJXL() bool {
	ffmpegHasJXLOnce.Do(func() {
		out, err := exec.Command(ffmpegPath, "-hide_banner", "-encoders").Output()
		if err != nil {
			log.Printf("ffmpegHasJXL: probe failed: %v (assuming no JXL support)", err)
			return
		}
		ffmpegHasJXLOnce.ok = bytes.Contains(out, []byte("libjxl"))
	})
	return ffmpegHasJXLOnce.ok
}
