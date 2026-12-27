package modelcaps

import (
	"reflect"
	"strings"
	"testing"
)

func TestEffortName(t *testing.T) {
	for _, s := range []string{"low", "xhigh", "max", "none", "Minimal", "level_2", "a-b", strings.Repeat("h", 32)} {
		if !EffortName(s) {
			t.Errorf("%q refused", s)
		}
	}
	for _, s := range []string{"", " low", "low ", `hi"gh`, "yüksek", "a/b", "a\nb", "<x>", strings.Repeat("h", 33)} {
		if EffortName(s) {
			t.Errorf("%q accepted", s)
		}
	}
}

// Offered is the stated list's well-shaped levels once each; an unknown or
// "every level" list offers none, and only an offered default is one.
func TestOffered(t *testing.T) {
	for _, tc := range []struct {
		in          Reasoning
		want        []string
		wantDefault string
	}{
		{Reasoning{Efforts: []string{"low", "high", "low", `x"`, ""}, Default: "high"}, []string{"low", "high"}, "high"},
		{Reasoning{Efforts: []string{"low"}, Default: `x"`}, []string{"low"}, ""},
		{Reasoning{Default: "medium"}, nil, ""},
		{Reasoning{Efforts: []string{}}, nil, ""},
		{Reasoning{}, nil, ""},
	} {
		if got := tc.in.Offered(); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%+v: %v", tc.in, got)
		}
		if got := tc.in.OfferedDefault(); got != tc.wantDefault {
			t.Errorf("%+v default: %q", tc.in, got)
		}
	}
}
