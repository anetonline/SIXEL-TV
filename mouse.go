package main

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"strconv"
)

// ---------- Mouse support (channel up/down buttons) ----------
//
// SyncTERM's CTerm core supports standard XTerm-compatible mouse tracking
// (confirmed against syncterm.net/cterm.html, "Mouse Reporting Modes") —
// this is not a SyncTERM-specific APC like the audio/JXL extensions
// elsewhere in this door, just the well-documented xterm CSI protocol.
// We enable click reporting (mode 1000) with SGR coordinate encoding
// (mode 1006, unambiguous — unlike the older default encoding, which
// packs coordinates into single bytes and breaks past column/row 223).
//
// Two small decorative glyphs in ml-tv.ans (row 8 and row 10, cols 66-67,
// right above the "mL" signature plate — idea and glyph placement by
// MeaTLoTioN of thE qUAntUm wOrmhOlE BBS, see Credits) become clickable
// "channel up/down" buttons: click one, jump to the previous/next stream
// library entry and start playing it immediately, same as a TV remote.
// Up/Down arrow keys do the exact same thing as a keyboard equivalent —
// see readLine's onButtonClick handling, which both feed into.
//
// This is purely additive: a client that doesn't support mouse reporting
// simply never sends the CSI sequences we're watching for, so nothing
// about existing keyboard-only behavior changes for it.

const (
	mouseEnable  = "\x1b[?1000h\x1b[?1006h"
	mouseDisable = "\x1b[?1006l\x1b[?1000l"

	// btnUp/btnDown are the values passed to onButtonClick — arbitrary,
	// just need to be distinct and nonzero (0 means "no button").
	btnUp   = 1
	btnDown = 2

	// Click regions, in 1-based terminal rows/cols — see the comment above
	// and README's "Mouse support" section for how these were located
	// (rendering ml-tv.ans and finding the glyphs' exact byte offsets).
	// Slightly generous on rows/cols around each glyph since it's a tiny
	// (2-char) target to click precisely.
	btnUpRowMin, btnUpRowMax     = 7, 8
	btnDownRowMin, btnDownRowMax = 9, 10
	btnColMin, btnColMax         = 64, 71
)

func enableMouseReporting(w io.Writer)  { fmt.Fprint(w, mouseEnable) }
func disableMouseReporting(w io.Writer) { fmt.Fprint(w, mouseDisable) }

// mouseReportRe matches an SGR (mode 1006) mouse report's body, i.e. what's
// left after readLine's existing ESC-CSI consumption loop strips "ESC[" —
// "<Pb;Px;Py" followed by M (press) or m (release).
var mouseReportRe = regexp.MustCompile(`^<(\d+);(\d+);(\d+)([Mm])$`)

// parseSGRMouse parses seq (as captured by readLine's CSI-consumption loop)
// as an SGR mouse report. ok is false if seq isn't a recognizable mouse
// report at all (readLine only calls this after already checking seq[0]
// == '<', but the regex match itself is the real validation).
func parseSGRMouse(seq []byte) (btn, col, row int, press bool, ok bool) {
	m := mouseReportRe.FindSubmatch(seq)
	if m == nil {
		return 0, 0, 0, false, false
	}
	btn, _ = strconv.Atoi(string(m[1]))
	col, _ = strconv.Atoi(string(m[2]))
	row, _ = strconv.Atoi(string(m[3]))
	press = string(m[4]) == "M"
	return btn, col, row, press, true
}

// buttonAt reports which channel button (if any) a click at (col, row)
// landed on. Returns 0 for "neither".
func buttonAt(col, row int) int {
	switch {
	case row >= btnUpRowMin && row <= btnUpRowMax && col >= btnColMin && col <= btnColMax:
		return btnUp
	case row >= btnDownRowMin && row <= btnDownRowMax && col >= btnColMin && col <= btnColMax:
		return btnDown
	default:
		return 0
	}
}

