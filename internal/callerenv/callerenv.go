// Package callerenv tells a process an agent starts which Amadeus session it
// belongs to. The session id travels down the run as a context value and is put
// into the environment of every process started on the session's behalf, so an
// `amadeus` command the agent runs knows who is calling. A process the session
// did not start carries no such variable, whatever the gateway's own
// environment holds.
//
// The variable is the caller's identity for the command line's own checks (it
// refuses to act as another session). It is not a credential: a process can set
// its own environment, and what the gateway lets a caller do is decided by the
// token it presents, not by this.
package callerenv

import (
	"context"
	"strings"
)

// EnvSession is the environment variable the command line reads.
const EnvSession = "AMADEUS_SESSION_ID"

type key struct{}

type extraKey struct{}

// WithExtra returns ctx carrying NAME=value entries that Append puts into the
// environment of every process started on this run's behalf, replacing an entry
// of the same name. It is for a run that needs a setting its process alone must
// have (an Explore search worker's Claude CLI that must not read CLAUDE.md).
func WithExtra(ctx context.Context, entries ...string) context.Context {
	if len(entries) == 0 {
		return ctx
	}
	prior, _ := ctx.Value(extraKey{}).([]string)
	all := append(append([]string(nil), prior...), entries...)
	return context.WithValue(ctx, extraKey{}, all)
}

// WithSession returns ctx marked as running on behalf of the session.
func WithSession(ctx context.Context, sessionID string) context.Context {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return ctx
	}
	return context.WithValue(ctx, key{}, sessionID)
}

// SessionID is the session ctx runs on behalf of, or "".
func SessionID(ctx context.Context) string {
	id, _ := ctx.Value(key{}).(string)
	return id
}

// Append returns env with the session's variable set from ctx. An entry already
// in env is dropped first: the value is the session's own, never one inherited
// from whatever started the gateway. With no session in ctx the variable is
// left out altogether.
func Append(ctx context.Context, env []string) []string {
	prefix := EnvSession + "="
	extras, _ := ctx.Value(extraKey{}).([]string)
	out := make([]string, 0, len(env)+1+len(extras))
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) && !overridden(entry, extras) {
			out = append(out, entry)
		}
	}
	if id := SessionID(ctx); id != "" {
		out = append(out, prefix+id)
	}
	return append(out, extras...)
}

// overridden reports whether an extra entry sets the same variable as entry.
func overridden(entry string, extras []string) bool {
	name, _, _ := strings.Cut(entry, "=")
	for _, extra := range extras {
		if n, _, _ := strings.Cut(extra, "="); n == name {
			return true
		}
	}
	return false
}
