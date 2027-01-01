package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"fmt"
	"image"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/term"

	"sixeldoor/internal/odoors"
)

var ffmpegPath = "ffmpeg"

// findTool returns the first candidate that exists, then whatever is on PATH.
func findTool(name string, candidates []string) string {
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	return name
}

var ytdlpChoice struct {
	sync.Once
	path string
}

// ytdlp returns the yt-dlp to use. It blocks the first time, because asking a
// standalone yt-dlp its version takes a second or two; main starts that early.
//
// With more than one installed, the newest wins. v2.0 always preferred
// ~/.local/bin, so an old pip copy there hid the nightly updates.
func ytdlp() string {
	ytdlpChoice.Do(func() {
		if p := os.Getenv("SIXELDOOR_YTDLP"); p != "" {
			ytdlpChoice.path = p
			log.Printf("yt-dlp=%s (from SIXELDOOR_YTDLP)", p)
			return
		}
		var found []string
		add := func(p string) {
			if st, err := os.Stat(p); err != nil || st.IsDir() {
				return
			}
			for _, f := range found {
				if f == p {
					return
				}
			}
			found = append(found, p)
		}
		if exe, err := os.Executable(); err == nil {
			add(filepath.Join(filepath.Dir(exe), "yt-dlp.exe"))
		}
		if p, err := exec.LookPath("yt-dlp"); err == nil {
			add(p)
		}
		if home, err := os.UserHomeDir(); err == nil {
			add(filepath.Join(home, ".local/bin/yt-dlp"))
		}
		if runtime.GOOS != "windows" {
			add("/usr/local/bin/yt-dlp")
			add("/usr/bin/yt-dlp")
		}

		versions := make([]string, len(found))
		var wg sync.WaitGroup
		for i := range found {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				out, _ := exec.CommandContext(ctx, found[i], "--version").Output()
				versions[i] = strings.TrimSpace(string(out))
			}(i)
		}
		wg.Wait()
		best, bestVersion := "yt-dlp", ""
		for i, p := range found {
			log.Printf("yt-dlp found: %s (version %q)", p, versions[i])
			// Versions are dates like 2026.12.22.232701, so text order is age order.
			if versions[i] > bestVersion {
				best, bestVersion = p, versions[i]
			}
		}
		if abs, err := filepath.Abs(best); err == nil && strings.ContainsAny(best, `/\\`) {
			best = abs // it runs from another folder
		}
		ytdlpChoice.path = best
		log.Printf("yt-dlp=%s (version %s)", best, bestVersion)
	})
	return ytdlpChoice.path
}

// ---------- door32.sys ----------

type userInfo struct {
	commType   int
	socketFD   int
	baud       int
	bbsID      string
	userRec    int
	realName   string
	handle     string
	secLevel   int
	timeLeft   int
	emulation  int
	nodeNumber int
	conn       *bbsConn // set once connected, for the live time left
}

// timeText is the caller's remaining time for the status row.
func (u *userInfo) timeText() string {
	secs := u.timeLeft * 60
	if u.conn != nil {
		secs = u.conn.secondsLeft()
	}
	if secs <= 0 && u.timeLeft <= 0 {
		return "no limit"
	}
	return strconv.Itoa((secs+59)/60) + "m"
}

func readDropfileLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var lines []string
	s := bufio.NewScanner(f)
	for s.Scan() {
		lines = append(lines, strings.TrimRight(s.Text(), "\r\n"))
	}
	return lines, s.Err()
}

// loadDoor32 parses DOOR32.SYS (modern BBSes: Synchronet, Mystic).
// https://wiki.synchro.net/ref:door32_sys
func loadDoor32(path string) (*userInfo, error) {
	lines, err := readDropfileLines(path)
	if err != nil {
		return nil, err
	}
	for len(lines) < 11 {
		lines = append(lines, "")
	}
	u := &userInfo{}
	u.commType, _ = strconv.Atoi(lines[0])
	u.socketFD, _ = strconv.Atoi(lines[1])
	u.baud, _ = strconv.Atoi(lines[2])
	u.bbsID = lines[3]
	u.userRec, _ = strconv.Atoi(lines[4])
	u.realName = lines[5]
	u.handle = lines[6]
	u.secLevel, _ = strconv.Atoi(lines[7])
	u.timeLeft, _ = strconv.Atoi(lines[8])
	u.emulation, _ = strconv.Atoi(lines[9])
	u.nodeNumber, _ = strconv.Atoi(lines[10])
	log.Printf("DOOR32.SYS: handle=%q secLevel=%d time=%dm emu=%d node=%d", u.handle, u.secLevel, u.timeLeft, u.emulation, u.nodeNumber)
	return u, nil
}

// loadDoor parses classic DOOR.SYS (Dragon/RemoteAccess-style, used by
// many older BBSes as the lowest-common-denominator dropfile).
// https://www.textfiles.com/bbs/door.txt
func loadDoor(path string) (*userInfo, error) {
	lines, err := readDropfileLines(path)
	if err != nil {
		return nil, err
	}
	for len(lines) < 24 {
		lines = append(lines, "")
	}
	u := &userInfo{}
	// DOOR.SYS is 1-indexed in docs; 0-indexed here.
	// Line 1 (idx 0):  COM port (0 = local, else 1-8)
	// Line 2 (idx 1):  baud
	// Line 10 (idx 9): user's real name
	// Line 11 (idx 10): city/location (unused)
	// Line 14 (idx 13): baud rate locked (unused)
	// Line 15 (idx 14): security level
	// Line 19 (idx 18): time left (minutes)
	// Line 24 (idx 23): emulation (ANS/AVT/NG/RIP/etc.)
	// Line 0 of DOOR.SYS is a COM port number (0=local, 1-8=COM1..8), NOT
	// a socket handle. Putting it in socketFD would trip the Windows
	// transport's "use the socket" branch with a bogus handle. DOOR.SYS
	// implies stdio: BBSes that drop DOOR.SYS instead of DOOR32.SYS pass
	// I/O through stdio (or DOORWAY-style redirection).
	u.commType = 0
	u.socketFD = 0
	u.baud, _ = strconv.Atoi(lines[1])
	u.realName = lines[9]
	u.handle = lines[9] // DOOR.SYS doesn't cleanly separate real-name vs alias
	u.secLevel, _ = strconv.Atoi(lines[14])
	u.timeLeft, _ = strconv.Atoi(lines[18])
	u.emulation = 1 // assume ANSI; DOOR.SYS line 24 is text like "ANS"
	u.nodeNumber = 1
	log.Printf("DOOR.SYS: name=%q secLevel=%d time=%dm", u.handle, u.secLevel, u.timeLeft)
	return u, nil
}

// loadDropfile auto-detects DOOR32.SYS vs DOOR.SYS based on explicit path
// or by scanning the current directory. Pattern borrowed from aNetMRC's
// dropfile.c — check explicit path first, then fall back to filename probes.
func loadDropfile(path string) (*userInfo, error) {
	if path != "" {
		lower := strings.ToLower(filepath.Base(path))
		if strings.Contains(lower, "door32") {
			return loadDoor32(path)
		}
		// Every other kind (BBSDEV.DRP, DOORDROP.INI, DOOR.SYS, DORINFO1.DEF,
		// CHAIN.TXT...) goes to OpenDoors, which knows them all.
		c, oderr := odoors.Inspect(path)
		if oderr == nil {
			u := &userInfo{bbsID: c.BBS, realName: c.Name, handle: c.Alias,
				secLevel: c.Security, timeLeft: c.Minutes, emulation: 1, nodeNumber: c.Node}
			if u.handle == "" {
				u.handle = u.realName
			}
			log.Printf("drop file read by OpenDoors: handle=%q secLevel=%d time=%dm node=%d", u.handle, u.secLevel, u.timeLeft, u.nodeNumber)
			return u, nil
		}
		log.Printf("OpenDoors can't read %s: %v", path, oderr)
		if strings.Contains(lower, "door.sys") {
			return loadDoor(path)
		}
		// unknown filename — try DOOR32 format first since it's newer/richer
		if u, err := loadDoor32(path); err == nil {
			return u, nil
		}
		return loadDoor(path)
	}
	for _, p := range []string{"door32.sys", "DOOR32.SYS"} {
		if _, err := os.Stat(p); err == nil {
			return loadDoor32(p)
		}
	}
	for _, p := range []string{"door.sys", "DOOR.SYS"} {
		if _, err := os.Stat(p); err == nil {
			return loadDoor(p)
		}
	}
	return nil, fmt.Errorf("no dropfile found")
}