// drainTrailingCSI discards a CSI sequence's remaining bytes (after "ESC[")
// that follow a byte a caller just read as ESC, and reports whether it
// actually found and drained one. showSearchResults, showLibrary, showFatal,
// and keyPump all read raw keys one at a time (unlike readLine, they don't
// understand CSI sequences at all) and each treats a bare ESC byte as
// meaningful (cancel a menu, dismiss an error, stop playback) — but with
// mouse reporting on for the whole session (see enableMouseReporting), an
// ESC byte arriving here might not be a real Escape keypress at all: it
// could be the start of a leftover mouse report (a click's release event,
// say, landing just as a menu closed or video started). Treating THAT as
// "the user pressed Escape" is wrong on two counts — it misfires the
// caller's ESC action for no real reason (confirmed live: a channel-button
// click's own trailing release event was killing the video it had just
// started, stopping it after 0 frames), and it would otherwise leave the
// sequence's raw bytes to leak into whatever reads next as literal garbage.
// The return value lets each caller tell these apart: true means "this was
// just mouse-report noise, already fully consumed — don't treat it as your
// ESC action, keep waiting for a real one"; false means "this really was a
// lone ESC (or the CSI sequence's tail never arrived), go ahead."
func drainTrailingCSI(r *bufio.Reader) bool {
	// Blocks for the next byte if nothing's immediately buffered, same
	// reasoning as readLine's equivalent check (see there for the full
	// write-up) — confirmed live that the non-blocking version of this
	// exact function still let a press event's raw bytes ("[<0;33;11M")
	// leak into the next prompt during video playback, because keyPump
	// called this right after consuming the click's ESC byte, and the
	// rest of that same press event simply hadn't arrived in the buffer
	// yet at that exact instant.
	//
	// An earlier version of this deliberately did NOT block here, on the
	// theory that blocking would visibly "hang" a menu waiting on ESC to
	// cancel. That concern doesn't actually hold up: none of these
	// call sites draw any "waiting for confirmation" indicator, so a
	// menu blocked here looks pixel-for-pixel identical to one that's
	// already returned and is now blocked on ITS OWN next read instead —
	// the user can't tell the difference by looking at the screen either
	// way. The only real cost is the same one readLine accepts: a genuine
	// standalone Escape keypress, immediately followed by another
	// keystroke, can eat that next keystroke too.
	b, err := r.Peek(1)
	if err != nil || b[0] != '[' {
		return false
	}
	_, _ = r.ReadByte() // consume the '['
	// Block for the rest, same reasoning as readLine's own CSI consumption:
	// once ESC[ is confirmed, a terminator is guaranteed to eventually
	// arrive, and (critically for mouse reports specifically) press/release
	// are separate physical events that routinely land in separate network
	// reads — gating this loop on r.Buffered() risked leaving a release
	// event's tail bytes to leak through as literal typed characters.
	// Capped so a broken/hostile client can't block this goroutine forever.
	for n := 0; n < 64; n++ {
		bN, err := r.ReadByte()
		if err != nil {
			return true // already confirmed CSI; connection error mid-sequence doesn't change that
		}
		if bN >= 0x40 && bN <= 0x7E { // 0x40..0x7E is a CSI sequence's final byte
			break
		}
	}
	return true
}

// drawChannelButtons overlays small arrow glyphs beside the TV art's two
// button icons, so they read as interactive rather than pure decoration.
// Called once as part of drawTV — doesn't touch the glyphs themselves,
// just the blank padding column immediately after each one.
func drawChannelButtons(w io.Writer) {
	fmt.Fprint(w, mv(8, 69), cBYellow, "\x18", reset)  // ↑ (CP437 0x18) beside the up-button glyph
	fmt.Fprint(w, mv(10, 69), cBYellow, "\x19", reset) // ↓ (CP437 0x19) beside the down-button glyph
}
