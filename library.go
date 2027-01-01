package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---------- Stream library (sysop-curated saved channels) ----------
//
// A small persisted list of {title, url} entries, presented with the same
// numbered "channel guide" UI as YouTube search results (showSearchResults)
// — [L]ibrary shows it and plays your pick; [A]dd/[E]dit manage it. Viewing
// and selecting is open to everyone; adding/editing is gated behind a
// configurable minimum door32.sys/DOOR.SYS security level, since BBS
// packages' numeric scales vary (Synchronet sysops commonly sit ~90-100) —
// see libraryEditSecLevel.

const (
	libraryFilename            = "streams.json"
	defaultLibraryEditSecLevel = 90
)

type streamEntry struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

// libraryPath resolves where streams.json lives: SIXELDOOR_LIBRARY_PATH if
// set, otherwise next to the running binary (same "beside the executable"
// convention used for auto-discovering door32.sys — see loadDropfile).
func libraryPath() string {
	if p := os.Getenv("SIXELDOOR_LIBRARY_PATH"); p != "" {
		return p
	}
	if exe, err := os.Executable(); err == nil {
		return filepath.Join(filepath.Dir(exe), libraryFilename)
	}
	return libraryFilename
}

// libraryEditSecLevel is the minimum security level (as parsed into
// userInfo.secLevel from door32.sys/DOOR.SYS) required to add or edit
// library entries. Sysop-configurable via SIXELDOOR_LIBRARY_EDIT_SECLEVEL
// since this varies by BBS package/policy.
func libraryEditSecLevel() int {
	if v := os.Getenv("SIXELDOOR_LIBRARY_EDIT_SECLEVEL"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return defaultLibraryEditSecLevel
}

func canEditLibrary(u *userInfo) bool {
	return u.secLevel >= libraryEditSecLevel()
}

// loadLibrary returns the saved entries, or nil if there are none or the file
// can't be read.
func loadLibrary() []streamEntry {
	entries, err := readLibrary()
	if err != nil {
		log.Printf("library: %v", err)
	}
	return entries
}

// readLibrary tells "no library yet" (no error) from "library is broken".
func readLibrary() ([]streamEntry, error) {
	data, err := os.ReadFile(libraryPath())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []streamEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("%s has a mistake in it: %v", filepath.Base(libraryPath()), err)
	}
	return entries, nil
}

