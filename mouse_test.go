package main

import (
	"bufio"
	"bytes"
	"io"
	"strings"
	"testing"
)

// chunkedReader delivers its data one byte per Read call, regardless of how
// much the caller asked for — simulates a real network connection, where a
// multi-byte escape sequence's bytes can arrive in separate reads/packets,
// unlike a single in-memory buffer where everything is "available" at once.
type chunkedReader struct {
	data []byte
}

func (c *chunkedReader) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	p[0] = c.data[0]
	c.data = c.data[1:]
	return 1, nil
}

// TestReadLine_FragmentedMouseSequencesDoNotLeakGarbage is a regression test
// for a real bug found via live testing: readLine's CSI-sequence
// consumption used to stop early if the rest of a sequence wasn't ALREADY
// buffered at that exact instant (`for r.Buffered() > 0`), instead of
// blocking for it. That's a safe assumption for a single keypress (a
// terminal always sends one atomic burst), but a mouse click's press and
// release are genuinely separate physical events that routinely arrive in
// separate network reads — bailing early left a release event's tail bytes
// (e.g. the literal characters ";8m") to fall through and get typed into
// the search box as garbage. Reproduced here by feeding input one byte at
// a time instead of as one pre-buffered chunk, which is what let the
// original version of this test suite miss the bug in the first place.
func TestReadLine_FragmentedMouseSequencesDoNotLeakGarbage(t *testing.T) {
	// A release event for the up button (readLine ignores releases — see
	// the press==true check in its SGR-report handling), fed one byte at a
	// time, followed by normal typed text and Enter.
	input := "\x1b[<0;66;8mfish\r"
	r := bufio.NewReader(&chunkedReader{data: []byte(input)})
	var out bytes.Buffer

	got, err := readLine(r, &out, 1, 1, 50, func(btn int) bool {
		t.Fatalf("onButtonClick should not fire for a release event, got btn=%d", btn)
		return false
	})
	if err != nil {
		t.Fatalf("readLine() error = %v", err)
	}
	if got != "fish" {
		t.Errorf("readLine() = %q, want %q (no leaked escape-sequence fragments)", got, "fish")
	}
}

// TestReadLine_FragmentedMousePressStillTriggersButton confirms a PRESS
// event delivered one byte at a time (not the "already all in the buffer"
// case the original tests only covered) still correctly triggers
// onButtonClick, aborting the read with no text.
func TestReadLine_FragmentedMousePressStillTriggersButton(t *testing.T) {
	input := "\x1b[<0;66;8M"
	r := bufio.NewReader(&chunkedReader{data: []byte(input)})
	var out bytes.Buffer

	var gotBtn int
	got, err := readLine(r, &out, 1, 1, 50, func(btn int) bool {
		gotBtn = btn
		return true
	})
	if err != nil {
		t.Fatalf("readLine() error = %v", err)
	}
	if got != "" {
		t.Errorf("readLine() = %q, want empty string on a button-triggered return", got)
	}
	if gotBtn != btnUp {
		t.Errorf("onButtonClick fired with btn=%d, want btnUp (%d)", gotBtn, btnUp)
	}
}

func TestDrainTrailingCSI(t *testing.T) {
	tests := []struct {
		name        string
		buffered    string // bytes already sitting in the reader, i.e. after the ESC byte
		wantDrained bool
		wantRemain  string // whatever should still be readable afterward
	}{
		{"mouse report gets fully consumed", "[<0;66;8Mnext", true, "next"},
		{"arrow key sequence gets fully consumed", "[Anext", true, "next"},
		{"not a CSI sequence at all — nothing consumed", "qnext", false, "qnext"},
		{"nothing buffered — no-op", "", false, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := bufio.NewReader(strings.NewReader(tc.buffered))
			got := drainTrailingCSI(r)
			if got != tc.wantDrained {
				t.Errorf("drainTrailingCSI(%q) = %v, want %v", tc.buffered, got, tc.wantDrained)
			}
			remain, _ := r.Peek(r.Buffered())
			if string(remain) != tc.wantRemain {
				t.Errorf("after drainTrailingCSI(%q), remaining = %q, want %q", tc.buffered, remain, tc.wantRemain)
			}
		})
	}
}

func TestParseSGRMouse(t *testing.T) {
	tests := []struct {
		name      string
		seq       string
		wantBtn   int
		wantCol   int
		wantRow   int
		wantPress bool
		wantOK    bool
	}{
		{"plain left-click press", "<0;66;8M", 0, 66, 8, true, true},
		{"plain left-click release", "<0;66;8m", 0, 66, 8, false, true},
		{"right-click press", "<2;40;12M", 2, 40, 12, true, true},
		{"shift-modified left-click (btn bit set)", "<4;10;10M", 4, 10, 10, true, true},
		{"not a mouse report at all", "3~", 0, 0, 0, false, false},
		{"arrow key sequence", "A", 0, 0, 0, false, false},
		{"empty", "", 0, 0, 0, false, false},
		{"malformed — missing terminator", "<0;66;8", 0, 0, 0, false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			btn, col, row, press, ok := parseSGRMouse([]byte(tc.seq))
			if ok != tc.wantOK {
				t.Fatalf("parseSGRMouse(%q) ok = %v, want %v", tc.seq, ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if btn != tc.wantBtn || col != tc.wantCol || row != tc.wantRow || press != tc.wantPress {
				t.Errorf("parseSGRMouse(%q) = (btn=%d, col=%d, row=%d, press=%v), want (btn=%d, col=%d, row=%d, press=%v)",
					tc.seq, btn, col, row, press, tc.wantBtn, tc.wantCol, tc.wantRow, tc.wantPress)
			}
		})
	}
}

func TestButtonAt(t *testing.T) {
	tests := []struct {
		name string
		col  int
		row  int
		want int
	}{
		{"dead center of up button glyph", 66, 8, btnUp},
		{"dead center of down button glyph", 66, 10, btnDown},
		{"left edge of up button region", btnColMin, btnUpRowMin, btnUp},
		{"right edge of up button region", btnColMax, btnUpRowMax, btnUp},
		{"left edge of down button region", btnColMin, btnDownRowMin, btnDown},
		{"right edge of down button region", btnColMax, btnDownRowMax, btnDown},
		{"one row above up button region", btnColMin, btnUpRowMin - 1, 0},
		{"one row below down button region", btnColMin, btnDownRowMax + 1, 0},
		{"one col left of button regions", btnColMin - 1, btnUpRowMin, 0},
		{"one col right of button regions", btnColMax + 1, btnUpRowMin, 0},
		{"first row of down region, right after up region ends", btnColMin, btnUpRowMax + 1, btnDown},
		{"nowhere near either button", 1, 1, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := buttonAt(tc.col, tc.row); got != tc.want {
				t.Errorf("buttonAt(%d, %d) = %d, want %d", tc.col, tc.row, got, tc.want)
			}
		})
	}
}
