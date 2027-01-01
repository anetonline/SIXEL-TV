package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ---------- one YouTube lookup per video ----------
//
// v2.0 ran yt-dlp from scratch for the title, again for the video and again
// for the audio. Each was a full round of requests to YouTube and another
// chance of a 403. Now one lookup saves everything yt-dlp learned, and the
// video and audio downloads both start from that.

// Shared by every video pipeline. 480p is bigger than the 440x320 screen, so
// we only ever scale down. The last two are for videos with nothing that small.
const videoFormat = "bv*[height<=480][vcodec^=avc1][protocol^=http]/bv*[height<=480]/b[height<=480]/wv*/w"

// "/b" matters: some videos only have one combined video+audio format
// (https://github.com/yt-dlp/yt-dlp/issues/12482).
const audioFormat = "ba/b"

// ytClients lists which YouTube player clients yt-dlp may use, in the order
// to try them. "visionos", a yt-dlp default since December 2026, gives random
// 403s (https://github.com/yt-dlp/yt-dlp/issues/18323), so it goes last.
// ios_producer covers a box with no JavaScript runtime.
func ytClients() []string {
	if v := os.Getenv("SIXELDOOR_YTDLP_CLIENTS"); v != "" {
		return []string{v}
	}
	return []string{"default,ios_producer,-visionos", "default"}
}

type mediaSource struct {
	url     string
	trusted bool // from the sysop's library, so any site is allowed
	dir     string

	mu     sync.Mutex
	gen    int // goes up with each new lookup
	info   string
	title  string
	client int
}

// siteArgs limits callers to sites yt-dlp knows by name. Otherwise anyone
// could type http://192.168.x.x/ and have the BBS fetch it.
func siteArgs(trusted bool) []string {
	if trusted || os.Getenv("SIXELDOOR_ALLOW_ANY_URL") == "1" {
		return nil
	}
	return []string{"--use-extractors", "default,-generic"}
}

// runYtdlp runs yt-dlp to completion and returns its output.
func runYtdlp(limit time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, ytdlp(), args...)
	cmd.WaitDelay = 2 * time.Second // its helper processes can hold the pipe open
	ownProcessGroup(cmd)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	registerCmd(cmd)
	defer unregisterCmd(cmd)
	err := cmd.Wait()
	if ctx.Err() != nil {
		killCmd(cmd)
		return nil, fmt.Errorf("YouTube took too long to answer")
	}
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, errors.New(msg)
		}
		return nil, err
	}
	return out.Bytes(), nil
}

// openMedia looks url up. dir is where its files go.
func openMedia(url string, trusted bool, dir string) (*mediaSource, error) {
	m := &mediaSource{url: url, trusted: trusted, dir: dir}
	var err error
	for range ytClients() {
		if err = m.lookup(); err == nil {
			return m, nil
		}
		m.client++
		// Another client won't help with these.
		if s := err.Error(); strings.Contains(s, "No suitable extractor") || strings.Contains(s, "is not a valid URL") {
			return nil, errors.New("that site isn't allowed here")
		} else if strings.Contains(s, "Private video") || strings.Contains(s, "has been removed") {
			break
		}
	}
	return nil, err
}

// lookup runs yt-dlp on the URL and saves what it finds. Callers hold mu,
// except openMedia, which has the only reference.
func (m *mediaSource) lookup() error {
	clients := ytClients()
	client := clients[m.client%len(clients)]
	log.Printf("lookup: %q with clients %s", m.url, client)
	args := []string{"--no-warnings", "--no-playlist", "--playlist-items", "1",
		"--extractor-args", "youtube:player_client=" + client,
		"-f", videoFormat, "-J"}
	args = append(args, siteArgs(m.trusted)...)
	start := time.Now()
	out, err := runYtdlp(60*time.Second, append(args, "--", m.url)...)
	if err != nil {
		log.Printf("lookup failed: %v", err)
		return err
	}
	info, title, err := singleVideo(out)
	if err != nil {
		log.Printf("lookup failed: %v", err)
		return err
	}
	path := filepath.Join(m.dir, fmt.Sprintf("info%d.json", m.gen+1))
	if err := os.WriteFile(path, info, 0600); err != nil {
		return err
	}
	m.gen++
	m.info, m.title = path, title
	log.Printf("lookup: %q in %.1fs", title, time.Since(start).Seconds())
	return nil
}

// singleVideo takes yt-dlp's JSON and returns one video from it: a playlist
// link plays its first video.
func singleVideo(raw []byte) (info []byte, title string, err error) {
	var v struct {
		Title   string            `json:"title"`
		Entries []json.RawMessage `json:"entries"`
	}
	for depth := 0; depth < 4; depth++ {
		v.Title, v.Entries = "", nil
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, "", fmt.Errorf("yt-dlp gave an unreadable answer: %v", err)
		}
		if len(v.Entries) == 0 {
			if string(bytes.TrimSpace(raw)) == "null" || !bytes.Contains(raw, []byte(`"url"`)) {
				return nil, "", errors.New("no playable video found there")
			}
			return raw, v.Title, nil
		}
		raw = v.Entries[0]
	}
	return nil, "", errors.New("no playable video found there")
}

// download starts a yt-dlp command that writes the media to stdout. gen says
// which lookup it used.
func (m *mediaSource) download(format string) (cmd *exec.Cmd, gen int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cmd = exec.Command(ytdlp(), "--no-warnings", "--quiet", "--no-part",
		"--load-info-json", m.info, "-f", format, "-o", "-")
	// For streams that come in pieces, yt-dlp keeps the current piece in its
	// working folder as "--Frag1" and so on, even when writing to stdout. In
	// v2.0 the video, the sound and every other node shared one folder and
	// overwrote each other's. stop removes this one.
	if dir, err := os.MkdirTemp(m.dir, "yt-"); err == nil {
		cmd.Dir = dir
	}
	return cmd, m.gen
}

