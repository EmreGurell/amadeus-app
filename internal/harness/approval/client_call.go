package approval

import "context"

// ClientCall is how the MCP client itself names the tool call a request came
// from, when that is not the name the gateway's streams use. Codex sends these
// ids with every bridged call and writes the same ones to its session file,
// while its event stream knows the call only as item_N - so they are the only
// way to tell which waiting approval a record in that file is about.
//
// They come from the client and are never published: they are kept on the
// Request (unexported) and compared, nothing else.
type ClientCall struct {
	// CallID names this one call.
	CallID string
	// ItemID names the model's item that started it. One item can start
	// several calls (a code-mode script), so it is never matched as a CallID.
	ItemID string
	// ThreadID is the conversation the call belongs to, when the client said.
	ThreadID string
}

type clientCallKey struct{}

// WithClientCall marks ctx as serving call: every request asked with it (the
// gate's, a question's) carries call's ids.
func WithClientCall(ctx context.Context, call ClientCall) context.Context {
	if call.CallID == "" && call.ItemID == "" {
		return ctx
	}
	return context.WithValue(ctx, clientCallKey{}, call)
}

func clientCallFrom(ctx context.Context) ClientCall {
	call, _ := ctx.Value(clientCallKey{}).(ClientCall)
	return call
}

// inThread reports whether the call may belong to threadID: a call that named
// another thread (a sub-agent's) is never touched by this one's records.
func (c ClientCall) inThread(threadID string) bool {
	return c.ThreadID == "" || c.ThreadID == threadID
}

// WithdrawClientCall is WithdrawCall by the client's own id of the call.
func (b *Broker) WithdrawClientCall(sessionID, threadID, callID string) bool {
	if sessionID == "" || callID == "" {
		return false
	}
	return b.withdraw(sessionID, func(r Request) bool {
		return r.client.CallID == callID && r.client.inThread(threadID)
	})
}

// WithdrawClientItem withdraws every request of the calls the model's item
// itemID started: the item as a whole was ended.
func (b *Broker) WithdrawClientItem(sessionID, threadID, itemID string) bool {
	if sessionID == "" || itemID == "" {
		return false
	}
	return b.withdraw(sessionID, func(r Request) bool {
		return r.client.ItemID == itemID && r.client.inThread(threadID)
	})
}

// AwaitingClientCall reports whether a request that carries client ids is
// waiting in sessionID, i.e. whether a client record could withdraw anything.
func (b *Broker) AwaitingClientCall(sessionID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, w := range b.waiting {
		if w.req.SessionID == sessionID && w.req.client != (ClientCall{}) {
			return true
		}
	}
	return false
}

// ForgetClientCalls drops the client ids of every request now waiting in
// sessionID: no client record withdraws them any more, they end as a call
// without ids does (a decision, or the asking context). For when a record can
// no longer come before the result it belongs to.
func (b *Broker) ForgetClientCalls(sessionID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, w := range b.waiting {
		if w.req.SessionID == sessionID {
			w.req.client = ClientCall{}
		}
	}
}
