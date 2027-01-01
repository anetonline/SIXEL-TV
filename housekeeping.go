package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const doorVersion = "2.1"

const tempPrefix = "sixeldoor-"

// removeTemp keeps trying for a few seconds: Windows won't delete a file until
// the yt-dlp or ffmpeg we just killed has let go of it.
func removeTemp(dir string) {
	for i := 0; i < 20; i++ {
		if os.RemoveAll(dir) == nil {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	log.Printf("could not remove %s", dir)
}

// clearOldTemp removes folders left by sessions that were killed outright.
// A running session keeps changing its folder, so a day untouched is safe.
func clearOldTemp() {
	dirs, _ := filepath.Glob(filepath.Join(os.TempDir(), tempPrefix+"*"))
	for _, d := range dirs {
		if st, err := os.Lstat(d); err == nil && st.IsDir() && time.Since(st.ModTime()) > 24*time.Hour {
			if os.RemoveAll(d) == nil {
				log.Printf("removed leftover %s", d)
			}
		}
	}
}

// trimLog empties the log once it passes 5 MB. Nodes share it in append mode,
// so they all carry on writing at the new end.
func trimLog(f *os.File) {
	if f == nil {
		return
	}
	if st, err := f.Stat(); err == nil && st.Size() > 5<<20 {
		if os.Truncate(f.Name(), 0) == nil {
			log.Printf("log passed 5 MB and was emptied")
		}
	}
}

// watchTime warns the caller near the end of their time and then ends the
// session. v2.0 showed the limit but never applied it.
func watchTime(c *bbsConn, out io.Writer, mu *sync.Mutex, leave func(string)) {
	warned := 1 << 30
	for {
		select {
		case <-c.gone:
			return
		case <-time.After(time.Second):
		}
		left := c.secondsLeft()
		if left < 0 {
			continue
		}
		if left <= 3 { // before OpenDoors does it, so there's time for goodbye
			mu.Lock() // never given back: nothing else may draw now
			clearScreenArea(out)
			fmt.Fprint(out, mv(screenTop+9, screenLeft+18), cBYellow, "YOUR TIME IS UP", reset)
			setStatus(out, cBYellow+"Time limit reached. Thanks for watching SIXEL-TV!"+reset)
			time.Sleep(1500 * time.Millisecond)
			leave("the caller's time ran out")
			return
		}
		for _, mark := range []int{60, 300} {
			if left <= mark && warned > mark {
				warned = mark
				if left < mark-10 {
					break // started out below this mark, no need to say so
				}
				mu.Lock()
				// Over the right-hand hint, so a browser audio link stays
				// readable. Save and restore the cursor: they may be typing.
				fmt.Fprintf(out, "\x1b[s%s%s %d MIN LEFT %s\x1b[u", mv(statusRow, 68), cBRed, mark/60, reset)
				mu.Unlock()
				break
			}
		}
	}
}