// cliOverrides holds explicit command-line overrides for BBSes that pass
// node/socket/dropfile info directly as launch arguments instead of (or
// alongside) a dropfile file. Mirrors RMDoor's own -D/-N/-S/-L flag
// convention — a widely-used reference among door32.sys-based doors — so a
// sysop coming from that world finds the same letters here.
//
// No -X/--stdio flag: RMDoor has one ("disable comm routines"), but this
// door has no safe use for it. Linux always uses stdio regardless of what
// commType/socketFD say (see transport_unix.go's doc comment for why the
// alternative was tried and reverted), so -X would be a pure no-op there;
// on Windows it would force away from the only transport that actually
// reaches the user (there's no dup2-onto-stdio equivalent on that
// platform), actively breaking the session instead of providing a safe
// fallback. Not worth documenting a flag whose only two behaviors are
// "does nothing" and "breaks things".
type cliOverrides struct {
	dropPath   string // -D<path> / --dropfile=<path> / a bare positional path (existing %f-style behavior)
	node       int    // -N<n> / --node=<n>; 0 = not given
	socket     int    // -S<n> / --socket=<n> — meaningful on Windows only, see transport_windows.go
	socketSet  bool
	forceLocal bool // -L / --local: skip dropfile search entirely, GUEST + stdio
}

func parseCLIArgs(args []string) cliOverrides {
	var o cliOverrides
	for _, arg := range args {
		switch {
		case arg == "":
			continue
		case arg == "-L" || arg == "--local":
			o.forceLocal = true
		case strings.HasPrefix(arg, "--node="):
			o.node, _ = strconv.Atoi(strings.TrimPrefix(arg, "--node="))
		case strings.HasPrefix(arg, "-N"):
			o.node, _ = strconv.Atoi(strings.TrimPrefix(arg, "-N"))
		case strings.HasPrefix(arg, "--socket="):
			if n, err := strconv.Atoi(strings.TrimPrefix(arg, "--socket=")); err == nil {
				o.socket, o.socketSet = n, true
			}
		case strings.HasPrefix(arg, "-S"):
			if n, err := strconv.Atoi(strings.TrimPrefix(arg, "-S")); err == nil {
				o.socket, o.socketSet = n, true
			}
		case strings.HasPrefix(arg, "--dropfile="):
			o.dropPath = strings.TrimPrefix(arg, "--dropfile=")
		case strings.HasPrefix(arg, "-D"):
			o.dropPath = strings.TrimPrefix(arg, "-D")
		case !strings.HasPrefix(arg, "-") && o.dropPath == "":
			// Bare positional path — e.g. Synchronet's %f — kept as the
			// default so existing sysop configs keep working unchanged.
			o.dropPath = arg
		}
	}
	return o
}

// ---------- ANSI helpers (CP437 bytes for box-drawing) ----------

const (
	tlD = "\xC9" // ╔
	trD = "\xBB" // ╗
	blD = "\xC8" // ╚
	brD = "\xBC" // ╝
	hD  = "\xCD" // ═
	vD  = "\xBA" // ║
	sh1 = "\xB0" // ░ — "NO SIGNAL" static fill inside the ml-tv.ans screen hole
)

const (
	reset   = "\x1b[0m"
	clear   = "\x1b[2J\x1b[H"
	boldS   = "\x1b[1m"
	blinkS  = "\x1b[5m"
	hideCur = "\x1b[?25l"
	showCur = "\x1b[?25h"

	cBlack   = "\x1b[30m"
	cRed     = "\x1b[31m"
	cGreen   = "\x1b[32m"
	cYellow  = "\x1b[33m"
	cBlue    = "\x1b[34m"
	cMagenta = "\x1b[35m"
	cCyan    = "\x1b[36m"
	cWhite   = "\x1b[37m"
	cBRed    = "\x1b[91m"
	cBGreen  = "\x1b[92m"
	cBYellow = "\x1b[93m"
	cBCyan   = "\x1b[96m"
	cBWhite  = "\x1b[97m"
	cGray    = "\x1b[90m"

	bgBlue  = "\x1b[44m"
	bgBlack = "\x1b[40m"
)

func mv(r, c int) string { return fmt.Sprintf("\x1b[%d;%dH", r, c) }

// ANSI Music (BANSI / ESC-bar form) — terminated by ^N (0x0E).
// MB = background playback (async, doesn't block other output).
// Compatible with SyncTERM's "ESC [ | only" mode (most restrictive), and
// silently ignored by terminals with music disabled.
func music(w io.Writer, mml string) {
	fmt.Fprintf(w, "\x1b[|MB%s\x0e", mml)
}

func sfxPowerOn(w io.Writer) { music(w, "T180L16O4CEGO5C") } // CRT warm-up chirp
func sfxTune(w io.Writer)    { music(w, "T200L32O5GO6C") }   // channel-change bleep
func sfxError(w io.Writer)   { music(w, "T140L8O4CO3AL4G") } // descending sad trombone
func sfxStop(w io.Writer)    { music(w, "T200L32O4G") }      // brief power-off tick

// repeat returns s repeated n times.
func repeat(s string, n int) string {
	return strings.Repeat(s, n)
}

// ---------- TV frame layout (ml-tv.ans art + code overlays) ----------
//
// The cabinet is a pre-drawn ANSI (rows 1..23, 80 cols wide) embedded at
// build time. Its "screen hole" — the blank rectangle where sixel video
// lands — was located by rendering the art and finding the largest blank
// run common to every row: rows 3..22, cols 9..63 (55×20 chars, 440×320 px
// at an 8×16 font). Everything else (bezel, knobs, the artist's brand
// plate) is the art itself; we never draw into it.
//
// Only 2 rows remain below the art in an 80×25 terminal:
//
//   row 24 : status/info line — signed-on info at idle, spinner/hints during
//            search, "ON AIR" + sound + title during playback
//   row 25 : prompt label + search input

const (
	screenTop   = 3
	screenBot   = 22
	screenLeft  = 9
	screenRight = 63
	videoRow    = screenTop
	videoCol    = screenLeft
	videoWidth  = (screenRight - screenLeft + 1) * 8 // 440 px
	videoHeight = (screenBot - screenTop + 1) * 16   // 320 px

	statusRow   = 24
	promptRow   = 25
	inputCol    = 20
	inputMaxLen = 50
)

//go:embed ml-tv.ans
var tvArt []byte

func drawTV(w io.Writer, u *userInfo) {
	// Clear, home cursor, hide cursor, disable auto-wrap.
	fmt.Fprint(w, clear+hideCur+"\x1b[?7l"+"\x1b[12h")

	// The TV cabinet itself.
	w.Write(tvArt)
	drawChannelButtons(w)

	// "NO SIGNAL" static fill inside the screen hole — gets overwritten once
	// sixel frames start rendering.
	fmt.Fprint(w, bgBlack, cGray)
	for r := screenTop; r <= screenBot; r++ {
		fmt.Fprint(w, mv(r, screenLeft), repeat(sh1, screenRight-screenLeft+1))
	}
	banner := "  NO SIGNAL  "
	br2 := (screenTop + screenBot) / 2
	bc := (screenLeft + screenRight - len(banner)) / 2
	fmt.Fprint(w, mv(br2, bc), boldS+cBWhite+banner+reset)

	drawUserInfo(w, u)
	drawPrompt(w, u)
}

// drawPrompt paints the prompt label on the input row. The command hint
// (L/A/E/Q) lives on the status row instead — see drawUserInfo — since this
// row's input field needs to support pasting a full YouTube URL (~44+
// chars), which leaves no column range that both a hint and realistic
// typed input could occupy without one clobbering the other; readLine's
// own clear-to-end-of-line (both on entry and after the caller consumes
// its result) would also wipe out anything drawn here past column 20 on
// every single keystroke cycle regardless.
func drawPrompt(w io.Writer, u *userInfo) {
	fmt.Fprint(w, mv(promptRow, 1), "\x1b[K", mv(promptRow, 2),
		cBCyan, "[ ", cBYellow, "SEARCH / URL", cBCyan, " ]",
		cGray, " \xAF ", cBWhite)
}

