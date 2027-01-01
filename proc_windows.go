//go:build windows

package main

import "os/exec"

func ownProcessGroup(cmd *exec.Cmd) {}

// A leftover yt-dlp child stops by itself when it next writes to the closed pipe.
func killCmd(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
