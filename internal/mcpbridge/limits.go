package mcpbridge

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Variables, not constants, so tests can shorten them.
var (
	// connectTimeout bounds one binding's dial + tools/list. The same 60s
	// internal/skills gives a repository clone (skills.CloneTimeout): both
	// are one-time setup work that can include a first download - an `npx`
	// stdio server fetching its package on its first start - and must not
	// be cut short by a tight limit. Each binding gets its own 60s.
	connectTimeout = 60 * time.Second
	// callTimeout bounds one upstream tool call: the same ceiling the
	// native Bash tool allows a single command (tools.bashMaxTimeout). A
	// shorter deadline on the caller's ctx still wins.
	callTimeout = 10 * time.Minute
)

// Test hooks, nil in production: testHookConnectResult runs in
// connectBinding right after a result arrives, testHookPrepared in prepare
// after the last binding connected - each lets a test stop the turn at that
// exact point.
var (
	testHookConnectResult func()
	testHookPrepared      func()
)

// errOwnLimit is the cause of this package's own timers, so a limit that ran
// out here is told apart from the turn's own deadline or stop.
var errOwnLimit = errors.New("mcpbridge: süre sınırı")

// stopped says why ctx ended: this package's own limit ran out, or the caller
// (the turn) stopped or ran out of time. The caller's reason stays in the
// chain, so a stopped turn is still recognised as context.Canceled. Neither
// text names the server's address.
func stopped(ctx context.Context, skillID, what string, limit time.Duration) error {
	if errors.Is(context.Cause(ctx), errOwnLimit) {
		return fmt.Errorf("mcpbridge: %s: %s %s içinde tamamlanmadı: %w", skillID, what, limit, context.DeadlineExceeded)
	}
	return fmt.Errorf("mcpbridge: %s: %s durduruldu: %w", skillID, what, ctx.Err())
}

// connectBinding dials one binding and lists its tools within
// connectTimeout. It returns as soon as ctx is done: the SDK itself, asked to
// stop, first tries to tell a silent server the call was cancelled (5s) and
// then to close (another 5s), so a stopped turn would otherwise wait ~10s.
// What is still running then finishes in the background and its session, if
// one was opened after all, is closed there - nothing is left open.
func connectBinding(ctx context.Context, dial dialFunc, skillID string, connection map[string]any) (session, []*mcp.Tool, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, connectTimeout, errOwnLimit)
	defer cancel()

	type outcome struct {
		sess  session
		tools []*mcp.Tool
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		sess, err := dial(ctx, skillID, connection)
		if err != nil {
			done <- outcome{err: fmt.Errorf("mcpbridge: %s: dial: %w", skillID, withoutAddress(err, connection))}
			return
		}
		tools, err := sess.ListTools(ctx)
		if err != nil {
			_ = sess.Close()
			done <- outcome{err: fmt.Errorf("mcpbridge: %s: list tools: %w", skillID, withoutAddress(err, connection))}
			return
		}
		done <- outcome{sess: sess, tools: tools}
	}()

	select {
	case o := <-done:
		if testHookConnectResult != nil {
			testHookConnectResult()
		}
		// A result and the stop can be ready together and select picks
		// either: a session that opened just as the turn stopped is closed
		// here, not handed back as a success.
		if ctx.Err() != nil {
			if o.sess != nil {
				_ = o.sess.Close()
			}
			return nil, nil, stopped(ctx, skillID, "bağlantı ve araç keşfi", connectTimeout)
		}
		return o.sess, o.tools, o.err
	case <-ctx.Done():
		go func() {
			if o := <-done; o.sess != nil {
				_ = o.sess.Close()
			}
		}()
		return nil, nil, stopped(ctx, skillID, "bağlantı ve araç keşfi", connectTimeout)
	}
}

// boundedUpstream is what Dispatch hands mcpapproval.AuditedCall: the live
// session with callTimeout applied, the call cut off the moment the turn
// stops or the Mediation closes, and the server address taken out of every
// error (which becomes the audit record's Err and the model's tool result).
type boundedUpstream struct {
	sess       session
	connection map[string]any
	skillID    string
	life       context.Context // done when the Mediation closes
}

func (u boundedUpstream) CallTool(ctx context.Context, name string, arguments any) (*mcp.CallToolResult, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, callTimeout, errOwnLimit)
	defer cancel()
	if u.life != nil {
		stop := context.AfterFunc(u.life, cancel)
		defer stop()
	}

	type outcome struct {
		res *mcp.CallToolResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := u.sess.CallTool(ctx, name, arguments)
		done <- outcome{res: res, err: err}
	}()

	select {
	case o := <-done:
		if o.err != nil && ctx.Err() != nil {
			return nil, stopped(ctx, u.skillID, "araç çağrısı", callTimeout)
		}
		return o.res, withoutAddress(o.err, u.connection)
	case <-ctx.Done():
		// The goroutine above ends on its own: its ctx is done (cancel runs
		// on return), so the SDK retires the call.
		return nil, stopped(ctx, u.skillID, "araç çağrısı", callTimeout)
	}
}
