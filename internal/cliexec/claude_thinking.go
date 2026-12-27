package cliexec

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	claudeThinkingProbeTimeout       = 10 * time.Second
	claudeThinkingProbeRetryInterval = 10 * time.Minute
)

type claudeThinkingCapability struct {
	modTime    time.Time
	size       int64
	done       chan struct{}
	supported  bool      // Read only after done closes.
	retryAfter time.Time // Zero for definitive results.
}

type claudeCapabilityCache struct {
	sync.Mutex
	byPath map[string]*claudeThinkingCapability
}

var claudeThinkingCapabilities = &claudeCapabilityCache{byPath: make(map[string]*claudeThinkingCapability)}

// claudeReplayCapabilities caches whether the CLI knows --replay-user-messages
// (H2.8b): a turn that takes input mid-run needs the CLI to say when it starts
// on each message, and a CLI that rejects the flag must not fail the turn.
var claudeReplayCapabilities = &claudeCapabilityCache{byPath: make(map[string]*claudeThinkingCapability)}

// The display flag is hidden from --help, and --version skips option validation.
// Probe stream-json with closed stdin (no prompt or model turn), sharing results
// across Executors. Binary changes invalidate results; transient failures expire.
func claudeThinkingDisplaySupported(ctx context.Context, command string) bool {
	return claudeFlagSupported(ctx, command, claudeThinkingCapabilities, "--thinking-display", "summarized")
}

// claudeReplaySupported reports whether the CLI accepts
// --replay-user-messages, probed the same way as the thinking display flag.
func claudeReplaySupported(ctx context.Context, command string) bool {
	return claudeFlagSupported(ctx, command, claudeReplayCapabilities, "--replay-user-messages")
}

// claudeResumeAtCapabilities caches whether the CLI knows --resume-session-at
// (H2.8c): the flag that, with --resume and --fork-session, branches a session
// at one of its messages. It is not in --help (claude 2.1.325), so a CLI that
// drops it must make the gateway stop trying branches, not fail turns.
var claudeResumeAtCapabilities = &claudeCapabilityCache{byPath: make(map[string]*claudeThinkingCapability)}

// claudeResumeAtSupported reports whether the CLI accepts --resume-session-at.
// Probed without --resume, where a CLI that knows the flag refuses at once
// with "--resume-session-at requires --resume" (no session is read, no model
// call) and one that does not says "unknown option" (both seen live, 2.1.325).
func claudeResumeAtSupported(ctx context.Context, command string) bool {
	return claudeFlagSupportedBy(ctx, command, claudeResumeAtCapabilities, func(err error, stderr string) (bool, bool) {
		if err != nil && strings.Contains(strings.ToLower(stderr), "--resume-session-at requires --resume") {
			return true, true
		}
		return classifyClaudeFlagProbe(err, stderr)
	}, "--resume-session-at", "probe")
}

func claudeFlagSupported(ctx context.Context, command string, cache *claudeCapabilityCache, flag ...string) bool {
	return claudeFlagSupportedBy(ctx, command, cache, classifyClaudeFlagProbe, flag...)
}

func claudeFlagSupportedBy(ctx context.Context, command string, cache *claudeCapabilityCache, classify func(err error, stderr string) (supported, definitive bool), flag ...string) bool {
	if ctx.Err() != nil {
		return false
	}
	path, err := exec.LookPath(command)
	if err != nil {
		return false
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return false
	}
	info, err := os.Stat(path)
	if err != nil {
		return false
	}

	cache.Lock()
	cached := cache.byPath[path]
	if cached != nil && cached.modTime.Equal(info.ModTime()) && cached.size == info.Size() {
		expired := false
		select {
		case <-cached.done:
			expired = !cached.retryAfter.IsZero() && !time.Now().Before(cached.retryAfter)
		default:
		}
		if !expired {
			cache.Unlock()
			select {
			case <-cached.done:
				return cached.supported
			case <-ctx.Done():
				return false
			}
		}
	}
	capability := &claudeThinkingCapability{
		modTime: info.ModTime(), size: info.Size(), done: make(chan struct{}),
	}
	cache.byPath[path] = capability
	cache.Unlock()

	supported, definitive := probeClaudeFlag(ctx, path, classify, flag...)
	capability.supported = supported
	if !definitive {
		capability.retryAfter = time.Now().Add(claudeThinkingProbeRetryInterval)
	}
	// A canceled turn must not disable thinking for subsequent turns.
	if ctx.Err() != nil {
		cache.Lock()
		if cache.byPath[path] == capability {
			delete(cache.byPath, path)
		}
		cache.Unlock()
	}
	close(capability.done)
	return capability.supported
}

func probeClaudeFlag(ctx context.Context, path string, classify func(err error, stderr string) (supported, definitive bool), flag ...string) (supported, definitive bool) {
	ctx, cancel := context.WithTimeout(ctx, claudeThinkingProbeTimeout)
	defer cancel()
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json",
		"--verbose", "--setting-sources", "", "--tools", ""}
	cmd := exec.CommandContext(ctx, path, append(args, flag...)...)
	// A nil Stdin reads from the null device: no prompt or control request is sent.
	// Use the same inherited environment allowlist as turns, without resolving
	// or passing any account config. Never inherit gateway credentials.
	cmd.Env = []string{}
	for _, name := range inheritedEnvAllowlist {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	isolateProcessGroup(cmd)
	cmd.WaitDelay = 100 * time.Millisecond
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return false, false
	}
	return classify(err, stderr.String())
}

// classifyClaudeFlagProbe is the usual reading of a flag probe: a clean exit
// means the flag is known.
func classifyClaudeFlagProbe(err error, stderr string) (supported, definitive bool) {
	// Some wrappers print a parsing error but still exit zero. Treat that as
	// unsupported too; probe failures must never make a turn fail.
	diagnostic := strings.ToLower(stderr)
	for _, unsupported := range []string{"unknown option", "unknown argument", "unrecognized option", "unsupported option"} {
		if strings.Contains(diagnostic, unsupported) {
			return false, true
		}
	}
	if err != nil {
		return false, false
	}
	return true, true
}
