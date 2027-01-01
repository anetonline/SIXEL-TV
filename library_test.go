package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeYouTubeInput(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"bare 11-char ID", "dQw4w9WgXcQ", "https://www.youtube.com/watch?v=dQw4w9WgXcQ"},
		{"full https URL passes through", "https://www.youtube.com/watch?v=dQw4w9WgXcQ", "https://www.youtube.com/watch?v=dQw4w9WgXcQ"},
		{"full http URL passes through", "http://youtu.be/dQw4w9WgXcQ", "http://youtu.be/dQw4w9WgXcQ"},
		{"wrong-length string passes through unchanged", "too short", "too short"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeYouTubeInput(tc.input)
			if got != tc.want {
				t.Errorf("normalizeYouTubeInput(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestCanEditLibrary(t *testing.T) {
	tests := []struct {
		name     string
		secLevel int
		envLevel string
		want     bool
	}{
		{"below default threshold", 50, "", false},
		{"at default threshold", defaultLibraryEditSecLevel, "", true},
		{"above default threshold", 100, "", true},
		{"custom threshold from env, below", 50, "60", false},
		{"custom threshold from env, at", 60, "60", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.envLevel != "" {
				t.Setenv("SIXELDOOR_LIBRARY_EDIT_SECLEVEL", tc.envLevel)
			}
			u := &userInfo{secLevel: tc.secLevel}
			if got := canEditLibrary(u); got != tc.want {
				t.Errorf("canEditLibrary(secLevel=%d, env=%q) = %v, want %v", tc.secLevel, tc.envLevel, got, tc.want)
			}
		})
	}
}

func TestLibraryLoadSaveRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SIXELDOOR_LIBRARY_PATH", filepath.Join(dir, "streams.json"))

	// No file yet: loadLibrary should degrade to an empty list, not error.
	if got := loadLibrary(); got != nil {
		t.Fatalf("loadLibrary() on missing file = %v, want nil", got)
	}

	want := []streamEntry{
		{Title: "Some Video", URL: "https://www.youtube.com/watch?v=aaaaaaaaaaa"},
		{Title: "Another Video", URL: "https://www.youtube.com/watch?v=bbbbbbbbbbb"},
	}
	if err := saveLibrary(want); err != nil {
		t.Fatalf("saveLibrary() error = %v", err)
	}

	got := loadLibrary()
	if len(got) != len(want) {
		t.Fatalf("loadLibrary() returned %d entries, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestLoadLibraryMalformedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "streams.json")
	t.Setenv("SIXELDOOR_LIBRARY_PATH", path)

	if err := os.WriteFile(path, []byte("not valid json"), 0644); err != nil {
		t.Fatalf("setup: %v", err)
	}

	// Malformed data must degrade to an empty list, never crash the door.
	if got := loadLibrary(); got != nil {
		t.Fatalf("loadLibrary() on malformed file = %v, want nil", got)
	}
}

// v2.0 took a file with a typo for an empty library, and the next add wiped it.
func TestBrokenLibraryIsNotOverwritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "streams.json")
	t.Setenv("SIXELDOOR_LIBRARY_PATH", path)
	broken := `[{"title":"A","url":"u"},]`
	os.WriteFile(path, []byte(broken), 0644)
	err := changeLibrary(func(e []streamEntry) ([]streamEntry, error) { return append(e, streamEntry{"B", "v"}), nil })
	if got, _ := os.ReadFile(path); err == nil || string(got) != broken {
		t.Errorf("err=%v, file is now %s", err, got)
	}
}

func TestEditFindsTheRightEntryAfterAnotherNodeEdits(t *testing.T) {
	t.Setenv("SIXELDOOR_LIBRARY_PATH", filepath.Join(t.TempDir(), "streams.json"))
	a, b, c := streamEntry{"A", "1"}, streamEntry{"B", "2"}, streamEntry{"C", "3"}
	saveLibrary([]streamEntry{a, b, c})
	changeEntry(a, func(*streamEntry) bool { return false }) // node 2 deletes A
	if err := changeEntry(b, func(*streamEntry) bool { return false }); err != nil {
		t.Fatal(err)
	}
	if got := loadLibrary(); len(got) != 1 || got[0] != c {
		t.Errorf("left with %v", got)
	}
	if changeEntry(a, func(*streamEntry) bool { return false }) == nil {
		t.Error("deleting a missing entry should fail")
	}
}