// clearScreenArea wipes the TV's screen hole back to solid black before
// sixel playback starts.
func clearScreenArea(w io.Writer) {
	fmt.Fprint(w, bgBlack, cBlack)
	for r := screenTop; r <= screenBot; r++ {
		fmt.Fprint(w, mv(r, screenLeft), repeat(" ", screenRight-screenLeft+1))
	}
	fmt.Fprint(w, reset)
}

// setStatus overwrites row 24 with msg.
func setStatus(w io.Writer, msg string) {
	fmt.Fprint(w, mv(statusRow, 1), "\x1b[K", mv(statusRow, 2), msg, reset)
}

// drawUserInfo paints the SIGNED ON line on the status row (idle state),
// plus a right-aligned command hint — [A]dd/[E]dit only shown to users who
// can actually use them (see canEditLibrary), so the hint never advertises
// a command that'll just bounce with a permission error. Row 24, not the
// prompt row: see drawPrompt for why the input row can't host this.
// Replaced by drawNowPlaying during playback; restored via a fresh call to
// this function (usually through drawTV) whenever the UI returns to idle.
func drawUserInfo(w io.Writer, u *userInfo) {
	fmt.Fprint(w, mv(statusRow, 1), "\x1b[K", mv(statusRow, 2),
		cWhite, "SIGNED ON: ", cBYellow, u.handle,
		cWhite, "   NODE ", cBYellow, strconv.Itoa(u.nodeNumber),
		cWhite, "   TIME LEFT: ", cBYellow, u.timeText(),
		reset)

	hint := "[L]ib [Q]uit"
	if canEditLibrary(u) {
		hint = "[L]ib [A]dd [E]dit [Q]uit"
	}
	col := 80 - len(hint)
	if col < 1 {
		col = 1
	}
	fmt.Fprint(w, mv(statusRow, col), cGray+hint+reset)
}

// drawNowPlaying overwrites the status row with a blinking ON AIR marker and
// one of three audio states, plus the title during playback:
//
//   - codec != ""    : SyncTERM 1.10+ native PCM audio, synced automatically.
//   - audioURL != "" : older SyncTERM / other sixel client — browser fallback
//     URL, synced to roughly the current playback position (see
//     registerAudio/audioHandler).
//   - neither        : no audio available at all (browser fallback disabled
//     — no SIXELDOOR_HOSTNAME configured).
func drawNowPlaying(w io.Writer, title, codec, audioURL string) {
	fmt.Fprint(w, mv(statusRow, 1), "\x1b[K", mv(statusRow, 2),
		cBRed, blinkS, "\xFE ON AIR \xFE", reset, "  ")
	switch {
	case codec != "":
		fmt.Fprint(w, cBGreen, "\xAF SOUND: ", strings.ToUpper(codec), " \xAF  ", reset)
		if title != "" {
			fmt.Fprint(w, cBYellow, title, reset)
		}
	case audioURL != "":
		fmt.Fprint(w, cBCyan, "\xAF AUDIO \xAF ", cBYellow, audioURL, reset)
		used := 20 + len(audioURL)
		if title != "" && used+3+len(title) < 70 {
			fmt.Fprint(w, "   ", cGray, "\xAE ", title, reset)
		}
	default:
		fmt.Fprint(w, cGray, "\xAF SILENT \xAF  ", reset)
		if title != "" {
			fmt.Fprint(w, cBYellow, title, reset)
		}
	}
	fmt.Fprint(w, mv(statusRow, 71), cGray, "[Q=stop]", reset)
}

// ---------- sixel capability probe ----------
//
// Send Primary Device Attributes (DA1) query "ESC[c" and look for "4"
// in the parameter list of the reply, e.g. "ESC[?62;4;6;9;22c". The "4"
// parameter is the standard indicator for Sixel Graphics support.
// Also accept the older form "ESC[?4;...c" and the VT340 form
// "ESC[?63;4...c". A 2s timeout covers slow links; if no reply comes
// back at all (non-standard terminals, stripped by a MUD-style filter,
// etc.), we treat it as "no sixel" so users get a clear message rather
// than visual garbage.
// ctermIdentityRe matches CTerm's reply to a bare Primary DA query (CSI c):
// "CSI = 67;84;101;114;109;<rev...> c" — 67;84;101;114;109 are, spelled out,
// literally the ASCII codes of the string "CTerm", followed by a dotted
// revision ID with dots turned into semicolons (e.g. "1;332" for "1.332").
// Confirmed against a real SyncTERM 1.10a session, which answered with
// exactly this when sent only a bare DA1 query — it is NOT a capability
// list, so a parser looking for "4" among CSI-?-prefixed params (the
// standard xterm/WezTerm/foot/mlterm DA1 convention) misreads it as "no
// sixel support" on every SyncTERM connection. Recognizing the identity
// string itself is enough: SyncTERM has supported sixel since its earliest
// releases, so seeing "CTerm" here is sufficient proof on its own.
var ctermIdentityRe = regexp.MustCompile(`\x1b\[=67;84;101;114;109;`)

// sixelParamsHave4 scans resp for a standard Primary Device Attributes
// reply (CSI ? Pn(;Pn)* c — xterm, WezTerm, foot, mlterm, etc., where "4"
// among the params means sixel) or CTerm's Device Attributes reply
// (CSI < 0 ; Ps... c, where 4 = "pixel operations (sixel/PPM) supported").
// Used as a fallback when the terminal isn't recognized via
// ctermIdentityRe.
func sixelParamsHave4(resp string) bool {
	for _, prefix := range []string{"[?", "[<"} {
		start := strings.Index(resp, prefix)
		if start < 0 {
			continue
		}
		rest := resp[start+len(prefix):]
		end := strings.Index(rest, "c")
		if end < 0 {
			continue
		}
		for _, p := range strings.Split(rest[:end], ";") {
			if strings.TrimSpace(p) == "4" {
				return true
			}
		}
	}
	return false
}

// probeSixel sends its query on out and reads the reply from in — both
// must be the real BBS transport (openBBSTransport's result), NOT
// hardcoded os.Stdout/os.Stdin. Real bug found live: an earlier version
// used os.Stdout/os.Stdin directly, which on Windows in Socket mode (the
// common Synchronet case) is a completely different descriptor from the
// actual door32.sys socket handle — the query never reached the client
// and the reply could never be seen, so every Socket-mode session
// reported "no sixel support" regardless of the client's real
// capability. See probe_windows.go's doc comment for the full story.
func probeSixel(in *bbsConn, out io.Writer) (bool, string) {
	// Two independent queries: bare Primary DA (CSI c) and CTerm Device
	// Attributes (CSI < c). See ctermIdentityRe and sixelParamsHave4 for
	// why both are needed — SyncTERM's plain DA1 reply doesn't carry
	// capability flags at all, only an identity string.
	out.Write([]byte("\x1b[c\x1b[<c"))
	buf := probeReadTimeout(in, 2*time.Second, func(b []byte) bool {
		return ctermIdentityRe.Match(b) || sixelParamsHave4(string(b)) || bytes.Count(b, []byte{'c'}) >= 2
	})
	resp := string(buf)
	log.Printf("sixel probe: raw response %q", resp)
	if resp == "" {
		return false, ""
	}
	if ctermIdentityRe.MatchString(resp) {
		return true, resp
	}
	return sixelParamsHave4(resp), resp
}