// failed reports a download that gave nothing. Plain 403s come and go, so the
// first retry uses the same lookup; after that we look the video up again with
// the next client. Video and audio share the result.
func (m *mediaSource) failed(gen, attempt int) {
	if attempt < 2 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gen != gen {
		return // the other pipeline already did it
	}
	m.client++
	_ = m.lookup()
}

// ---------- yt-dlp | ffmpeg ----------

// lockedBuffer collects a program's stderr while we read it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.b.Len() < 8192 {
		l.b.Write(p)
	}
	return len(p), nil
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.TrimSpace(l.b.String())
}

type pipeline struct {
	name     string
	yt, ff   *exec.Cmd
	out      io.ReadCloser // ffmpeg's stdout, if asked for
	ytErr    lockedBuffer
	ffErr    lockedBuffer
	done     chan struct{} // closed when ffmpeg has exited
	ytDone   chan struct{}
	stopping chan struct{}
}

// startPipeline feeds yt's output to ffmpeg. tooFarAhead, if set, pauses the
// download while it returns true: ffmpeg unpacks far faster than real time,
// and v2.0 let it fill the temp folder with the whole video.
func startPipeline(name string, yt *exec.Cmd, ffArgs []string, wantOut bool, tooFarAhead func() bool) (*pipeline, error) {
	p := &pipeline{name: name, yt: yt, done: make(chan struct{}), ytDone: make(chan struct{}), stopping: make(chan struct{})}
	p.ff = exec.Command(ffmpegPath, ffArgs...)
	yt.Stderr, p.ff.Stderr = &p.ytErr, &p.ffErr
	ownProcessGroup(yt)
	src, err := yt.StdoutPipe()
	if err != nil {
		return nil, err
	}
	dst, err := p.ff.StdinPipe()
	if err != nil {
		return nil, err
	}
	if wantOut {
		if p.out, err = p.ff.StdoutPipe(); err != nil {
			return nil, err
		}
	}
	if err := yt.Start(); err != nil {
		return nil, fmt.Errorf("yt-dlp start: %v", err)
	}
	if err := p.ff.Start(); err != nil {
		killCmd(yt)
		go yt.Wait()
		return nil, fmt.Errorf("ffmpeg start: %v", err)
	}
	registerCmd(yt)
	registerCmd(p.ff)

	copied := make(chan struct{})
	go func() {
		defer close(copied)
		defer dst.Close()
		buf := make([]byte, 16*1024)
		for {
			for tooFarAhead != nil && tooFarAhead() {
				select {
				case <-p.stopping:
					return
				case <-p.done:
					return
				case <-time.After(50 * time.Millisecond):
				}
			}
			n, err := src.Read(buf)
			if n > 0 {
				if _, werr := dst.Write(buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		<-copied
		killCmd(yt) // it has finished, or nobody is listening any more
		yt.Wait()
		unregisterCmd(yt)
		close(p.ytDone)
	}()
	if !wantOut { // with a stdout pipe, Wait must come after the last read: see stop
		go func() {
			p.ff.Wait()
			unregisterCmd(p.ff)
			close(p.done)
		}()
	}
	return p, nil
}

func (p *pipeline) stop() {
	close(p.stopping)
	killCmd(p.ff)
	if p.out != nil {
		go func() {
			p.ff.Wait()
			unregisterCmd(p.ff)
			close(p.done)
		}()
	}
	killCmd(p.yt)
	select {
	case <-p.done:
	case <-time.After(2 * time.Second):
	}
	select {
	case <-p.ytDone:
	case <-time.After(2 * time.Second):
	}
	if p.yt.Dir != "" {
		os.RemoveAll(p.yt.Dir)
	}
	if s := p.ytErr.String(); s != "" {
		log.Printf("%s: yt-dlp: %s", p.name, s)
	}
	if s := p.ffErr.String(); s != "" {
		log.Printf("%s: ffmpeg: %s", p.name, s)
	}
}

// problem is the most useful error when a pipeline gave nothing.
func (p *pipeline) problem() error {
	select { // its last words may still be on the way
	case <-p.ytDone:
	case <-time.After(time.Second):
	}
	if s := p.ytErr.String(); s != "" {
		return errors.New(s)
	}
	if s := p.ffErr.String(); s != "" {
		return errors.New(s)
	}
	return errors.New("no picture came back from YouTube")
}

// segments is a folder of numbered files that ffmpeg fills and we empty.
type segments struct {
	dir, pattern string
	used         int64
	ahead        int // pause the download this many files ahead of us
}

func newSegments(parent, kind, ext string, ahead int) (*segments, error) {
	dir, err := os.MkdirTemp(parent, kind+"-")
	return &segments{dir: dir, pattern: kind + "%05d." + ext, ahead: ahead}, err
}

func (s *segments) path(i int) string { return filepath.Join(s.dir, fmt.Sprintf(s.pattern, i)) }

// template is the file name pattern to give ffmpeg.
func (s *segments) template() string { return filepath.Join(s.dir, s.pattern) }

// ready reports whether file i is complete, which the next one existing proves.
func (s *segments) ready(i int) bool {
	_, err := os.Stat(s.path(i + 1))
	return err == nil
}

func (s *segments) tooFarAhead() bool {
	_, err := os.Stat(s.path(int(atomic.LoadInt64(&s.used)) + s.ahead))
	return err == nil
}

// drop deletes files up to and including i.
func (s *segments) drop(i int) {
	for j := int(atomic.LoadInt64(&s.used)); j <= i; j++ {
		os.Remove(s.path(j))
	}
	atomic.StoreInt64(&s.used, int64(i+1))
}
