package claudesessions

import (
	"errors"
	"strings"
	"testing"
)

func TestEncodeWorkdir(t *testing.T) {
	cases := []struct{ in, want string }{
		{"/Users/dev/Documents/amadeus", "-Users-dev-Documents-amadeus"},
		{"/Users/dev/my app/x_y", "-Users-dev-my-app-x-y"},
		{"/Users/dev/proje-ö/ğ", "-Users-dev-proje----"}, // one "-" per character, not per byte
		{"/Users/dev/.claude/a.b", "-Users-dev--claude-a-b"},
		{"/a/.hidden", "-a--hidden"},
		{"/" + strings.Repeat("a", 199), "-" + strings.Repeat("a", 199)}, // 200: as is
		{"relative", "relative"},
	}
	for _, c := range cases {
		got, err := EncodeWorkdir(c.in)
		if err != nil || got != c.want {
			t.Errorf("EncodeWorkdir(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
}

func TestEncodeWorkdirRefusals(t *testing.T) {
	cases := []struct {
		name, in string
		want     error
	}{
		{"empty", "", ErrWorkdirEmpty},
		{"201 characters", "/" + strings.Repeat("a", 200), ErrWorkdirTooLong},
		{"long by characters, not bytes", strings.Repeat("ö", 201), ErrWorkdirTooLong},
		{"above U+FFFF", "/Users/dev/😀", ErrWorkdirUnverified},
		{"invalid utf-8", "/Users/\xff/x", ErrWorkdirUnverified},
	}
	for _, c := range cases {
		if _, err := EncodeWorkdir(c.in); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
	// 200 multi-byte characters still fit: the limit counts characters.
	if got, err := EncodeWorkdir(strings.Repeat("ö", 200)); err != nil || got != strings.Repeat("-", 200) {
		t.Errorf("200 characters: %v", err)
	}
}