// showUnsupportedAndExit renders a graceful "your terminal doesn't speak
// sixel" screen and waits for a keypress before returning (so the user
// sees the message instead of a flash-exit).
// It writes to the real connection: v2.0 used stdout, which on Windows is the
// BBS's own console, so the caller just saw the door quit.
func showUnsupportedAndExit(in *bbsConn, out io.Writer) {
	fmt.Fprint(out, clear, hideCur)
	// center-ish ANSI-only error box
	top, left := 6, 10
	w := 60
	fmt.Fprint(out, mv(top, left), cBRed, tlD, repeat(hD, w-2), trD)
	for r := top + 1; r < top+8; r++ {
		fmt.Fprint(out, mv(r, left), vD, strings.Repeat(" ", w-2), mv(r, left+w-1), vD)
	}
	fmt.Fprint(out, mv(top+8, left), blD, repeat(hD, w-2), brD)

	fmt.Fprint(out, mv(top+1, left+2), cBYellow, boldS, "SIXEL-TV 9000", reset, cWhite)
	fmt.Fprint(out, mv(top+2, left+2), "Your terminal does not support Sixel graphics.")
	fmt.Fprint(out, mv(top+3, left+2), "This door requires ", cBCyan, "SyncTERM", cWhite, " or another sixel-")
	fmt.Fprint(out, mv(top+4, left+2), "capable client (foot, WezTerm, xterm -ti 340, mlterm).")
	fmt.Fprint(out, mv(top+5, left+2), cGray, "Tested terminals that WON'T work here:")
	fmt.Fprint(out, mv(top+6, left+2), cGray, "  NetRunner, MagiTerm, IGTerm, classic PuTTY")
	fmt.Fprint(out, mv(top+7, left+2), cBYellow, "press ENTER to disconnect", reset)

	// pause for any key / enter, with a 30s ceiling so we don't hang
	probeReadTimeout(in, 30*time.Second, func([]byte) bool { return true })
	fmt.Fprint(out, reset, showCur, "\r\n")
}

// ---------- line editor (raw-mode BBS terminals don't local-echo) ----------

// onButtonClick, if non-nil, is called whenever readLine recognizes a
// channel-button activation — either a plain left-click (SGR mouse report)
// landing on one of the two button regions in the TV art, or the Up/Down
// arrow keys as a keyboard equivalent (see mouse.go). btn is btnUp or
// btnDown. Returning true tells readLine to abort the read immediately,
// discarding whatever partial text was typed, and return ("", nil) — same
// as the caller would see from a bare Enter with an empty buffer. Callers
// that don't care about button activations (e.g. library.go's add/edit
// sub-prompts) pass nil, in which case clicks/arrow keys are silently
// ignored and reading continues normally.
func readLine(r *bufio.Reader, w io.Writer, row, col, maxLen int, onButtonClick func(btn int) bool) (string, error) {
	// RDQ3-style simple line editor: position cursor at input field, echo
	// each printable key as it's typed, handle backspace with the classic
	// "\b \b" three-byte sequence. No redraws. Matches how RDQ3 and most
	// native DOOR32.SYS doors work over socket-stdio.
	fmt.Fprint(w, mv(row, col), "\x1b[K", showCur)
	var buf []byte
	backspace := func() {
		if len(buf) > 0 {
			buf = buf[:len(buf)-1]
			fmt.Fprint(w, "\b \b")
		}
	}
	// triggerButton reports whether onButtonClick wants the read aborted;
	// readLine's callers all handle that identically, so this is just a
	// convenience wrapper around the nil-check every call site would
	// otherwise need to repeat.
	triggerButton := func(btn int) bool {
		return onButtonClick != nil && onButtonClick(btn)
	}
	for {
		b, err := r.ReadByte()
		if err != nil {
			fmt.Fprint(w, hideCur)
			return string(buf), err
		}
		switch {
		case b == '\r' || b == '\n':
			// CRLF handling: if there's already another byte buffered and it's
			// a \n, consume it. DON'T call Peek unconditionally — that blocks
			// waiting for a byte that may never come (SyncTERM sends plain \r
			// for Enter), making the user press Enter twice.
			if b == '\r' && r.Buffered() > 0 {
				if nb, _ := r.Peek(1); len(nb) > 0 && nb[0] == '\n' {
					r.ReadByte()
				}
			}
			fmt.Fprint(w, hideCur)
			return string(buf), nil
		case b == 8 || b == 127:
			// Ctrl-H (0x08) and DEL (0x7F) both mean "delete left"
			backspace()
		case b == 3: // Ctrl-C
			fmt.Fprint(w, hideCur)
			return "", io.EOF
		case b == 27:
			// ESC + CSI sequence (e.g. arrow keys, ESC[3~ forward-delete, SGR
			// mouse reports). We block for the next byte here — an earlier
			// version of this bailed out immediately if nothing was ALREADY
			// buffered (on the theory that a real sequence's bytes always
			// arrive together in one read), but that's not reliable in
			// practice: reproduced live where a sequence's tail arrived in
			// a separate read from its "ESC[", leaving fragments like
			// "[<0;66;8m" to fall through the switch below and get typed
			// into the search box as literal garbage. (A sleep-then-recheck
			// "grace period" was tried here too and doesn't actually work —
			// sleeping doesn't populate bufio.Reader's internal buffer, only
			// a real read call does, so re-checking r.Buffered() afterward
			// just sees the same stale state.)
			//
			// The cost of blocking unconditionally: a genuine standalone
			// Escape keypress (already a no-op in this UI — nothing here
			// has ever treated bare ESC as a command) followed immediately
			// by another keystroke can eat that next keystroke too, forcing
			// a retype. That's a narrow, self-correcting inconvenience;
			// leaving every real CSI sequence to a race that can dump
			// garbage into the search box is worse. Deliberately not using
			// SetReadDeadline for this — see probe_unix.go for why that API
			// is unreliable on this door's exec'd/inherited fds on Linux,
			// and it's also not reliable on Windows stdio.
			b2, err := r.ReadByte()
			if err != nil {
				fmt.Fprint(w, hideCur)
				return string(buf), err
			}
			if b2 != '[' {
				continue
			}
			// Once ESC[ is confirmed, we're unambiguously inside a real CSI
			// sequence — its terminator is guaranteed to arrive eventually,
			// so block (via the normal ReadByte call, no r.Buffered() gate)
			// rather than bailing early. This matters more than it looks:
			// unlike a single keypress (which a terminal always sends as one
			// atomic burst), a mouse click's press and release are genuinely
			// separate physical events and routinely land in separate
			// network reads — bailing here on a still-arriving release
			// event left its tail (e.g. ";8m") to fall through and get
			// typed into the search box as literal garbage. Capped at 64
			// bytes (any real CSI sequence here is under 16) so a
			// broken/hostile client sending an unterminated sequence can't
			// block this goroutine indefinitely.
			var seq []byte
			for len(seq) < 64 {
				bN, err := r.ReadByte()
				if err != nil {
					break
				}
				// 0x40..0x7E is the "final byte" of a CSI sequence
				if bN >= 0x40 && bN <= 0x7E {
					seq = append(seq, bN)
					break
				}
				seq = append(seq, bN)
			}

			// SGR mouse report (mode 1006): "<Pb;Px;Py" + M (press) or m
			// (release). Only plain, unmodified left-clicks (btn == 0) that
			// land on a button region and that a caller actually wants
			// (triggerButton) end the read; anything else (release events,
			// clicks elsewhere, modifier-held clicks) is just discarded like
			// any other unrecognized CSI sequence — never leaks into buf.
			if len(seq) > 0 && seq[0] == '<' {
				if btnNum, cCol, cRow, press, ok := parseSGRMouse(seq); ok && press && btnNum == 0 {
					if which := buttonAt(cCol, cRow); which != 0 && triggerButton(which) {
						fmt.Fprint(w, hideCur)
						return "", nil
					}
				}
				continue
			}

			switch string(seq) {
			case "3~": // forward-delete on some keyboards, treated as backspace
				backspace()
			case "A": // Up arrow — keyboard equivalent of the channel-up button
				if triggerButton(btnUp) {
					fmt.Fprint(w, hideCur)
					return "", nil
				}
			case "B": // Down arrow — keyboard equivalent of the channel-down button
				if triggerButton(btnDown) {
					fmt.Fprint(w, hideCur)
					return "", nil
				}
			}
		case b >= 32 && b < 127:
			if len(buf) < maxLen {
				buf = append(buf, b)
				w.Write([]byte{b})
			}
		}
	}
}

// ---------- spinner ----------

