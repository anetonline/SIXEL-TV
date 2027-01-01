package main

import (
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---------- SyncTERM 1.10+ native PCM audio ("Audio APCs") ----------
//
// Protocol: https://syncterm.net/cterm.html, "Audio APCs" section.
//
// Framing: an Application Program Command is ESC _ <body> ESC \ (APC ... ST).
// State/feature reports come back from the terminal as ESC [ = 7 ; <values...> n.
//
// SyncTERM keeps 256 per-session "patch slots" (decoded S16 stereo 44100Hz
// PCM buffers) and 16 mixer "channels" (0/1 are cterm-owned for ANSI music
// and RIP/OOII sfx; 2..15 are free for us). SyncTERM:A;LoadBlob decodes a
// base64 audio file (any container libsndfile understands) into a slot;
// SyncTERM:A;Queue moves that slot onto a channel's FIFO and empties the
// slot. Queued buffers play back-to-back on the terminal's own sample
// clock, so once something is queued its playback timing no longer depends
// on how fast we transmitted it — we only need to keep the channel fed
// far enough ahead that it never runs dry.
//
// We ship audio as a sequence of short, independently-decodable container
// files (ffmpeg's segment muxer), rather than one continuous stream, since
// LoadBlob decodes one self-contained file per call. Verified experimentally
// (see project notes) that ffmpeg's Ogg/Opus segments each carry their own
// OpusHead and decode standalone via libsndfile.

const (
	apcStart = "\x1b_"
	apcEnd   = "\x1b\\"

	audioChannel  = 2 // first APC-dedicated channel; channels 0/1 are cterm's
	audioSlotBase = 8 // scratch slot range, arbitrary but stays clear of low slots
	audioSlotN    = 8
)

func sendAPC(w io.Writer, body string) {
	fmt.Fprint(w, apcStart, body, apcEnd)
}

// audioCodec is one candidate container/codec we might ship audio as. sfMajor
// and sfMinor are libsndfile's SF_FORMAT_* major/subtype values (see Tables
// 14/15 in the CTerm manual) used to ask the client whether its libsndfile
// build can decode this pairing before we commit to it for the session.
type audioCodec struct {
	name       string
	sfMajor    int
	sfMinor    int
	ffmpegArgs []string // codec/format args; -i pipe:0 and segment path appended by caller
	ext        string
	// segDur is seconds per independently-encoded chunk (LoadBlob needs one
	// complete, standalone container per call — see the "why WAV is
	// preferred" note below). For compressed codecs this is a real
	// trade-off: longer chunks mean fewer encoder-reset seams per minute of
	// audio (each is a potential click/pop) but more startup latency and a
	// bigger single request. PCM has no encoder state to reset, so there's
	// no seam-frequency trade-off — short chunks are strictly better there
	// (lower startup latency, tighter sync, no downside).
	segDur float64
}

// Preference order: WAV/PCM16 first, then smallest-bandwidth-first among the
// compressed fallbacks. Compressed codecs lose here despite the bandwidth
// win because each chunk is encoded independently to satisfy LoadBlob's
// "one complete container per call" requirement, which resets the encoder's
// internal state at every chunk boundary — audible as a click/pop where
// chunks meet. PCM has no encoder state, so it doesn't have that problem at
// all. Confirmed against a real SyncTERM session: Opus produced periodic
// crackling that persisted even with SyncTERM's own crossfade (Queue's I=/X
// flags) enabled; switching to WAV was the actual fix. WAV costs ~10x the
// bandwidth of Opus — acceptable for a BBS door with no browser fallback
// competing for the connection, not necessarily for every deployment.
var candidateCodecs = []audioCodec{
	{
		name:       "wav",
		sfMajor:    1, // SF_FORMAT_WAV
		sfMinor:    2, // SF_FORMAT_PCM_16
		ffmpegArgs: []string{"-ar", "44100", "-ac", "2", "-c:a", "pcm_s16le", "-f", "segment", "-segment_format", "wav"},
		ext:        "wav",
		segDur:     1.5,
	},
	{
		name:       "opus",
		sfMajor:    32,  // SF_FORMAT_OGG
		sfMinor:    100, // SF_FORMAT_OPUS
		ffmpegArgs: []string{"-ar", "48000", "-ac", "2", "-c:a", "libopus", "-b:a", "64k", "-f", "segment", "-segment_format", "ogg"},
		ext:        "ogg",
		segDur:     6.0,
	},
	{
		name:       "vorbis",
		sfMajor:    32, // SF_FORMAT_OGG
		sfMinor:    96, // SF_FORMAT_VORBIS
		ffmpegArgs: []string{"-ar", "44100", "-ac", "2", "-c:a", "libvorbis", "-q:a", "4", "-f", "segment", "-segment_format", "ogg"},
		ext:        "ogg",
		segDur:     6.0,
	},
	{
		name:       "mp3",
		sfMajor:    35,  // SF_FORMAT_MPEG
		sfMinor:    130, // SF_FORMAT_MPEG_LAYER_III
		ffmpegArgs: []string{"-ar", "44100", "-ac", "2", "-c:a", "libmp3lame", "-b:a", "96k", "-f", "segment", "-segment_format", "mp3"},
		ext:        "mp3",
		segDur:     6.0,
	},
}

// audioReportRe matches one "ESC [ = 7 ; v ; v ; ... n" state/feature report.
var audioReportRe = regexp.MustCompile(`\x1b\[=7((?:;-?\d+)*)n`)

func parseAudioReports(buf []byte) [][]int {
	var out [][]int
	for _, m := range audioReportRe.FindAllSubmatch(buf, -1) {
		var nums []int
		for _, p := range strings.Split(string(m[1]), ";") {
			if p == "" {
				continue
			}
			if v, err := strconv.Atoi(p); err == nil {
				nums = append(nums, v)
			}
		}
		if len(nums) > 0 {
			out = append(out, nums)
		}
	}
	return out
}

// probeAudioSupport asks the terminal whether it has a SyncTERM-1.10-style
// libsndfile-backed audio mixer, and if so which container/codec pairing it
// can decode. Returns every one that works, best first, or none if unsupported or the
// terminal never answers — callers must treat that as "no audio available"
// and continue in silent/video-only mode, exactly like older SyncTERM or any
// other sixel-capable terminal without this extension.
//
// r and w must be the real BBS transport (openBBSTransport's result) —
// see probeSixel's doc comment in main.go for why this matters (same
// underlying bug, same fix, shared probeReadTimeout).
func probeAudioSupport(r *bbsConn, w io.Writer) []audioCodec {
	sendAPC(w, "SyncTERM:Q;libsndfile")
	for _, c := range candidateCodecs {
		sendAPC(w, fmt.Sprintf("SyncTERM:Q;libsndfileFormat;%d;%d", c.sfMajor, c.sfMinor))
	}
	wantReports := 1 + len(candidateCodecs)

	buf := probeReadTimeout(r, 2*time.Second, func(b []byte) bool {
		return len(parseAudioReports(b)) >= wantReports
	})
	log.Printf("audio probe: raw=%q", buf)

	libsndfileOK := false
	formatOK := make(map[[2]int]bool)
	for _, r := range parseAudioReports(buf) {
		// r[0] is the feature ID (100=libsndfile presence, 101=format check).
		switch {
		case r[0] == 100 && len(r) >= 2:
			libsndfileOK = r[1] == 1
		case r[0] == 101 && len(r) >= 4:
			formatOK[[2]int{r[1], r[2]}] = r[3] == 1
		}
	}
	if !libsndfileOK {
		log.Printf("audio probe: no libsndfile on client, audio disabled")
		return nil
	}
	want := strings.ToLower(os.Getenv("SIXELDOOR_AUDIO_CODEC"))
	var ok []audioCodec
	for _, c := range candidateCodecs {
		if formatOK[[2]int{c.sfMajor, c.sfMinor}] && (want == "" || want == c.name) {
			ok = append(ok, c)
		}
	}
	if len(ok) == 0 {
		log.Printf("audio probe: libsndfile present but none of our formats (SIXELDOOR_AUDIO_CODEC=%q) work, audio disabled", want)
		return nil
	}
	log.Printf("audio probe: using codec %s, %d more possible", ok[0].name, len(ok)-1)
	return ok
}

// audioStreamer transcodes a YouTube URL's audio track into short
// standalone chunks and feeds them to SyncTERM as they become ready, paced
// to stay a couple of chunks ahead of real time (not race arbitrarily far
// ahead — that would just pile megabytes of decoded PCM into the client's
// memory for no benefit, since playback timing is governed by the client's
// own sample clock once a buffer is queued).
type audioStreamer struct {
	w      io.Writer
	mu     *sync.Mutex // shared with the video player so writes never interleave
	media  *mediaSource
	codecs []audioCodec // best first; empty for no sound. Shrinks if the link is slow
	stopCh <-chan struct{}
	tmpDir string
	skip   time.Duration // how far into the track to start
}

func newAudioStreamer(w io.Writer, mu *sync.Mutex, media *mediaSource, codecs []audioCodec, stopCh <-chan struct{}, tmpDir string) *audioStreamer {
	return &audioStreamer{w: w, mu: mu, media: media, codecs: codecs, stopCh: stopCh, tmpDir: tmpDir}
}

// audioEnd is why a run of the audio pipeline finished.
type audioEnd int

const (
	audioOver    audioEnd = iota // the track ended, or the download failed
	audioStopped                 // the caller stopped it, or there's nothing to play
	audioTooSlow                 // the connection can't keep up with this codec
)

// audioMaxAttempts bounds retries when yt-dlp fails outright (0 chunks
// produced) — observed in practice as an intermittent YouTube-side 403.
// Matches player.playerMaxAttempts: video and audio each make their own,
// independent yt-dlp call for the same URL, and which one (if either) gets
// throttled on a given attempt varies — on one real session it was video
// that failed out while audio's call succeeded; on another it was the
// reverse. Same attempt count on both sides now, for the same reason on
// both sides. Retrying is only safe/useful for a clean "produced nothing at
// all" failure; once real chunks have started flowing we let whatever
// happens next play out rather than restarting the track from 0
// mid-playback.
const audioMaxAttempts = 5

// run does nothing if the session has no usable codec (audio unsupported by
// the client). Otherwise it blocks until stopCh closes or the track ends.
func (a *audioStreamer) run() {
	if len(a.codecs) == 0 {
		return
	}
	flush := func() {
		a.mu.Lock()
		sendAPC(a.w, fmt.Sprintf("SyncTERM:A;Flush;C=%d", audioChannel))
		a.mu.Unlock()
	}
	defer flush()

	for attempt := 1; attempt <= audioMaxAttempts; attempt++ {
		began := time.Now()
		chunks, gen, end := a.runOnce()
		if end == audioTooSlow {
			// WAV takes about 235 KB a second. On a link that can't carry it
			// the picture all but stops, so carry on in a compressed codec
			// from where the video is now.
			a.skip += time.Since(began) + time.Second
			a.codecs = a.codecs[1:]
			log.Printf("audio: this connection is too slow for WAV, switching to %s", a.codecs[0].name)
			flush()
			attempt = 0
			continue
		}
		if end == audioStopped || chunks > 0 || attempt == audioMaxAttempts {
			return
		}
		log.Printf("audio: attempt %d/%d produced no chunks, retrying", attempt, audioMaxAttempts)
		select {
		case <-time.After(time.Second):
		case <-a.stopCh:
			return
		}
		a.media.failed(gen, attempt)
	}
}

// runOnce spawns one yt-dlp|ffmpeg pipeline attempt and streams whatever
// chunks it produces until the track ends, ffmpeg/yt-dlp fails, or stopCh
// closes. Returns how many chunks were successfully queued and whether the
// caller asked to stop (as opposed to the pipeline just ending/failing on
// its own) — run() uses both to decide whether a retry is warranted.
func (a *audioStreamer) runOnce() (chunks, gen int, end audioEnd) {
	codec := a.codecs[0]
	// About 12 seconds unpacked at a time. v2.0 unpacked the whole track at
	// once, which for WAV is 10 MB a minute.
	files, err := newSegments(a.tmpDir, "audio", codec.ext, int(12/codec.segDur)+2)
	if err != nil {
		log.Printf("audio: %v", err)
		return 0, 0, audioOver
	}
	defer os.RemoveAll(files.dir)

	yt, gen := a.media.download(audioFormat)
	args := []string{"-hide_banner", "-loglevel", "error", "-i", "pipe:0", "-vn"}
	if a.skip > 0 {
		args = append(args, "-ss", fmt.Sprintf("%.3f", a.skip.Seconds()))
	}
	args = append(args, codec.ffmpegArgs...)
	args = append(args, "-segment_time", fmt.Sprintf("%.3f", codec.segDur), "-reset_timestamps", "1", files.template())
	pl, err := startPipeline("audio", yt, args, false, files.tooFarAhead)
	if err != nil {
		log.Printf("audio: %v", err)
		return 0, gen, audioOver
	}
	defer pl.stop()

	start := time.Now()
	slot := audioSlotBase
	idx := 0
	for {
		select {
		case <-a.stopCh:
			log.Printf("audio: stopped after %d chunks", idx)
			return idx, gen, audioStopped
		default:
		}

		data, ok := waitForSegment(files.path, idx, pl.done, a.stopCh)
		if !ok {
			log.Printf("audio: ended after %d chunks", idx)
			if idx == 0 && strings.Contains(pl.problem().Error(), "does not contain any stream") {
				log.Printf("audio: this video has no sound")
				return 0, gen, audioStopped // trying again won't help
			}
			return idx, gen, audioOver
		}

		files.drop(idx)
		b64 := base64.StdEncoding.EncodeToString(data)
		a.mu.Lock()
		sendAPC(a.w, fmt.Sprintf("SyncTERM:A;LoadBlob;S=%d;%s", slot, b64))
		// Plain hard-cut queue — no I=/X (crossfade). Tried that here to
		// smooth the encoder-state-reset seam between independently-encoded
		// chunks; made the crackling worse in practice. Confirmed why by
		// reading SyncTERM's own audio_apc.c: a Queue crossfade only decays
		// the outgoing buffer via a *separate*, deliberately-silent
		// crossfade buffer queued behind it — bare X on a normal Queue call
		// (what we were sending) fades the new buffer in without that
		// matched fade-out, so for a moment both buffers play at once,
		// transiently louder than normal right at the seam. That reads as a
		// pop, consistent with what got reported. Reverted; the real fix is
		// candidateCodecs preferring WAV — see its comment.
		sendAPC(a.w, fmt.Sprintf("SyncTERM:A;Queue;C=%d;S=%d", audioChannel, slot))
		a.mu.Unlock()

		slot = audioSlotBase + (idx+1)%audioSlotN
		idx++

		// Everything sent so far should last until here. Well past that, the
		// caller is hearing gaps.
		if codec.name == "wav" && len(a.codecs) > 1 && idx >= 2 &&
			time.Since(start) > time.Duration(float64(idx)*codec.segDur*float64(time.Second))+1500*time.Millisecond {
			return idx, gen, audioTooSlow
		}

		// Stay ~2 chunks ahead of wall-clock time, no further: enough
		// lookahead to absorb jitter without front-loading the whole
		// track. Tried gating this on the video player's own measured
		// progress instead (to stop audio from drifting ahead of a video
		// that's falling behind real-time) — reverted, twice: a tight
		// per-chunk gate stalled audio in lockstep with every video
		// hiccup (network jitter, occasional slow writes), starving
		// SyncTERM's channel — audible as "breaking up". A looser
		// drift-only guard was safer in principle but could still stall
		// audio for a long stretch waiting on a video that hadn't even
		// started yet (e.g. still retrying a failed download), which
		// reads as "no sound at all". A wall clock has no jitter and no
		// dependency on video's own startup timing, so it's what
		// reliably keeps the channel fed. This reintroduces the
		// possibility of audio finishing a long, badly bandwidth-bound
		// video's real timeline before the video does — a real but
		// smaller problem than silence.
		target := start.Add(time.Duration(float64(idx-2) * codec.segDur * float64(time.Second)))
		if d := time.Until(target); d > 0 {
			select {
			case <-time.After(d):
			case <-a.stopCh:
				return idx, gen, audioStopped
			}
		}
	}
}

// waitForSegment blocks until chunk idx is fully written (proven by the
// *next* chunk appearing) or ffmpeg exits (meaning idx is the final, still
// possibly-partial chunk). Returns ok=false when there is nothing left to
// read, either because the track ended or the caller asked us to stop.
func waitForSegment(segPath func(int) string, idx int, ffDone <-chan struct{}, stopCh <-chan struct{}) ([]byte, bool) {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(segPath(idx + 1)); err == nil {
			data, err := os.ReadFile(segPath(idx))
			if err != nil {
				return nil, false
			}
			return data, true
		}
		select {
		case <-ffDone:
			// ffmpeg exited: give the filesystem a moment to settle, then
			// treat whatever landed as the final chunk.
			time.Sleep(50 * time.Millisecond)
			if data, err := os.ReadFile(segPath(idx)); err == nil && len(data) > 0 {
				return data, true
			}
			return nil, false
		case <-stopCh:
			return nil, false
		case <-ticker.C:
		}
	}
}
