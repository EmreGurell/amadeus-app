package main

import (
	"testing"

	"amadeus/internal/turnregistry"
)

func TestCLIAutoUpdateEnabled(t *testing.T) {
	env := func(v string) func(string) string {
		return func(name string) string {
			if name != cliAutoUpdateEnv {
				t.Fatalf("read %q", name)
			}
			return v
		}
	}
	cases := []struct {
		flag bool
		env  string
		want bool
	}{
		{true, "", true},
		{true, "1", true},
		{true, "0", false},
		{true, " off ", false},
		{true, "false", false},
		{false, "", false},
		{false, "1", false},
	}
	for _, c := range cases {
		if got := cliAutoUpdateEnabled(c.flag, env(c.env)); got != c.want {
			t.Errorf("flag=%v env=%q: got %v, want %v", c.flag, c.env, got, c.want)
		}
	}
}

func TestNewCLIUpdaterIsNilWhenOff(t *testing.T) {
	if newCLIUpdater(false, nil, nil) != nil {
		t.Fatal("a disabled switch must build no updater")
	}
	if cliUpdaterAPI(nil) != nil {
		t.Fatal("a nil updater became a non-nil interface")
	}
}

func TestOnlyRunningTurnsHoldAnUpdateBack(t *testing.T) {
	ended := []turnregistry.Info{{State: "completed"}, {State: "failed"}, {State: "cancelled"}}
	if anyTurnRuns(ended) {
		t.Error("a turn that ended must not hold an update back")
	}
	if !anyTurnRuns(append(ended, turnregistry.Info{State: "running"})) {
		t.Error("a running turn must hold an update back")
	}
}
