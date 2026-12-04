package api

import (
	"strings"
	"testing"
)

func TestShortRef(t *testing.T) {
	cases := []struct {
		it   Item
		want string
	}{
		{Item{Repo: "Mattemagikern/awac", Number: 12}, "awac#12"},
		{Item{Repo: "org/tool"}, "tool"},
		{Item{Repo: "bare", Number: 3}, "bare#3"},
	}
	for _, tc := range cases {
		if got := tc.it.ShortRef(); got != tc.want {
			t.Errorf("%+v: got %q want %q", tc.it, got, tc.want)
		}
	}
	it := Item{Repo: "Mattemagikern/awac", Number: 12, Title: "Fix"}
	if l := it.Label(80); !strings.Contains(l, "awac#12 Fix") || strings.Contains(l, "Mattemagikern") {
		t.Errorf("label %q", l)
	}
	if tip := it.Tooltip(); !strings.HasPrefix(tip, "Mattemagikern/awac#12") {
		t.Errorf("tooltip should keep the full ref: %q", tip)
	}
}
