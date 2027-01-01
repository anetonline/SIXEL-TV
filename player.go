package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"os"
	"regexp"
	"strconv"
	"sync"
	"time"

	sixel "github.com/mattn/go-sixel"
)

// ---------- player: yt-dlp | ffmpeg → sixel or JPEG XL frames ----------
//
// The only control during playback is ENTER / Q / ESC / Ctrl-C, which stop
// it. A seek/pause variant was tried in v1 and key handling made it unreliable.

type player struct {
	w      io.Writer
	media  *mediaSource
	fps    int
	width  int
	height int
	colors int
	absRow int
	absCol int
	mu     *sync.Mutex // shared with the audio streamer so writes never interleave
	stopCh chan struct{}
	once   sync.Once
	useJXL bool // smaller, better-looking frames when the client can draw them
	tmpDir string
}

// fpsEnvOverride reads a SIXELDOOR_*_FPS setting, ignoring anything that isn't
// a positive whole number.
func fpsEnvOverride(name string, def int) int {
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 || n > 30 {
		log.Printf("%s=%q should be 1 to 30, using %d", name, v, def)
		return def
	}
	return n
}

// The frame rate is a ceiling, not a promise: frameClock skips frames when the
// caller's connection or this machine can't keep up.
func newPlayer(w io.Writer, mu *sync.Mutex, media *mediaSource, useJXL bool, tmpDir string) *player {
	fps := fpsEnvOverride("SIXELDOOR_SIXEL_FPS", 5)
	if useJXL {
		fps = fpsEnvOverride("SIXELDOOR_JXL_FPS", 10)
	}
	return &player{
		w: w, mu: mu, media: media, fps: fps,
		width: videoWidth, height: videoHeight, colors: 32,
		absRow: videoRow, absCol: videoCol,
		stopCh: make(chan struct{}), useJXL: useJXL, tmpDir: tmpDir,
	}
}

func (p *player) stop() { p.once.Do(func() { close(p.stopCh) }) }

func (p *player) stopped() bool {
	select {
	case <-p.stopCh:
		return true
	default:
		return false
	}
}

// frameClock decides when each frame is due and which ones to skip.
//
// v2.0 drew every frame however late it was, so on a slow link the video ran
// in slow motion and the sound finished first. Skipping late frames keeps the
// picture at the right speed and next to the sound.
type frameClock struct {
	fps   int
	start time.Time
}

// due is the newest frame that should be showing at t.
func (c *frameClock) due(t time.Time) int {
	return int(t.Sub(c.start) * time.Duration(c.fps) / time.Second)
}

// wait sleeps until frame i is due. It returns false if stopped first.
func (c *frameClock) wait(i int, stop <-chan struct{}) bool {
	d := time.Until(c.start.Add(time.Duration(i) * time.Second / time.Duration(c.fps)))
	if d <= 0 {
		return true
	}
	select {
	case <-time.After(d):
		return true
	case <-stop:
		return false
	}
}

// stalled restarts the clock at frame i, for when YouTube itself was slow:
// there are no newer frames to skip to.
func (c *frameClock) stalled(i int) {
	c.start = time.Now().Add(-time.Duration(i) * time.Second / time.Duration(c.fps))
}

// playerMaxAttempts bounds retries of a download that gives no picture at all.
// Once frames have been drawn we never start over.
const playerMaxAttempts = 5

func (p *player) run() error {
	var err error
	for attempt := 1; attempt <= playerMaxAttempts; attempt++ {
		if p.stopped() {
			return nil
		}
		var frames, gen int
		if p.useJXL {
			frames, gen, err = p.runOnceJXL()
		} else {
			frames, gen, err = p.runOnceSixel()
		}
		if frames > 0 || err == nil {
			return nil
		}
		log.Printf("player: attempt %d/%d gave no picture: %v", attempt, playerMaxAttempts, err)
		if attempt == playerMaxAttempts {
			break
		}
		select {
		case <-time.After(time.Second):
		case <-p.stopCh:
			return nil
		}
		p.media.failed(gen, attempt)
	}
	return err
}

func (p *player) scaleFilter() string {
	return fmt.Sprintf("fps=%d,scale=%d:%d:flags=bicubic", p.fps, p.width, p.height)
}

func (p *player) report(kind string, drawn, skipped int, began time.Time) {
	secs := time.Since(began).Seconds()
	if drawn == 0 || secs < 0.1 {
		log.Printf("player: %s, nothing drawn", kind)
		return
	}
	log.Printf("player: %s, %d frames drawn and %d skipped in %.0fs (%.1f fps of %d)",
		kind, drawn, skipped, secs, float64(drawn)/secs, p.fps)
}

