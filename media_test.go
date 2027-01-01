package main

import (
	"os"
	"testing"
	"time"
)

func TestSingleVideo(t *testing.T) {
	video := `{"title":"One","formats":[{"url":"http://x/1"}]}`
	for name, c := range map[string]struct {
		in, title string
		ok        bool
	}{
		"video":          {video, "One", true},
		"playlist":       {`{"title":"List","entries":[` + video + `]}`, "One", true},
		"channel tab":    {`{"entries":[{"title":"Videos","entries":[` + video + `]}]}`, "One", true},
		"empty playlist": {`{"title":"List","entries":[]}`, "", false},
		"gone video":     {`{"title":"List","entries":[null]}`, "", false},
		"garbage":        {`oops`, "", false},
	} {
		_, title, err := singleVideo([]byte(c.in))
		if (err == nil) != c.ok || title != c.title {
			t.Errorf("%s: %q, %v", name, title, err)
		}
	}
}

func TestSegmentsPauseAndCleanUp(t *testing.T) {
	s, err := newSegments(t.TempDir(), "jxl", "jxl", 3)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		os.WriteFile(s.path(i), nil, 0600)
	}
	if !s.tooFarAhead() || !s.ready(2) || s.ready(3) {
		t.Error("wrong before drop")
	}
	s.drop(1)
	if s.tooFarAhead() {
		t.Error("should resume after drop")
	}
	if _, err := os.Stat(s.path(1)); err == nil {
		t.Error("used file still there")
	}
}

func TestFrameClock(t *testing.T) {
	c := frameClock{fps: 10, start: time.Now().Add(-time.Second)}
	if d := c.due(time.Now()); d != 10 {
		t.Errorf("due = %d", d)
	}
	c.stalled(3)
	if d := c.due(time.Now()); d != 3 {
		t.Errorf("after stall due = %d", d)
	}
}