// spinner animates on row/col until stop is closed, then clears the row and
// signals wg.Done(). Callers MUST wg.Wait() after close(stop) before writing
// to the same row themselves — closing stop only requests a stop, it
// doesn't block until the goroutine has actually noticed and returned
// (spinner can be mid-Sleep when stop closes, up to one 100ms tick behind).
// Skipping the wait races the spinner's own writes against whatever the
// caller draws next, corrupting output — this was silently trashing the
// "now playing" status line every time (visible as truncated text like
// "AUDIO" cut short) before wg.Wait() was added here.
func spinner(w io.Writer, row, col int, msg string, stop <-chan struct{}, wg *sync.WaitGroup) {
	defer wg.Done()
	frames := []string{"\xB0", "\xB1", "\xB2", "\xDB", "\xB2", "\xB1"}
	i := 0
	for {
		select {
		case <-stop:
			fmt.Fprint(w, mv(row, col), "\x1b[K")
			return
		default:
			fmt.Fprint(w, mv(row, col), cBYellow, frames[i%len(frames)], " ", cGray, msg, reset)
			i++
			time.Sleep(100 * time.Millisecond)
		}
	}
}

// ---------- out-of-band browser audio (fallback) ----------
//
// SyncTERM 1.10+'s native audio mixer (audio_syncterm.go) is the primary
// path. This is the fallback for everything else — older SyncTERM, or any
// other sixel-capable terminal — so those clients still get sound instead
// of silence. A tiny HTTP server transcodes the audio track to MP3 on the
// fly; the door shows a short URL the user opens on their phone or a
// second window.
//
// Sync: earlier versions of this always started the browser stream at
// 0:00, so a user opening the link N seconds after playback started heard
// audio N seconds behind the video. registerAudio records the wall-clock
// moment playback began; audioHandler computes how much time has elapsed
// since then and skips the transcoded output ahead by that much before
// streaming, so audio picks up roughly where the video already is instead
// of restarting from the beginning.
//
// Deployment: sysop sets SIXELDOOR_HOSTNAME to a reachable hostname and
// optionally SIXELDOOR_AUDIO_PORT (default 18080).

type audioRegEntry struct {
	media     *mediaSource
	startedAt time.Time
}

var audioReg = struct {
	sync.Mutex
	m map[string]audioRegEntry // token → what is playing and since when
}{m: make(map[string]audioRegEntry)}

var audioURLBase = "" // e.g. "http://bbs.example.com:18080/a/" — empty disables the fallback

func genToken() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// registerAudio records media as having started playing "now" and returns a
// token the browser endpoint can look up later to figure out how far to
// seek ahead for sync.
func registerAudio(media *mediaSource) string {
	audioReg.Lock()
	defer audioReg.Unlock()
	tok := genToken()
	audioReg.m[tok] = audioRegEntry{media: media, startedAt: time.Now()}
	return tok
}

// unregisterAudio ends a link once its video is over.
func unregisterAudio(tok string) {
	audioReg.Lock()
	defer audioReg.Unlock()
	delete(audioReg.m, tok)
}

func lookupAudio(tok string) (audioRegEntry, bool) {
	audioReg.Lock()
	defer audioReg.Unlock()
	e, ok := audioReg.m[tok]
	return e, ok
}

func audioHandler(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimPrefix(r.URL.Path, "/a/")
	entry, ok := lookupAudio(tok)
	if !ok {
		http.NotFound(w, r)
		return
	}
	elapsed := time.Since(entry.startedAt)
	log.Printf("browser audio: start, %.0fs in, for %s", elapsed.Seconds(), r.RemoteAddr)

	// -ss after -i decodes and throws away the part already played. Seeking
	// properly would need a file, and this is a download in progress.
	args := []string{"-hide_banner", "-loglevel", "error", "-i", "pipe:0", "-vn"}
	if elapsed > 0 {
		args = append(args, "-ss", fmt.Sprintf("%.3f", elapsed.Seconds()))
	}
	args = append(args, "-c:a", "libmp3lame", "-b:a", "128k", "-f", "mp3", "pipe:1")
	yt, _ := entry.media.download(audioFormat)
	pl, err := startPipeline("browser audio", yt, args, true, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer pl.stop()
	defer log.Printf("browser audio: end")

	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "no-cache")
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 4096)
	for {
		n, err := pl.out.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			return
		}
	}
}

// audioPorts is how many ports in a row to try, one per node in use.
const audioPorts = 16

// startAudioServer starts the browser audio server and sets audioURLBase.
// Only called for callers without SyncTERM's own sound, so others don't hold
// a port. Each node is its own process and needs its own port: the first free
// one from SIXELDOOR_AUDIO_PORT up. v2.0 gave the second caller a random port,
// which no firewall would have open.
func startAudioServer() {
	host := strings.TrimSpace(os.Getenv("SIXELDOOR_HOSTNAME"))
	if host == "" || host == "bbs.example.com" {
		log.Printf("browser audio: off, SIXELDOOR_HOSTNAME isn't set")
		return
	}
	first := 18080
	if n, err := strconv.Atoi(os.Getenv("SIXELDOOR_AUDIO_PORT")); err == nil && n > 0 && n < 65536-audioPorts {
		first = n
	}
	var ln net.Listener
	var err error
	port := first
	for ; port < first+audioPorts; port++ {
		if ln, err = net.Listen("tcp", ":"+strconv.Itoa(port)); err == nil {
			break
		}
	}
	if err != nil {
		log.Printf("browser audio: off, ports %d-%d are all busy: %v", first, first+audioPorts-1, err)
		return
	}
	audioURLBase = fmt.Sprintf("http://%s:%d/a/", host, port)
	mux := http.NewServeMux()
	mux.HandleFunc("/a/", audioHandler)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("browser audio: %v", err)
		}
	}()
	log.Printf("browser audio: %s", audioURLBase)
}

// ---------- search ----------

type searchResult struct {
	id       string
	title    string
	duration int // seconds
	uploader string
}

// searchYouTube runs yt-dlp "ytsearch10:<query>" and parses the results.
// --flat-playlist avoids resolving each video (fast; ~1-2s total).
func searchYouTube(query string) ([]searchResult, error) {
	log.Printf("search: %q", query)
	out, err := runYtdlp(45*time.Second, "--no-warnings", "--flat-playlist",
		"--print", "%(id)s\t%(title)s\t%(duration)s\t%(uploader)s",
		"--", "ytsearch10:"+query)
	if err != nil {
		return nil, fmt.Errorf("search failed: %v", err)
	}
	var results []searchResult
	for _, ln := range strings.Split(strings.TrimSpace(strings.ReplaceAll(string(out), "\r", "")), "\n") {
		if ln == "" {
			continue
		}
		parts := strings.SplitN(ln, "\t", 4)
		if len(parts) < 4 {
			continue
		}
		// yt-dlp prints duration as a float ("42898.0") or "NA"
		dur := 0
		if f, err := strconv.ParseFloat(parts[2], 64); err == nil {
			dur = int(f)
		}
		results = append(results, searchResult{
			id: parts[0], title: parts[1], duration: dur, uploader: parts[3],
		})
	}
	log.Printf("search returned %d results", len(results))
	return results, nil
}

// asciiOnly strips any character outside printable ASCII. YouTube titles
// routinely contain UTF-8 emoji, em-dashes, bullets and smart quotes which
// SyncTERM renders as CP437 garbage like "ΓÇó" or "≡fÉf". Dropping them is
// cheap and keeps the layout's byte count equal to its visible width.
func asciiOnly(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 32 && r < 127:
			b.WriteRune(r)
		case r == '\t':
			b.WriteByte(' ')
		}
	}
	return strings.TrimSpace(b.String())
}

// showSearchResults shows results as a channel guide. Returns the chosen index
// (0..len-1) or -1 if cancelled.
func showSearchResults(out io.Writer, in *bufio.Reader, results []searchResult) int {
	titles := make([]string, len(results))
	for i, r := range results {
		titles[i] = r.title
		if r.duration > 0 {
			titles[i] = fmt.Sprintf("%7s  %s", clockText(r.duration), r.title)
		} else {
			titles[i] = "   LIVE  " + r.title
		}
	}
	return showMenu(out, in, "CHANNEL GUIDE", fmt.Sprintf("%d results", len(results)), "select a channel...", titles)
}

// clockText formats seconds as 4:05 or 1:02:03.
func clockText(secs int) string {
	if secs >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", secs/3600, secs/60%60, secs%60)
	}
	return fmt.Sprintf("%d:%02d", secs/60, secs%60)
}

