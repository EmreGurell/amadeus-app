package main

import "testing"

func TestExploreSwitch(t *testing.T) {
	env := func(value string) func(string) string {
		return func(name string) string {
			if name != exploreEnv {
				t.Fatalf("read %s", name)
			}
			return value
		}
	}
	for _, c := range []struct {
		name string
		flag bool
		env  string
		want bool
	}{
		{"default is off", false, "", false},
		{"flag", true, "", true},
		{"env 1", false, "1", true},
		{"env true", false, "true", true},
		{"env 0", false, "0", false},
		{"flag wins over env 0", true, "0", true},
	} {
		if got := exploreEnabled(c.flag, env(c.env)); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestExploreFlagIsNotAPathFlag(t *testing.T) {
	if !notPathFlags["explore"] {
		t.Fatal("-explore takes no path; the sandbox guard must know")
	}
	if !notPathFlags["explore-web"] {
		t.Fatal("-explore-web takes no path; the sandbox guard must know")
	}
}

// H3.5a: -explore-web / AMADEUS_EXPLORE_WEB=1, default off, and only on top of -explore.
func TestExploreWebSwitch(t *testing.T) {
	env := func(value string) func(string) string {
		return func(name string) string {
			if name != exploreWebEnv {
				t.Fatalf("read %s", name)
			}
			return value
		}
	}
	if exploreWebEnv != "AMADEUS_EXPLORE_WEB" {
		t.Fatalf("env name %q", exploreWebEnv)
	}
	for _, c := range []struct {
		name    string
		flag    bool
		env     string
		explore bool
		want    bool
	}{
		{"default is off", false, "", true, false},
		{"flag", true, "", true, true},
		{"env 1", false, "1", true, true},
		{"env true", false, "true", true, true},
		{"env 0", false, "0", true, false},
		{"flag wins over env 0", true, "0", true, true},
		{"explore off: flag does nothing", true, "", false, false},
		{"explore off: env does nothing", false, "1", false, false},
	} {
		if got := exploreWebEnabled(c.explore, c.flag, env(c.env)); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
