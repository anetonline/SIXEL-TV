package main

import "testing"

// Exercises parseAudioReports against the exact example responses from the
// CTerm manual's "Audio APCs" / "Feature presence query" sections, since
// there's no way to test this against a live SyncTERM client here.
func TestParseAudioReports(t *testing.T) {
	tests := []struct {
		name string
		buf  string
		want [][]int
	}{
		{
			name: "libsndfile available",
			buf:  "\x1b[=7;100;1n",
			want: [][]int{{100, 1}},
		},
		{
			name: "libsndfile unavailable",
			buf:  "\x1b[=7;100;0n",
			want: [][]int{{100, 0}},
		},
		{
			name: "ogg/opus format supported",
			buf:  "\x1b[=7;101;32;100;1n",
			want: [][]int{{101, 32, 100, 1}},
		},
		{
			name: "ogg/opus format unsupported",
			buf:  "\x1b[=7;101;32;100;0n",
			want: [][]int{{101, 32, 100, 0}},
		},
		{
			name: "batched: libsndfile + opus + vorbis + mp3 + wav replies back to back",
			buf: "\x1b[=7;100;1n" +
				"\x1b[=7;101;32;100;1n" +
				"\x1b[=7;101;32;96;0n" +
				"\x1b[=7;101;35;130;0n" +
				"\x1b[=7;101;1;2;1n",
			want: [][]int{
				{100, 1},
				{101, 32, 100, 1},
				{101, 32, 96, 0},
				{101, 35, 130, 0},
				{101, 1, 2, 1},
			},
		},
		{
			name: "no reply at all (older SyncTERM / non-CTerm terminal)",
			buf:  "",
			want: nil,
		},
		{
			name: "garbage/unrelated bytes ignored",
			buf:  "hello\r\nworld\x1b[Ksome ansi\x1b[=7;100;1n trailing junk",
			want: [][]int{{100, 1}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := parseAudioReports([]byte(tc.buf))
			if len(got) != len(tc.want) {
				t.Fatalf("got %d reports %v, want %d %v", len(got), got, len(tc.want), tc.want)
			}
			for i := range got {
				if len(got[i]) != len(tc.want[i]) {
					t.Fatalf("report %d: got %v, want %v", i, got[i], tc.want[i])
				}
				for j := range got[i] {
					if got[i][j] != tc.want[i][j] {
						t.Fatalf("report %d: got %v, want %v", i, got[i], tc.want[i])
					}
				}
			}
		})
	}
}

// Confirms the SF_FORMAT_* numeric codes we ship match the CTerm manual's
// libsndfile tables (Table 14/15) — a transcription slip here would make
// probeAudioSupport ask about the wrong format and silently disable audio.
func TestCandidateCodecsMatchLibsndfileTables(t *testing.T) {
	want := map[string][2]int{
		"opus":   {32, 100}, // SF_FORMAT_OGG, SF_FORMAT_OPUS
		"vorbis": {32, 96},  // SF_FORMAT_OGG, SF_FORMAT_VORBIS
		"mp3":    {35, 130}, // SF_FORMAT_MPEG, SF_FORMAT_MPEG_LAYER_III
		"wav":    {1, 2},    // SF_FORMAT_WAV, SF_FORMAT_PCM_16
	}
	if len(candidateCodecs) != len(want) {
		t.Fatalf("got %d candidate codecs, want %d", len(candidateCodecs), len(want))
	}
	for _, c := range candidateCodecs {
		w, ok := want[c.name]
		if !ok {
			t.Fatalf("unexpected codec %q", c.name)
		}
		if c.sfMajor != w[0] || c.sfMinor != w[1] {
			t.Errorf("codec %q: got (pm=%d,ps=%d), want (pm=%d,ps=%d)", c.name, c.sfMajor, c.sfMinor, w[0], w[1])
		}
	}
}
