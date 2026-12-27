package main

import "testing"

func TestSharedTasksSwitch(t *testing.T) {
	env := func(value string) func(string) string {
		return func(name string) string {
			if name != sharedTasksEnv {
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
		if got := sharedTasksEnabled(c.flag, env(c.env)); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSharedTasksFlagIsNotAPathFlag(t *testing.T) {
	if !notPathFlags["shared-tasks"] {
		t.Fatal("-shared-tasks takes no path; the sandbox guard must know")
	}
}
