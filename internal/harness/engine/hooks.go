package engine

// The user's own hooks (H8.1a, H8.1b): what a Deps hands its gates and
// registries.

import (
	"context"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// HookSource runs the hooks before a call, at the gate, and after it, at the
// registry (internal/harness/hooks).
type HookSource interface {
	approval.HookSource
	tools.PostHookSource
}

// hookWarn is the request's way to the chat for a hook that could not run; nil
// where it has none, and the gateway's log is all there is.
func hookWarn(req Request) tools.HookWarn {
	publish := req.HookNotice
	if publish == nil {
		return nil
	}
	return func(message string) error {
		return publish(context.Background(), tools.NewHookNotice(message))
	}
}

// hookPost gives registry the hooks run after each of its tools. dir is the
// session's working directory, the one the gate's hooks run in.
func (d *Deps) hookPost(registry *tools.Registry, req Request, dir string) {
	if d == nil || d.Hooks == nil {
		return
	}
	registry.SetPostHook(d.Hooks, req.SessionID, dir, hookWarn(req))
}