// saveLibrary writes a new file and then swaps it in, so a crash or a full
// disk can't leave half a library.
func saveLibrary(entries []streamEntry) error {
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	path := libraryPath()
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".streams-*")
	if err != nil {
		// The folder is read-only but the file might not be.
		return os.WriteFile(path, data, 0644)
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	mode := os.FileMode(0644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	_ = os.Chmod(tmp.Name(), mode)
	return os.Rename(tmp.Name(), path)
}

// changeLibrary rereads the file, applies change and saves. Another node may
// have edited the library since this caller's list was drawn. And if the file
// has a typo in it, this stops: v2.0 saw an empty library and overwrote it.
func changeLibrary(change func([]streamEntry) ([]streamEntry, error)) error {
	entries, err := readLibrary()
	if err != nil {
		return err
	}
	if entries, err = change(entries); err != nil {
		return err
	}
	return saveLibrary(entries)
}

// changeEntry changes one entry, found by what it was when the caller picked
// it. fn returns false to delete it.
func changeEntry(was streamEntry, fn func(*streamEntry) bool) error {
	return changeLibrary(func(entries []streamEntry) ([]streamEntry, error) {
		for i := range entries {
			if entries[i] == was {
				if !fn(&entries[i]) {
					entries = append(entries[:i], entries[i+1:]...)
				}
				return entries, nil
			}
		}
		return nil, errors.New("someone else just changed that entry")
	})
}

// showLibrary shows the saved entries as a menu. Returns the chosen index, or
// -1 if cancelled or the library is empty.
func showLibrary(out io.Writer, in *bufio.Reader, entries []streamEntry) int {
	if len(entries) > 0 {
		titles := make([]string, len(entries))
		for i, e := range entries {
			titles[i] = e.Title
		}
		return showMenu(out, in, "STREAM LIBRARY", fmt.Sprintf("%d saved", len(entries)), "select a saved stream...", titles)
	}
	clearScreenArea(out)
	fmt.Fprint(out, bgBlack, mv(screenTop+1, screenLeft+1), cBYellow, boldS, " STREAM LIBRARY", reset,
		mv(screenTop+3, screenLeft+2), cGray, "no saved streams yet",
		mv(screenTop+5, screenLeft+2), "press any key to go back", reset)
	setStatus(out, cBYellow+"library is empty..."+reset)
	for {
		b, err := in.ReadByte()
		// A stray mouse report isn't a key: see drainTrailingCSI.
		if err == nil && b == 27 && drainTrailingCSI(in) {
			continue
		}
		return -1
	}
}

// promptLine draws a single-line prompt (matching the main idle prompt's
// look) at promptRow, reads one line of input, then clears the row again.
func promptLine(out io.Writer, in *bufio.Reader, label string) string {
	fmt.Fprint(out, mv(promptRow, 1), "\x1b[K", mv(promptRow, 2),
		cBCyan, "[ ", cBYellow, label, cBCyan, " ]",
		cGray, " \xAF ", cBWhite)
	// Input field starts right after the label, not at the shared inputCol
	// (that constant is only correctly sized for the main prompt's own
	// short "SEARCH / URL" label). readLine's own opening clear-to-end-of-
	// line runs at whatever column it's given — with a longer label like
	// these sub-prompts use, inputCol landed partway THROUGH the label
	// text itself, wiping its own tail the instant readLine started
	// (confirmed live: "ADD: paste URL or video ID" was visibly cut down
	// to "ADD: paste URL o"). +8 accounts for "[ " (2) + " ]" (2) + " ¯ "
	// (3) plus one, matching drawPrompt's own layout for its label.
	col := len(label) + 8
	val, err := readLine(in, out, promptRow, col, inputMaxLen, nil)
	fmt.Fprint(out, mv(promptRow, 1), "\x1b[K")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(val)
}

// resolveMedia looks a video up with a spinner on the status row.
func resolveMedia(out io.Writer, url string, trusted bool, dir string) (*mediaSource, error) {
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go spinner(out, statusRow, 20, "tuning in...", stop, &wg)
	m, err := openMedia(url, trusted, dir)
	close(stop)
	wg.Wait()
	return m, err
}

// flashStatus shows a brief confirmation/error message on the status row.
func flashStatus(out io.Writer, msg string) {
	setStatus(out, msg)
	time.Sleep(900 * time.Millisecond)
}

// addLibraryEntry prompts for a URL/ID, resolves its title, and appends it
// to the library. Returns a user-facing error message, or "" on success or
// cancel (an empty input cancels silently, matching the main prompt's own
// "empty input does nothing" behavior).
func addLibraryEntry(out io.Writer, in *bufio.Reader, dir string) string {
	urlInput := promptLine(out, in, "ADD: paste URL or video ID")
	if urlInput == "" {
		return ""
	}
	url := normalizeYouTubeInput(urlInput)

	media, err := resolveMedia(out, url, true, dir)
	if err != nil {
		return err.Error()
	}
	err = changeLibrary(func(entries []streamEntry) ([]streamEntry, error) {
		return append(entries, streamEntry{Title: media.title, URL: url}), nil
	})
	if err != nil {
		log.Printf("library: save failed: %v", err)
		return err.Error()
	}
	flashStatus(out, cBGreen+"saved: "+trunc(asciiOnly(media.title), 40)+reset)
	return ""
}

// editLibraryEntry deletes, renames or repoints one saved entry.
func editLibraryEntry(out io.Writer, in *bufio.Reader, entry streamEntry, dir string) {
	setStatus(out, cBYellow+"editing: "+trunc(asciiOnly(entry.Title), 40)+reset)
	var err error
	done := ""
	switch strings.ToLower(promptLine(out, in, "[D]elete [R]ename [U]RL, else=cancel")) {
	case "d", "delete":
		done = "deleted"
		err = changeEntry(entry, func(*streamEntry) bool { return false })
	case "r", "rename":
		title := promptLine(out, in, "NEW TITLE")
		if title == "" {
			return
		}
		done = "renamed"
		err = changeEntry(entry, func(e *streamEntry) bool { e.Title = title; return true })
	case "u", "url":
		typed := promptLine(out, in, "NEW URL or video ID")
		if typed == "" {
			return
		}
		url := normalizeYouTubeInput(typed)
		var media *mediaSource
		if media, err = resolveMedia(out, url, true, dir); err == nil {
			done = "updated"
			err = changeEntry(entry, func(e *streamEntry) bool { e.URL, e.Title = url, media.title; return true })
		}
	default:
		return
	}
	if err != nil {
		log.Printf("library: edit failed: %v", err)
		flashStatus(out, cBRed+"error: "+trunc(asciiOnly(err.Error()), 60)+reset)
		return
	}
	flashStatus(out, cBGreen+done+reset)
}