const menuPage = 10

// showMenu paints a numbered list inside the TV screen, ten to a page, and
// returns the chosen index or -1.
func showMenu(out io.Writer, in *bufio.Reader, heading, count, status string, titles []string) int {
	pages := (len(titles) + menuPage - 1) / menuPage
	page := 0
	innerW := screenRight - screenLeft - 1
	titleW := innerW - 4 // " N  " comes first
	for {
		clearScreenArea(out)
		if pages > 1 {
			count = fmt.Sprintf("page %d of %d", page+1, pages)
		}
		used := len(heading) + len(count) + 3
		fmt.Fprint(out, bgBlack, mv(screenTop+1, screenLeft+1), cBYellow, boldS, " ", heading, " ",
			reset, cGray, count, " ", repeat("\xC4", maxInt(0, innerW-used)), reset)

		first := page * menuPage
		shown := titles[first:]
		if len(shown) > menuPage {
			shown = shown[:menuPage]
		}
		for i, t := range shown {
			pad := len(t) - len(strings.TrimLeft(t, " "))
			title := trunc(repeat(" ", pad)+asciiOnly(t), titleW)
			fmt.Fprint(out, mv(screenTop+2+i, screenLeft+1),
				fmt.Sprintf(" %s%d%s  %-*s%s", cBCyan, (i+1)%10, cWhite, titleW, title, reset))
		}
		hint := "press 1-9 or 0 for #10,  Q = back"
		if pages > 1 {
			hint = "1-9, 0 = #10,  N = next, P = previous,  Q = back"
		}
		fmt.Fprint(out, mv(screenTop+3+len(shown), screenLeft+2), cGray, hint, reset)
		setStatus(out, cBYellow+status+reset)

		for repaint := false; !repaint; {
			b, err := in.ReadByte()
			if err != nil {
				return -1
			}
			switch {
			case b >= '0' && b <= '9':
				i := int(b - '1')
				if b == '0' {
					i = 9
				}
				if i < len(shown) {
					return first + i
				}
			case (b == 'n' || b == 'N') && page+1 < pages:
				page++
				repaint = true
			case (b == 'p' || b == 'P') && page > 0:
				page--
				repaint = true
			case b == 27:
				// Maybe just the end of a mouse click: see drainTrailingCSI.
				if !drainTrailingCSI(in) {
					return -1
				}
			case b == 'q' || b == 'Q' || b == 3:
				return -1
			}
		}
	}
}

// keyPump watches stdin during playback. When the user presses any of
// ENTER/Q/Ctrl-C/ESC, it closes the player's stopCh. Exits after one
// stop signal (so it doesn't eat bytes from the next prompt).
func keyPump(in *bufio.Reader, p *player) {
	for {
		b, err := in.ReadByte()
		if err != nil {
			p.stop() // the caller hung up, or the video ended and main wants the keys back
			return
		}
		switch b {
		case 27:
			// A leftover mouse report shouldn't stop playback — see
			// drainTrailingCSI. Confirmed live: a channel button's own
			// release event, arriving just as the video it triggered
			// started, was being misread as the user pressing Escape to
			// stop — killing freshly-started playback after 0 frames.
			// If it turns out to just be mouse noise, it's fully consumed
			// here and playback keeps going; only a genuine bare ESC
			// actually stops it.
			if drainTrailingCSI(in) {
				continue
			}
			p.stop()
			return
		case '\r', '\n', 'q', 'Q', 3:
			p.stop()
			return
		}
		// any other byte is ignored
	}
}

// drainBuffered empties any already-received bytes from a bufio.Reader.
// Used after menu key selections to prevent leftover CR/LF from firing
// the in-playback abort-key handler.
func drainBuffered(r *bufio.Reader) {
	if n := r.Buffered(); n > 0 {
		_, _ = r.Discard(n)
	}
}

func isURLLike(s string) bool {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		return true
	}
	// bare 11-char YouTube ID (no spaces, slashes, colons, quotes)
	if len(s) == 11 && !strings.ContainsAny(s, " \t/:?&\"'") {
		return true
	}
	return false
}

// normalizeYouTubeInput turns a bare 11-char YouTube video ID into a full
// watch URL; anything else (already a URL) passes through unchanged.
func normalizeYouTubeInput(s string) string {
	if len(s) == 11 && !strings.HasPrefix(s, "http") {
		return "https://www.youtube.com/watch?v=" + s
	}
	return s
}

// ---------- PPM frame reader ----------

// readPPM reads one binary (P6) PPM frame from r.
func readPPM(br *bufio.Reader) (*image.NRGBA, error) {
	// magic
	magic, err := readToken(br)
	if err != nil {
		return nil, err
	}
	if magic != "P6" {
		return nil, fmt.Errorf("bad PPM magic: %q", magic)
	}
	wTok, err := readToken(br)
	if err != nil {
		return nil, err
	}
	hTok, err := readToken(br)
	if err != nil {
		return nil, err
	}
	mTok, err := readToken(br)
	if err != nil {
		return nil, err
	}
	// readToken already consumed the whitespace after maxval; pixel data follows
	W, _ := strconv.Atoi(wTok)
	H, _ := strconv.Atoi(hTok)
	M, _ := strconv.Atoi(mTok)
	_ = M
	if W <= 0 || H <= 0 {
		return nil, fmt.Errorf("bad PPM dims")
	}
	raw := make([]byte, W*H*3)
	if _, err := io.ReadFull(br, raw); err != nil {
		return nil, err
	}
	img := image.NewNRGBA(image.Rect(0, 0, W, H))
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			i := (y*W + x) * 3
			j := img.PixOffset(x, y)
			img.Pix[j+0] = raw[i+0]
			img.Pix[j+1] = raw[i+1]
			img.Pix[j+2] = raw[i+2]
			img.Pix[j+3] = 255
		}
	}
	return img, nil
}

func readToken(br *bufio.Reader) (string, error) {
	// skip whitespace and comments
	for {
		b, err := br.ReadByte()
		if err != nil {
			return "", err
		}
		if b == '#' {
			for {
				c, err := br.ReadByte()
				if err != nil {
					return "", err
				}
				if c == '\n' {
					break
				}
			}
			continue
		}
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
			continue
		}
		var tok []byte
		tok = append(tok, b)
		for {
			c, err := br.ReadByte()
			if err != nil {
				return string(tok), err
			}
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				return string(tok), nil
			}
			tok = append(tok, c)
		}
	}
}

// ---------- main ----------

