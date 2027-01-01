package main

import "testing"

// Regression test for a real bug: SyncTERM's CTerm core replies to a bare
// Primary DA query (ESC[c) with an identity string ("CSI = <ascii codes of
// "CTerm">;<revision> c"), not a capability list. A parser that only knows
// the standard xterm/WezTerm/foot/mlterm DA1 convention (CSI ? Pn... c,
// looking for "4" among the params) misreads that identity string as "no
// sixel support" and rejects every real SyncTERM connection. This exact
// response was captured from a live SyncTERM 1.10a session that very much
// does support sixel.
func TestProbeSixel_RealSyncTermIdentityReply(t *testing.T) {
	resp := "\x1b[=67;84;101;114;109;1;332c"
	if !ctermIdentityRe.MatchString(resp) {
		t.Fatalf("ctermIdentityRe did not match real SyncTERM identity reply %q", resp)
	}
}

func TestSixelParamsHave4(t *testing.T) {
	tests := []struct {
		name string
		resp string
		want bool
	}{
		{
			name: "standard DA1 with sixel (xterm/WezTerm/foot/mlterm style)",
			resp: "\x1b[?62;4;6;9;22c",
			want: true,
		},
		{
			name: "standard DA1 without sixel",
			resp: "\x1b[?62;6;9;22c",
			want: false,
		},
		{
			name: "CTerm Device Attributes (CTDA) with pixel ops",
			resp: "\x1b[<0;4;7c",
			want: true,
		},
		{
			name: "CTerm Device Attributes (CTDA) without pixel ops",
			resp: "\x1b[<0;1;2c",
			want: false,
		},
		{
			name: "CTerm plain DA1 identity string — not a capability list at all",
			resp: "\x1b[=67;84;101;114;109;1;332c",
			want: false, // sixelParamsHave4 alone shouldn't match this; ctermIdentityRe handles it
		},
		{
			name: "empty",
			resp: "",
			want: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := sixelParamsHave4(tc.resp)
			if got != tc.want {
				t.Errorf("sixelParamsHave4(%q) = %v, want %v", tc.resp, got, tc.want)
			}
		})
	}
}
