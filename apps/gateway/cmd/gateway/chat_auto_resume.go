package main

import (
	"path/filepath"

	"amadeus/internal/chatresume"
)

const (
	chatAutoResumeEnv = "AMADEUS_CHAT_AUTO_RESUME"
	chatAutoResumeDir = "chat-resume"
)

// chatAutoResumeEnabled is the single switch for the gateway's own automatic
// resume after a usage limit: the -chat-auto-resume flag or
// AMADEUS_CHAT_AUTO_RESUME. The default is off. It is meant for a server's
// gateway only, never a computer's; nothing infers it (not the environment
// kind, the task runner kind or the TLS proxy setting).
func chatAutoResumeEnabled(flagValue bool, getenv func(string) string) bool {
	return flagValue || envTruthy(getenv(chatAutoResumeEnv))
}

// openChatAutoResume returns nil, touching nothing on disk, when the switch is
// off. When it is on it opens the intents' directory under the harness
// directory, and nothing more: the handler (httpapi.WithChatAutoResume) wires
// it to the chat turns and starts its clock, and until then nothing fires or
// is written. Any failure is logged and the gateway runs without it.
func openChatAutoResume(enabled bool, harnessDir string, logf func(string, ...any)) *chatresume.Scheduler {
	if !enabled {
		return nil
	}
	if harnessDir == "" {
		logf("gateway: chat auto-resume requested but -harness-dir is empty; running without it")
		return nil
	}
	s, err := chatresume.Open(filepath.Join(harnessDir, chatAutoResumeDir), chatresume.Options{Logf: logf})
	if err != nil {
		logf("gateway: chat auto-resume could not be opened (%s); running without it", chatresume.ErrorClass(err))
		return nil
	}
	logf("gateway: chat auto-resume enabled")
	return s
}