func main() {
	// Log to the platform temp dir (/tmp on Linux, %TEMP% on Windows).
	// CRITICAL: if we can't open a log file for ANY reason we must route
	// logs to io.Discard — otherwise log's default output is os.Stderr,
	// and Synchronet merges stderr into the door's socket, which means
	// every log line would appear on the user's screen.
	logPath := filepath.Join(os.TempDir(), "sixeldoor.log")
	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err == nil && lf != nil {
		log.SetOutput(lf)
		log.SetFlags(log.LstdFlags | log.Lmicroseconds)
		defer lf.Close()
	} else {
		log.SetOutput(io.Discard)
	}
	log.Printf("------- door start pid=%d logpath=%s -------", os.Getpid(), logPath)

	trimLog(lf)

	// Finding yt-dlp takes a second or two; do it while we talk to the terminal.
	go ytdlp()
	if exe, err := os.Executable(); runtime.GOOS == "windows" && err == nil {
		ffmpegPath = findTool("ffmpeg", []string{filepath.Join(filepath.Dir(exe), "ffmpeg.exe")})
	} else {
		ffmpegPath = findTool("ffmpeg", []string{"/usr/local/bin/ffmpeg", "/usr/bin/ffmpeg"})
	}
	log.Printf("SIXEL-TV %s, ffmpeg=%s", doorVersion, ffmpegPath)

	// Everything temporary goes in one folder that always gets removed.
	clearOldTemp()
	tmpDir, err := os.MkdirTemp("", tempPrefix)
	if err != nil {
		log.Printf("no temp folder: %v", err)
		return
	}
	defer removeTemp(tmpDir)

	// locate dropfile — search in priority order:
	//   1. -D/--dropfile/a bare positional command-line arg (Synchronet's
	//      %f, or whatever the BBS passes)
	//   2. DOOR32 env var (set by run.bat or sysop)
	//   3. door32.sys in CWD (some BBSes chdir into the dropfile dir)
	//   4. %MTEMP%\door32.sys  (Mystic puts dropfiles in the node temp dir
	//      and exposes its path via the MTEMP env var)
	//   5. door32.sys beside the running executable
	//   6. BBSDEV_DRP or DOORDROP_INI env vars, and other drop files in CWD
	// We log every candidate tried so the log makes it obvious why the
	// dropfile wasn't found when GUEST defaults take over. -N/-S let a BBS
	// (or a sysop testing by hand) pass node/socket directly instead of
	// via a dropfile file — see parseCLIArgs.
	cli := parseCLIArgs(os.Args[1:])

	var dropPath string
	if !cli.forceLocal {
		dropPath = cli.dropPath
		if dropPath != "" {
			log.Printf("dropfile: from arg = %q", dropPath)
		}
		if dropPath == "" {
			if v := os.Getenv("DOOR32"); v != "" {
				dropPath = v
				log.Printf("dropfile: from DOOR32 env = %q", dropPath)
			}
		}
		if dropPath == "" {
			var candidates []string
			candidates = append(candidates, "door32.sys", "DOOR32.SYS")
			if mtemp := os.Getenv("MTEMP"); mtemp != "" {
				candidates = append(candidates,
					filepath.Join(mtemp, "door32.sys"),
					filepath.Join(mtemp, "DOOR32.SYS"))
			}
			if exe, err := os.Executable(); err == nil {
				exeDir := filepath.Dir(exe)
				candidates = append(candidates,
					filepath.Join(exeDir, "door32.sys"),
					filepath.Join(exeDir, "DOOR32.SYS"))
			}
			candidates = append(candidates, os.Getenv("BBSDEV_DRP"), os.Getenv("DOORDROP_INI"),
				"BBSDEV.DRP", "bbsdev.drp", "DOORDROP.INI", "doordrop.ini", "DOOR.SYS", "door.sys")
			for _, c := range candidates {
				if c == "" {
					continue
				}
				if _, err := os.Stat(c); err == nil {
					dropPath = c
					log.Printf("dropfile: found at %q", c)
					break
				}
				log.Printf("dropfile: not at %q", c)
			}
		}
	}

	u := &userInfo{handle: "GUEST", realName: "Guest", timeLeft: 30, nodeNumber: 1}
	if cli.forceLocal {
		log.Printf("cli: -L/--local given - skipping dropfile search, using GUEST + stdio")
	} else if dropPath != "" {
		if loaded, err := loadDropfile(dropPath); err == nil {
			u = loaded
		} else {
			log.Printf("dropfile: load %q failed: %v - using GUEST defaults", dropPath, err)
		}
	} else {
		log.Printf("dropfile: NOT FOUND - using GUEST defaults; on Windows the door will use stdio and output will appear locally on the BBS console, not to the user")
	}

	if cli.node > 0 {
		log.Printf("cli: -N/--node overrides node %d -> %d", u.nodeNumber, cli.node)
		u.nodeNumber = cli.node
	}
	if cli.socketSet {
		log.Printf("cli: -S/--socket overrides socket %d -> %d (commType forced to 2; Windows only, ignored by the Linux transport)", u.socketFD, cli.socket)
		u.socketFD = cli.socket
		u.commType = 2
	}

	// Linux pty fix: a pty needs raw mode, or the kernel shows backspace as
	// "^H". Harmless when stdin isn't a terminal.
	if runtime.GOOS != "windows" && term.IsTerminal(int(os.Stdin.Fd())) {
		if oldState, err := term.MakeRaw(int(os.Stdin.Fd())); err == nil {
			defer term.Restore(int(os.Stdin.Fd()), oldState)
		} else {
			log.Printf("term.MakeRaw failed: %v (pty echo may still be on)", err)
		}
	}
	conn := openConn(u, tmpDir)
	defer conn.close()

	// Diagnostic: if SIXELDOOR_TEE=1 is set, tee every write to
	// /tmp/sixeldoor.out for debugging. Off by default.
	var out io.Writer = conn
	if os.Getenv("SIXELDOOR_TEE") == "1" {
		teePath := filepath.Join(os.TempDir(), "sixeldoor.out")
		if tf, err := os.OpenFile(teePath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644); err == nil {
			out = io.MultiWriter(conn, tf)
			defer tf.Close()
			log.Printf("teeing stdout to %s", teePath)
		}
	}
	in := bufio.NewReader(conn)
	cleanup := func() {
		fmt.Fprint(out, reset, showCur, mv(25, 1), "\r\n")
	}
	defer cleanup()

	// Catches Ctrl-C (SIGINT), a plain kill (SIGTERM), and a dropped
	// controlling terminal (SIGHUP — delivered when the BBS closes the
	// PTY/socket out from under us). killAllActiveCmds runs BEFORE
	// os.Exit deliberately: os.Exit skips every deferred function in the
	// whole process, so the normal per-pipeline defers that kill
	// yt-dlp/ffmpeg never run on this path — without this, a dropped
	// carrier mid-playback orphans those children instead of ending the
	// session cleanly.
	var leaving sync.Once
	leave := func(why string) {
		leaving.Do(func() {
			log.Printf("%s, stopping yt-dlp and ffmpeg and exiting", why)
			killAllActiveCmds()
			done := make(chan struct{})
			go func() {
				disableMouseReporting(out)
				cleanup()
				conn.close()
				close(done)
			}()
			select { // a dead connection must not keep us here
			case <-done:
			case <-time.After(5 * time.Second):
			}
			killAllActiveCmds()
			removeTemp(tmpDir)
			os.Exit(0)
		})
	}
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() { leave(fmt.Sprintf("received signal %v", <-sigCh)) }()
	go func() {
		// Normally main notices the hangup itself; this is for when it's busy.
		<-conn.gone
		time.Sleep(5 * time.Second)
		leave("the caller hung up")
	}()
	outMu := &sync.Mutex{}
	u.conn = conn
	go watchTime(conn, out, outMu, leave)

	// Probe for sixel support BEFORE drawing anything heavy.
	// Skipped if SIXELDOOR_SKIP_PROBE=1 (useful for test harnesses that
	// don't echo DA responses).
	if os.Getenv("SIXELDOOR_SKIP_PROBE") != "1" {
		ok, raw := probeSixel(conn, out)
		if !ok {
			log.Printf("sixel NOT detected (raw=%q), showing exit screen", raw)
			showUnsupportedAndExit(conn, out)
			return
		}
		log.Printf("sixel capability confirmed")
	}

	// Probe once per connection for SyncTERM 1.10+'s native PCM audio mixer.
	// Older SyncTERM (and any other sixel-capable terminal) simply won't
	// answer, and we fall back to silent video — no browser, no out-of-band
	// channel.
	var codecs []audioCodec // best first; empty for no sound
	if os.Getenv("SIXELDOOR_SKIP_PROBE") != "1" {
		codecs = probeAudioSupport(conn, out)
	}

	// Probe for JPEG XL support (video_jxl.go) — smaller, higher-quality
	// frames than sixel when both the client's CTerm build and this door's
	// own ffmpeg support it. Falls back to sixel otherwise.
	useJXL := false
	if os.Getenv("SIXELDOOR_SKIP_PROBE") != "1" {
		useJXL = ffmpegHasJXL() && probeJXLSupport(conn, out)
	}
	if useJXL {
		log.Printf("video renderer: jxl")
	} else {
		log.Printf("video renderer: sixel")
	}
	if len(codecs) == 0 {
		startAudioServer()
	}

	drawTV(out, u)
	sfxPowerOn(out)

	// Mouse click reporting (SGR mode) for the two channel-up/down buttons
	// in the TV art — see mouse.go. Purely additive: a client that doesn't
	// support it just never sends the sequences we watch for in readLine.
	// Disabled again on every exit from run() (quit, EOF, any other
	// return below) so raw mouse-report bytes don't leak into whatever
	// the BBS reads next once this door exits.
	enableMouseReporting(out)
	defer disableMouseReporting(out)

	// libraryCursor tracks which library entry the channel buttons are
	// currently on, so repeated up/down presses step through the list
	// instead of jumping around. -1 means "not tuned to anything yet" —
	// channel-down from there starts at entry 0, channel-up wraps to the
	// last entry, matching how a real channel dial has no "before
	// channel 1" state to get stuck in.
	libraryCursor := -1

	for {
		// redraw prompt row fresh — prompt label IS the hint, no separate
		// status-line text for idle (they'd overlap on row 25).
		drawPrompt(out, u)
		var clickedButton int
		input, err := readLine(in, out, promptRow, inputCol, inputMaxLen, func(btn int) bool {
			clickedButton = btn
			return true
		})
		if err != nil {
			return
		}
		// clear the text we just echoed so the prompt row stays tidy
		fmt.Fprint(out, mv(promptRow, inputCol), "\x1b[K")

		var url string
		fromLibrary := false
		if clickedButton != 0 {
			fromLibrary = true
			entries := loadLibrary()
			if len(entries) == 0 {
				setStatus(out, cGray+"library is empty - [A]dd a stream first"+reset)
				time.Sleep(1200 * time.Millisecond)
				drawUserInfo(out, u)
				continue
			}
			if clickedButton == btnUp {
				if libraryCursor <= 0 {
					libraryCursor = len(entries) - 1
				} else {
					libraryCursor--
				}
			} else {
				libraryCursor = (libraryCursor + 1) % len(entries)
			}
			drainBuffered(in)
			url = normalizeYouTubeInput(entries[libraryCursor].URL)
			sfxTune(out)
		} else {
			input = strings.TrimSpace(input)
			if input == "" {
				continue
			}
			if strings.EqualFold(input, "q") || strings.EqualFold(input, "quit") {
				sfxStop(out)
				fmt.Fprint(out, mv(promptRow, 1), "\x1b[K", mv(promptRow, 2),
					cGray, "TV cabinet art: MeaTLoTioN of thE qUAntUm wOrmhOlE BBS", reset)
				return
			}
			if strings.EqualFold(input, "a") || strings.EqualFold(input, "add") {
				if !canEditLibrary(u) {
					log.Printf("library: add denied - secLevel=%d, need %d (SIXELDOOR_LIBRARY_EDIT_SECLEVEL)", u.secLevel, libraryEditSecLevel())
					showFatal(out, in, u, "you don't have permission to add library entries")
					continue
				}
				if msg := addLibraryEntry(out, in, tmpDir); msg != "" {
					showFatal(out, in, u, msg)
					continue
				}
				drawTV(out, u)
				continue
			}
			if strings.EqualFold(input, "e") || strings.EqualFold(input, "edit") {
				if !canEditLibrary(u) {
					log.Printf("library: edit denied - secLevel=%d, need %d (SIXELDOOR_LIBRARY_EDIT_SECLEVEL)", u.secLevel, libraryEditSecLevel())
					showFatal(out, in, u, "you don't have permission to edit library entries")
					continue
				}
				entries := loadLibrary()
				idx := showLibrary(out, in, entries)
				if idx < 0 {
					drawTV(out, u)
					continue
				}
				drainBuffered(in)
				editLibraryEntry(out, in, entries[idx], tmpDir)
				drawTV(out, u)
				continue
			}
			sfxTune(out)

			// branch: library pick, direct URL/ID, or search
			if strings.EqualFold(input, "l") || strings.EqualFold(input, "lib") || strings.EqualFold(input, "library") {
				entries := loadLibrary()
				idx := showLibrary(out, in, entries)
				if idx < 0 {
					drawTV(out, u)
					continue
				}
				drainBuffered(in)
				libraryCursor = idx
				fromLibrary = true
				url = normalizeYouTubeInput(entries[idx].URL)
			} else if isURLLike(input) {
				url = normalizeYouTubeInput(input)
			} else {
				// search flow
				stop := make(chan struct{})
				var wg sync.WaitGroup
				wg.Add(1)
				go spinner(out, statusRow, 20, "searching YouTube...", stop, &wg)
				results, err := searchYouTube(input)
				close(stop)
				wg.Wait()
				if err != nil {
					showFatal(out, in, u, err.Error())
					continue
				}
				if len(results) == 0 {
					showFatal(out, in, u, "no results for: "+input)
					continue
				}
				idx := showSearchResults(out, in, results)
				if idx < 0 {
					// cancelled; go back to prompt
					drawTV(out, u)
					continue
				}
				// drain any trailing bytes from the selection (e.g. user
				// pressed "1" + ENTER — the \r would otherwise fire the
				// abort-key goroutine the instant playback starts, killing
				// video immediately)
				drainBuffered(in)
				url = "https://www.youtube.com/watch?v=" + results[idx].id
				sfxTune(out)
			}
		}

		media, err := resolveMedia(out, url, fromLibrary, tmpDir)
		if err != nil {
			showFatal(out, in, u, err.Error())
			continue
		}

		// clear "NO SIGNAL" area, play
		clearScreenArea(out)

		codec := audioCodec{}
		if len(codecs) > 0 {
			codec = codecs[0]
		}
		// The browser link is only for terminals without sound of their own.
		audioURL, token := "", ""
		if codec.name == "" && audioURLBase != "" {
			token = registerAudio(media)
			audioURL = audioURLBase + token
		}
		drawNowPlaying(out, trunc(asciiOnly(media.title), 30), codec.name, audioURL)

		p := newPlayer(out, outMu, media, useJXL, tmpDir)
		playErr := make(chan error, 1)
		go func() { playErr <- p.run() }()

		// Audio shares the player's stop channel so ENTER/Q/Ctrl-C cuts both
		// at once. Does nothing if this session has no usable codec.
		audio := newAudioStreamer(out, outMu, media, codecs, p.stopCh, tmpDir)
		audioDone := make(chan struct{})
		go func() {
			defer close(audioDone)
			audio.run()
		}()
		keysDone := make(chan struct{})
		go func() {
			defer close(keysDone)
			keyPump(in, p)
		}()

		perr := <-playErr
		p.stop()
		<-audioDone
		// Take the keyboard back from keyPump before anything else reads it.
		conn.interrupt()
		<-keysDone
		conn.clearInterrupt()
		unregisterAudio(token)
		codecs = audio.codecs // it drops WAV for good on a slow link

		drawUserInfo(out, u) // restore status row after playback
		if perr != nil {
			showFatal(out, in, u, perr.Error())
			continue
		}
		// redraw TV screen area with "no signal" again so the next prompt looks clean
		drawTV(out, u)
	}
}

