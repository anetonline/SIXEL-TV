package main

import "testing"

// Regression-proofs the JXL support query reply format against the exact
// documented form — "CSI = 1 ; pR - n", note the literal "-" before "n".
// Verified against the raw manual HTML (not just its rendered text) since a
// transcription slip here is exactly the kind of thing that already broke
// sixel detection once this session (see sixelParamsHave4/ctermIdentityRe).
func TestJXLSupportsResponse(t *testing.T) {
	tests := []struct {
		name string
		resp string
		want bool
	}{
		{name: "supported", resp: "\x1b[=1;1-n", want: true},
		{name: "not supported", resp: "\x1b[=1;0-n", want: false},
		{name: "no reply at all", resp: "", want: false},
		{name: "garbage bytes ignored", resp: "hello\x1b[Kworld", want: false},
		{
			name: "supported reply mixed in with unrelated bytes",
			resp: "\x1b[2J\x1b[=1;1-n\x1b[|MBT180L16O4CEGO5C\x0e",
			want: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := jxlSupportsResponse([]byte(tc.resp))
			if got != tc.want {
				t.Errorf("jxlSupportsResponse(%q) = %v, want %v", tc.resp, got, tc.want)
			}
		})
	}
}
