package engine

import "amadeus/internal/boundedmap"

// ShortToolsMaxWindow is the largest context window, in tokens, whose model
// gets the tools with short descriptions (H3.3, tools.ShortSchema, where the
// measurement is). A larger window has room for them, and its server reads them
// in no time.
const ShortToolsMaxWindow = 65_536

type shortKey struct{ session, model string }

// shortPins hold a session's answer, as ollama.SessionNumCtx holds its window:
// a window that could not be read once and is known a turn later must not
// change the request's first part, which a server keeps read between turns. A
// restarted gateway decides again.
var shortPins = boundedmap.New[shortKey, bool](1024)

// shortTools reports whether session's model gets the short descriptions. A
// window nobody knows is not a small one.
func shortTools(session, model string, window int) bool {
	short := window > 0 && window <= ShortToolsMaxWindow
	if session == "" {
		return short
	}
	return shortPins.PutIfAbsent(shortKey{session, model}, short)
}
