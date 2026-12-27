package main

import (
	"path/filepath"
	"strings"
	"time"

	"amadeus/internal/chatresume"
	"amadeus/internal/taskrunner"
)

const (
	chatWakeupEnv = "AMADEUS_CHAT_WAKEUP"
	// chatWakeupDir is apart from chatAutoResumeDir: a chat's wakeup and its
	// limit resume never share a file.
	chatWakeupDir = "chat-wakeup"
)

// chatWakeupEnabled is the single switch for ScheduleWakeup (H7.2c): the
// -chat-wakeup flag (on by default since the live try of 2026-12-12;
// -chat-wakeup=false turns it off) or AMADEUS_CHAT_WAKEUP. It does not depend
// on -chat-auto-resume and does not turn it on; unlike that one it is meant to
// work on a Mac's gateway too.
func chatWakeupEnabled(flagValue bool, getenv func(string) string) bool {
	return flagValue || envTruthy(getenv(chatWakeupEnv))
}

// openChatWakeup returns nil, touching nothing on disk, when the switch is
// off. When it is on it opens the wakeups' directory under the harness
// directory, and nothing more: the handler (httpapi.WithChatWakeup) wires it to
// the chat turns and starts its clock. Any failure is logged and the gateway
// runs without it.
func openChatWakeup(enabled bool, harnessDir string, logf func(string, ...any)) *chatresume.Scheduler {
	if !enabled {
		return nil
	}
	if harnessDir == "" {
		logf("gateway: chat wakeup requested but -harness-dir is empty; running without it")
		return nil
	}
	s, err := chatresume.Open(filepath.Join(harnessDir, chatWakeupDir), chatresume.Options{Logf: logf})
	if err != nil {
		logf("gateway: chat wakeup could not be opened (%s); running without it", chatresume.ErrorClass(err))
		return nil
	}
	logf("gateway: chat wakeup enabled")
	return s
}

// chatWakeupWhere is where a wakeup runs, for its card and notices: local is a
// gateway on the person's Mac (a wakeup is lost while it is closed), zone the
// Mac's own zone, which the times are shown in. A server's zone says nothing of
// the user's, so there (and where the Mac's cannot be told) it is nil: UTC, and
// the text says so.
func chatWakeupWhere(runnerKind, tzEnv string, readlink func(string) (string, error)) (local bool, zone *time.Location) {
	if runnerKind == taskrunner.RunnerServer {
		return false, nil
	}
	if name := gatewayZoneName(tzEnv, readlink); name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			return true, loc
		}
	}
	return true, nil
}

// subagentWakeEnv turns the sub-agent result wake (H6.1d) off: AMADEUS_SUBAGENT_WAKE=0.
// There is no flag for it (the launchers cannot take one); unset or anything
// else leaves it on.
const subagentWakeEnv = "AMADEUS_SUBAGENT_WAKE"

// subagentWakeEnabled is on by default; "0", "false", "no" and "off" turn it off.
func subagentWakeEnabled(getenv func(string) string) bool {
	switch strings.ToLower(strings.TrimSpace(getenv(subagentWakeEnv))) {
	case "0", "false", "no", "off":
		return false
	}
	return true
}
