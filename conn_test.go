package main

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"sixeldoor/internal/odoors"
)

func testConn(buffer int) (*bbsConn, chan []byte) {
	in := make(chan []byte, buffer)
	return &bbsConn{in: in, w: io.Discard, intr: make(chan struct{}, 1), gone: make(chan struct{})}, in
}

// The v2.0 bug: the key watcher outlived the video and ate the caller's next keys.
func TestKeyPumpGivesTheKeyboardBack(t *testing.T) {
	c, keys := testConn(8)
	in := bufio.NewReader(c)
	p := &player{stopCh: make(chan struct{})}
	done := make(chan struct{})
	go func() { keyPump(in, p); close(done) }()
	p.stop() // the video ended by itself
	c.interrupt()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("keyPump is still reading keys")
	}
	c.clearInterrupt()
	keys <- []byte("aquarium\r")
	got, err := readLine(in, io.Discard, 1, 1, 50, nil)
	if got != "aquarium" || err != nil {
		t.Fatalf("readLine = %q, %v", got, err)
	}
}

func TestInterruptAfterKeyPumpAlreadyLeft(t *testing.T) {
	c, keys := testConn(8)
	in := bufio.NewReader(c)
	keys <- []byte("q")
	p := &player{stopCh: make(chan struct{})}
	keyPump(in, p)
	c.interrupt()
	c.clearInterrupt()
	keys <- []byte("x\r")
	if got, err := readLine(in, io.Discard, 1, 1, 50, nil); got != "x" || err != nil {
		t.Fatalf("readLine = %q, %v", got, err)
	}
}

func TestProbeTimeoutKeepsLaterInput(t *testing.T) {
	c, keys := testConn(8)
	if b := probeReadTimeout(c, 20*time.Millisecond, func([]byte) bool { return false }); len(b) != 0 {
		t.Fatalf("got %q", b)
	}
	keys <- []byte("hi")
	b := make([]byte, 8)
	if n, _ := c.Read(b); string(b[:n]) != "hi" {
		t.Fatalf("got %q", b[:n])
	}
}

// OpenDoors refuses the file ANetBBS writes, so it must accept ours.
func TestSessionDropFileIsAcceptedByOpenDoors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a socket")
	}
	for _, u := range []*userInfo{
		{commType: 2, socketFD: -1, bbsID: "ANetBBS", realName: "Jo", handle: "StingRay", secLevel: 100, timeLeft: 45, nodeNumber: 3},
		{handle: "GUEST", realName: "Guest", timeLeft: 30, nodeNumber: 1},
		{handle: "", realName: "", bbsID: "", secLevel: -5, timeLeft: 0, nodeNumber: -1, userRec: -1},
		{handle: strings.Repeat("x", 300), realName: "a\x1bb", secLevel: 999999, timeLeft: 999999, nodeNumber: 70000},
	} {
		text, ok := sessionDropFile(u)
		if !ok {
			t.Fatal("no drop file")
		}
		path := filepath.Join(t.TempDir(), "door32.sys")
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := odoors.Inspect(path); err != nil {
			t.Errorf("%+v: %v\n%s", u, err, text)
		}
	}
}

func TestLoadOtherDropFiles(t *testing.T) {
	dir := t.TempDir()
	doorSys := []string{"COM1:", "38400", "8", "3", "38400", "Y", "Y", "Y", "Y", "John Smith", "Town", "555", "555", "pw",
		"50", "9", "01/01/27", "1800", "30", "GR", "25", "N", "1", "1", "01/01/30", "7", "Z", "0", "0", "0", "999",
		"01/01/80", "C:\\", "C:\\", "Sysop", "Johnny", "00:00", "Y", "N", "Y", "7", "0", "01/01/27", "00:00", "00:00", "0", "0", "0", "0", "None", "0", "0"}
	path := filepath.Join(dir, "DOOR.SYS")
	os.WriteFile(path, []byte(strings.Join(doorSys, "\r\n")+"\r\n"), 0644)
	u, err := loadDropfile(path)
	if err != nil {
		t.Fatal(err)
	}
	if u.handle != "Johnny" || u.nodeNumber != 3 || u.secLevel != 50 || u.timeLeft != 30 {
		t.Errorf("got %+v", u)
	}
}

func TestSecondsLeft(t *testing.T) {
	c := &bbsConn{}
	if c.secondsLeft() != -1 {
		t.Error("no limit should be -1")
	}
	c.limit, c.until = true, time.Now().Add(-time.Minute)
	if c.secondsLeft() != 0 {
		t.Error("past the limit should be 0")
	}
}

func TestMenuPages(t *testing.T) {
	titles := make([]string, 23)
	for keys, want := range map[string]int{"3": 2, "0": 9, "n1": 10, "nn3": 22, "nn4q": -1, "nnnp2": 11, "q": -1, "n\x1b[<0;1;1m5": 14} {
		in := bufio.NewReader(bytes.NewBufferString(keys))
		if got := showMenu(io.Discard, in, "X", "", "", titles); got != want {
			t.Errorf("%q = %d, want %d", keys, got, want)
		}
	}
}