func showFatal(out io.Writer, in *bufio.Reader, u *userInfo, msg string) {
	sfxError(out)
	clearScreenArea(out)
	lines := wrapError(msg, screenRight-screenLeft-3)
	r0 := screenTop + 2
	fmt.Fprint(out, cBRed, boldS, mv(r0, screenLeft+2), "ERROR", reset)
	for i, ln := range lines {
		if i >= screenBot-screenTop-3 {
			break
		}
		fmt.Fprint(out, mv(r0+1+i, screenLeft+2), cWhite, ln, reset)
	}
	setStatus(out, cBYellow+"press ENTER to continue"+reset)
	// "Any key" really does mean any key — but a leftover mouse report
	// (mouse reporting is on for the whole session) shouldn't dismiss this
	// error before the user's even seen it. See drainTrailingCSI (mouse.go)
	// for why: if it turns out to just be mouse noise, it's fully consumed
	// here and we keep waiting for an actual keypress instead of
	// dismissing on it.
	for {
		b, err := in.ReadByte()
		if err != nil {
			break
		}
		if b == 27 && drainTrailingCSI(in) {
			continue
		}
		break
	}
	drawTV(out, u)
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "\xAF"
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func wrapError(s string, width int) []string {
	// collapse whitespace, hard-wrap at width
	s = strings.Join(strings.Fields(s), " ")
	var out []string
	for len(s) > width {
		cut := width
		// try to break on a space
		if sp := strings.LastIndex(s[:width], " "); sp > 40 {
			cut = sp
		}
		out = append(out, s[:cut])
		s = strings.TrimSpace(s[cut:])
	}
	if s != "" {
		out = append(out, s)
	}
	return out
}
