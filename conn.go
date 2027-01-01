package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"sixeldoor/internal/odoors"
)

// bbsConn is the door's connection to the caller. OpenDoors runs it where it
// can; the door's own v2.0 transport is the fallback.
//
// Input arrives on a channel, so a read can time out or be interrupted. v2.0
// couldn't do either: the goroutine watching for Q during a video stayed
// blocked after the video ended, and ate the first keys the caller typed next.
type bbsConn struct {
	in    <-chan []byte
	rest  []byte
	w     io.Writer
	od    *odoors.Session // nil on the fallback transport
	intr  chan struct{}
	gone  <-chan struct{} // closed once the caller is gone
	until time.Time       // fallback's own time limit; zero for none
	limit bool
}

// testSocket is set only in winetest builds: see winetest_windows.go.
var testSocket func(*userInfo)

var errInterrupted = errors.New("read interrupted")

func (c *bbsConn) Read(p []byte) (int, error) { return c.read(p, nil) }

func (c *bbsConn) read(p []byte, timeout <-chan time.Time) (int, error) {
	if len(c.rest) == 0 {
		select {
		case b, ok := <-c.in:
			if !ok {
				return 0, io.EOF
			}
			c.rest = b
		case <-c.intr:
			return 0, errInterrupted
		case <-timeout:
			return 0, os.ErrDeadlineExceeded
		}
	}
	n := copy(p, c.rest)
	c.rest = c.rest[n:]
	return n, nil
}

func (c *bbsConn) Write(p []byte) (int, error) { return c.w.Write(p) }

// interrupt makes the current or next Read return errInterrupted.
func (c *bbsConn) interrupt() {
	select {
	case c.intr <- struct{}{}:
	default:
	}
}

// clearInterrupt forgets an interrupt that nothing was waiting for.
func (c *bbsConn) clearInterrupt() {
	select {
	case <-c.intr:
	default:
	}
}

// secondsLeft is the caller's remaining time, or -1 when there is no limit.
func (c *bbsConn) secondsLeft() int {
	switch {
	case !c.limit:
		return -1
	case c.od != nil:
		return c.od.SecondsLeft()
	}
	if d := time.Until(c.until); d > 0 {
		return int(d / time.Second)
	}
	return 0
}

func (c *bbsConn) close() {
	if c.od != nil {
		c.od.Close()
	}
}

// probeReadTimeout collects input until done(buf) or the timeout.
func probeReadTimeout(r *bbsConn, timeout time.Duration, done func(buf []byte) bool) []byte {
	t := time.NewTimer(timeout)
	defer t.Stop()
	var buf []byte
	tmp := make([]byte, 256)
	for {
		n, err := r.read(tmp, t.C)
		buf = append(buf, tmp[:n]...)
		if err != nil || done(buf) {
			return buf
		}
	}
}

// openConn connects to the caller described by u.
func openConn(u *userInfo, tmpDir string) *bbsConn {
	c := &bbsConn{intr: make(chan struct{}, 1)}
	if testSocket != nil {
		testSocket(u)
	}
	if u.timeLeft > 0 {
		c.limit = true
		c.until = time.Now().Add(time.Duration(u.timeLeft) * time.Minute)
	} else {
		log.Printf("no time limit in the drop file (%d minutes)", u.timeLeft)
	}

	if os.Getenv("SIXELDOOR_OPENDOORS") == "0" {
		log.Printf("OpenDoors turned off by SIXELDOOR_OPENDOORS=0")
	} else if text, ok := sessionDropFile(u); ok {
		path := filepath.Join(tmpDir, "door32.sys")
		err := os.WriteFile(path, []byte(text), 0600)
		if err == nil {
			log.Printf("starting OpenDoors %s", odoors.Version())
			c.od, err = odoors.Open(path)
			os.Remove(path)
		}
		if err == nil {
			log.Printf("OpenDoors %s is running the session", odoors.Version())
			c.in, c.w, c.gone = c.od.Input(), c.od, c.od.Done()
			return c
		}
		log.Printf("OpenDoors could not start (%v), using the door's own transport", err)
		c.od = nil
	}

	r, w := openBBSTransport(u)
	in, gone := make(chan []byte, 64), make(chan struct{})
	go func() {
		defer close(in)
		defer close(gone)
		for {
			buf := make([]byte, 256)
			n, err := r.Read(buf)
			if n > 0 {
				in <- buf[:n]
			}
			if err != nil {
				log.Printf("transport: read ended: %v", err)
				return
			}
		}
	}()
	c.in, c.w, c.gone = in, w, gone
	return c
}

// sessionDropFile writes the DOOR32.SYS that OpenDoors gets. It isn't the
// BBS's own file, because on Linux the connection is always stdio whatever
// that file says (see transport_unix.go), and OpenDoors refuses the "type 2,
// socket -1" that ANetBBS and Mystic write there. Type 0 is stdio, untouched.
func sessionDropFile(u *userInfo) (string, bool) {
	kind, handle := 0, 0
	if runtime.GOOS == "windows" {
		if u.commType != 2 || u.socketFD <= 0 {
			return "", false // a local console: nothing for OpenDoors to do
		}
		if !odoors.IsSocket(u.socketFD) {
			log.Printf("handle %d from the drop file isn't a socket OpenDoors can use", u.socketFD)
			return "", false
		}
		kind, handle = 2, u.socketFD
	}
	clamp := func(n, lo, hi int) int {
		if n < lo {
			return lo
		}
		if n > hi {
			return hi
		}
		return n
	}
	text := func(s, empty string) string {
		s = strings.TrimSpace(strings.Map(func(r rune) rune {
			if r < 32 {
				return -1
			}
			return r
		}, s))
		if s == "" {
			return empty
		}
		if len(s) > 60 {
			s = s[:60]
		}
		return s
	}
	minutes := 32767
	if u.timeLeft > 0 {
		minutes = clamp(u.timeLeft, 1, 32767)
	}
	return fmt.Sprintf("%d\r\n%d\r\n38400\r\n%s\r\n%d\r\n%s\r\n%s\r\n%d\r\n%d\r\n1\r\n%d\r\n",
		kind, handle, text(u.bbsID, "BBS"), clamp(u.userRec, 0, 2147483647),
		text(u.realName, "Guest"), text(u.handle, "Guest"),
		clamp(u.secLevel, 0, 65535), minutes, clamp(u.nodeNumber, 0, 65535)), true
}
