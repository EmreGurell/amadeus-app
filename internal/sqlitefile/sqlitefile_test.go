package sqlitefile

import "testing"

func TestDSN(t *testing.T) {
	for path, want := range map[string]string{
		"/data/a b.db":     "file:///data/a%20b.db?mode=ro",
		"C:/Users/x/a.db":  "file:///C:/Users/x/a.db?mode=ro",
		"/data/what?#1.db": "file:///data/what%3F%231.db?mode=ro",
	} {
		if got := DSN(path, "mode=ro"); got != want {
			t.Errorf("%s: %s, want %s", path, got, want)
		}
	}
}
