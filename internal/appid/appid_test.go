package appid

import "testing"

func TestParseTakesOnlyABundleID(t *testing.T) {
	for in, want := range map[string]string{
		"app.example.desktop-2": "app.example.desktop-2",
		"":                      "",
		"noDots":                "",
		"../../etc":             "",
		"a..b":                  "",
		"a.b/c":                 "",
		"a.b\"))(allow default": "",
	} {
		if got := parse(in); got != want {
			t.Errorf("parse(%q) = %q, want %q", in, got, want)
		}
	}
}