// runOnceSixel plays through one yt-dlp | ffmpeg run as sixel. ffmpeg's output
// is a pipe, so it can't get far ahead of us.
func (p *player) runOnceSixel() (drawn, gen int, err error) {
	yt, gen := p.media.download(videoFormat)
	pl, err := startPipeline("video", yt, []string{
		"-hide_banner", "-loglevel", "error", "-i", "pipe:0", "-an",
		"-vf", p.scaleFilter(), "-f", "image2pipe", "-vcodec", "ppm", "pipe:1"}, true, nil)
	if err != nil {
		return 0, gen, err
	}
	defer pl.stop()
	finished := make(chan struct{})
	defer close(finished)
	go func() { // a read blocked on ffmpeg can't see stopCh
		select {
		case <-p.stopCh:
			killCmd(pl.ff)
		case <-finished:
		}
	}()

	br := bufio.NewReaderSize(pl.out, 1<<20)
	// go-sixel v0.0.5 leaves the picture size out of the sixel header, and
	// SyncTERM then draws it far too big. Put it in.
	var buf bytes.Buffer
	enc := sixel.NewEncoder(&buf)
	enc.Colors = p.colors
	enc.Dither = true
	rasterRe := regexp.MustCompile(`"(\d+);(\d+)#`)
	rasterRepl := []byte(fmt.Sprintf(`"$1;$2;%d;%d#`, p.width, p.height))

	clock := frameClock{fps: p.fps}
	skipped, run := 0, 0
	for i := 0; ; i++ {
		img, err := readPPM(br)
		if p.stopped() {
			break
		}
		if err != nil {
			if i == 0 {
				return 0, gen, pl.problem()
			}
			break
		}
		if i == 0 {
			clock.stalled(0)
			log.Printf("player: first sixel frame")
		}
		if clock.due(time.Now()) > i {
			if run < p.fps {
				run++
				skipped++
				continue
			}
			clock.stalled(i) // a whole second of skipping didn't catch up
		}
		run = 0
		if !clock.wait(i, p.stopCh) {
			break
		}
		buf.Reset()
		_ = enc.Encode(img)
		frame := append([]byte(mv(p.absRow, p.absCol)), rasterRe.ReplaceAll(buf.Bytes(), rasterRepl)...)
		p.mu.Lock()
		_, werr := p.w.Write(frame)
		p.mu.Unlock()
		if werr != nil {
			log.Printf("player: the caller is gone: %v", werr)
			break
		}
		drawn++
	}
	p.report("sixel", drawn, skipped, clock.start)
	return drawn, gen, nil
}

// runOnceJXL is the same with JPEG XL. ffmpeg writes each frame to a file
// because there is no way to tell where one ends in a pipe.
func (p *player) runOnceJXL() (drawn, gen int, err error) {
	files, err := newSegments(p.tmpDir, "jxl", "jxl", p.fps*6)
	if err != nil {
		return 0, 0, err
	}
	defer os.RemoveAll(files.dir)
	yt, gen := p.media.download(videoFormat)
	pl, err := startPipeline("video", yt, []string{
		"-hide_banner", "-loglevel", "error", "-i", "pipe:0", "-an",
		"-vf", p.scaleFilter(),
		"-c:v", "libjxl", "-q:v", "85", "-effort", "4",
		"-f", "image2", "-start_number", "0", files.template()}, false, files.tooFarAhead)
	if err != nil {
		return 0, gen, err
	}
	defer pl.stop()

	// DrawJXLBlob takes its position in pixels, unlike sixel.
	head := fmt.Sprintf("%sSyncTERM:C;DrawJXLBlob;DX=%d;DY=%d;", apcStart, (p.absCol-1)*8, (p.absRow-1)*16)
	clock := frameClock{fps: p.fps}
	skipped := 0
	for i := 0; ; i++ {
		if drawn > 0 {
			// Jump to the newest frame that is both due and ready.
			due := clock.due(time.Now())
			from := i
			for i < due && files.ready(i+1) {
				i++
			}
			skipped += i - from
		}
		data, ok := waitForSegment(files.path, i, pl.done, p.stopCh)
		if p.stopped() {
			break
		}
		if !ok {
			if drawn == 0 {
				return 0, gen, pl.problem()
			}
			break
		}
		files.drop(i)
		if drawn == 0 {
			clock.stalled(i)
			log.Printf("player: first JXL frame, %d bytes", len(data))
		} else if clock.due(time.Now()) > i+p.fps {
			clock.stalled(i)
		}
		if !clock.wait(i, p.stopCh) {
			break
		}
		frame := make([]byte, 0, len(head)+base64.StdEncoding.EncodedLen(len(data))+len(apcEnd))
		frame = append(frame, head...)
		frame = append(frame, base64.StdEncoding.EncodeToString(data)...)
		frame = append(frame, apcEnd...)
		p.mu.Lock()
		_, werr := p.w.Write(frame)
		p.mu.Unlock()
		if werr != nil {
			log.Printf("player: the caller is gone: %v", werr)
			break
		}
		drawn++
	}
	p.report("JXL", drawn, skipped, clock.start)
	return drawn, gen, nil
}
