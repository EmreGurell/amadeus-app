package main

import (
	"os"
	"path/filepath"
	"testing"

	"amadeus/internal/chatresume"
	"amadeus/internal/taskrunner"
)

// H7.2c: -chat-wakeup, ScheduleWakeup's own switch: off by default, apart from
// -chat-auto-resume (which it neither needs nor turns on), and a Mac's gateway
// may have it.

func TestChatWakeupSwitch(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k != chatWakeupEnv {
				t.Fatalf("unexpected env %q", k)
			}
			return v
		}
	}
	for _, c := range []struct {
		flag bool
		env  string
		want bool
	}{{false, "", false}, {false, "0", false}, {false, "no", false}, {true, "", true}, {false, "1", true}, {false, "On", true}} {
		if got := chatWakeupEnabled(c.flag, env(c.env)); got != c.want {
			t.Errorf("flag=%v env=%q: got %v, want %v", c.flag, c.env, got, c.want)
		}
	}
}

func TestChatWakeupOffTouchesNothing(t *testing.T) {
	empty := t.TempDir()
	var lc logCapture
	if got := openChatWakeup(false, empty, lc.logf); got != nil {
		t.Fatal("opened although the switch is off")
	}
	if entries, _ := os.ReadDir(empty); len(entries) != 0 {
		t.Fatalf("the disabled switch created files: %v", entries)
	}
	if len(lc.lines) != 0 {
		t.Fatalf("the disabled switch logged: %v", lc.lines)
	}
}

func TestChatWakeupOnOpensItsOwnDirectoryNotTheResumes(t *testing.T) {
	harnessDir := t.TempDir()
	var lc logCapture
	s := openChatWakeup(true, harnessDir, lc.logf)
	if s == nil {
		t.Fatalf("not opened: %s", lc.joined())
	}
	defer s.Close()
	info, err := os.Stat(filepath.Join(harnessDir, chatWakeupDir))
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("directory: %v, %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(harnessDir, chatAutoResumeDir)); !os.IsNotExist(err) {
		t.Fatalf("the limit resume's directory exists: %v", err)
	}
	if chatWakeupDir == chatAutoResumeDir {
		t.Fatal("the two share a directory")
	}
	// With the resume switch off and this one on, the resume is still off.
	if got := openChatAutoResume(chatAutoResumeEnabled(false, func(string) string { return "" }), harnessDir, lc.logf); got != nil {
		t.Fatal("-chat-wakeup turned the limit resume on")
	}
	// Opened but not wired: passive, firing nothing.
	if !s.Passive() {
		t.Fatal("something is wired to fire")
	}
	if got := openChatWakeup(true, "", lc.logf); got != nil {
		t.Fatal("opened with no harness directory")
	}
	var _ = chatresume.KindWakeup
}

func TestChatWakeupWhereItRuns(t *testing.T) {
	readlink := func(string) (string, error) { return "/var/db/timezone/zoneinfo/Europe/Istanbul", nil }
	local, zone := chatWakeupWhere(taskrunner.RunnerDesktop, "", readlink)
	if !local || zone == nil || zone.String() != "Europe/Istanbul" {
		t.Fatalf("desktop: %v %v", local, zone)
	}
	// A server says it runs there, and its own zone says nothing of the user's.
	local, zone = chatWakeupWhere(taskrunner.RunnerServer, "", readlink)
	if local || zone != nil {
		t.Fatalf("server: %v %v", local, zone)
	}
	// A desktop that cannot tell its zone is shown in UTC.
	local, zone = chatWakeupWhere(taskrunner.RunnerDesktop, "", func(string) (string, error) { return "", os.ErrNotExist })
	if !local || zone != nil {
		t.Fatalf("unknown zone: %v %v", local, zone)
	}
}

// H6.1d: the sub-agent result wake is on unless AMADEUS_SUBAGENT_WAKE says no.
func TestSubagentWakeSwitch(t *testing.T) {
	for _, c := range []struct {
		env  string
		want bool
	}{{"", true}, {"1", true}, {"true", true}, {"0", false}, {" 0 ", false}, {"false", false}, {"No", false}, {"off", false}} {
		get := func(k string) string {
			if k != subagentWakeEnv {
				t.Fatalf("unexpected env %q", k)
			}
			return c.env
		}
		if got := subagentWakeEnabled(get); got != c.want {
			t.Errorf("%q: %v, want %v", c.env, got, c.want)
		}
	}
}
