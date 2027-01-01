package main

import (
	"os/exec"
	"sync"
)

// activeCmds tracks every yt-dlp/ffmpeg child process currently running,
// across all four spawn sites (video sixel, video JXL, browser-audio HTTP
// handler, native SyncTERM audio). Each pipeline registers its *exec.Cmd
// right after Start() succeeds and unregisters it in its own defer — same
// place that already calls Process.Kill() during a normal return.
//
// The registry exists for the ABNORMAL exit path: os.Exit (called from the
// signal handler) skips every deferred function in the entire process, so
// the normal per-pipeline defers never run and yt-dlp/ffmpeg are orphaned,
// left holding the network connection and burning CPU until pipe
// backpressure eventually stalls them. killAllActiveCmds lets the signal
// handler kill everything synchronously BEFORE calling os.Exit, regardless
// of which of the four pipelines (if any) happens to be running.
var (
	activeCmdsMu sync.Mutex
	activeCmds   = map[*exec.Cmd]struct{}{}
)

func registerCmd(cmd *exec.Cmd) {
	activeCmdsMu.Lock()
	activeCmds[cmd] = struct{}{}
	activeCmdsMu.Unlock()
}

func unregisterCmd(cmd *exec.Cmd) {
	activeCmdsMu.Lock()
	delete(activeCmds, cmd)
	activeCmdsMu.Unlock()
}

func killAllActiveCmds() {
	activeCmdsMu.Lock()
	defer activeCmdsMu.Unlock()
	for cmd := range activeCmds {
		killCmd(cmd)
	}
}
