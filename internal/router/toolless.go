package router

import (
	"context"
	"errors"
	"log"
	"os"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/gwtemp"
	"amadeus/internal/receipt"
)

// ToollessLimits are the bounds of one tool-free call that differ from the
// source summary's (60 s, 256 tokens). Carried on the context so the
// Executor interface and the summary's call stay as they are: a zero field
// keeps the default.
type ToollessLimits struct {
	// Timeout bounds the whole call.
	Timeout time.Duration
	// MaxOutputTokens bounds an Ollama reply (num_predict). The Claude CLI
	// path has no such switch.
	MaxOutputTokens int
	// ContextTokens is the num_ctx an Ollama request asks for; 0 leaves the
	// server's default, which silently cuts a prompt longer than it.
	ContextTokens int
}

type toollessLimitsKey struct{}

// WithToollessLimits is ctx with limits for the tool-free call made under it.
func WithToollessLimits(ctx context.Context, limits ToollessLimits) context.Context {
	return context.WithValue(ctx, toollessLimitsKey{}, limits)
}

// ToollessLimitsFrom is the limits WithToollessLimits put on ctx, the zero
// value (all defaults) when there are none.
func ToollessLimitsFrom(ctx context.Context) ToollessLimits {
	limits, _ := ctx.Value(toollessLimitsKey{}).(ToollessLimits)
	return limits
}

var ErrToollessUnsupported = errors.New("router: account cannot run without tools")

var ErrModelChatUnsupported = errors.New("router: model does not support chat")

// ToollessExecutor must disable tools and customization loaders, and must not
// inject user/agent context. Untrusted sources never enter the agent tool loop.
type ToollessExecutor interface {
	RunToolless(context.Context, accounts.Account, string, string, string, string) (Result, error)
}

func SupportsToollessAccount(account accounts.Account) bool {
	switch account.Brand {
	case "ollama":
		return account.Local
	case "claude":
		return account.EffectiveAuth() == accounts.AuthSubscriptionCLI && account.Command != ""
	default:
		return false
	}
}

// RouteToolless shares account cooldowns and receipts with Route, but uses a
// fresh empty directory and never records model output in error diagnostics.
func (r *Router) RouteToolless(ctx context.Context, req Request, systemPrompt string) (*Response, error) {
	account, err := r.ResolveCandidate(Request{Brand: req.Brand, AccountID: req.AccountID, Model: req.Model})
	if err != nil {
		return nil, err
	}
	executor, ok := r.exec.(ToollessExecutor)
	if !ok || !SupportsToollessAccount(account) {
		return nil, ErrToollessUnsupported
	}
	tempRoot, err := gwtemp.Dir()
	if err != nil {
		return nil, errors.New("router: temporary summary directory unavailable")
	}
	workDir, err := os.MkdirTemp(tempRoot, "amadeus-source-summary-*")
	if err != nil {
		return nil, errors.New("router: temporary summary directory unavailable")
	}
	defer func() {
		if err := os.RemoveAll(workDir); err != nil {
			log.Print("router: temporary summary directory cleanup failed")
		}
	}()
	start := time.Now()
	result, err := executor.RunToolless(ctx, account, req.Prompt, systemPrompt, req.Model, workDir)
	return r.toolLessResult(ctx, account, req.Model, result, err, time.Since(start))
}

// RouteToollessWith is RouteToolless with the call made by run instead of the
// executor: for an account whose tool-free call is not a CLI run (a Codex
// subscription, called through the native adapter). The account, the cooldown
// and the receipt line are RouteToolless's own; run must send no tools and is
// given the one account req names. A Result with ExitCode 1 and a rate limit
// text cools the account down, as it does there.
func (r *Router) RouteToollessWith(ctx context.Context, req Request, run func(context.Context, accounts.Account) (Result, error)) (*Response, error) {
	if req.AccountID == "" {
		return nil, ErrToollessUnsupported
	}
	account, err := r.ResolveCandidate(Request{Brand: req.Brand, AccountID: req.AccountID, Model: req.Model})
	if err != nil {
		return nil, err
	}
	if account.ID != req.AccountID {
		return nil, ErrNoAvailableAccount
	}
	start := time.Now()
	result, err := run(ctx, account)
	return r.toolLessResult(ctx, account, req.Model, result, err, time.Since(start))
}

func (r *Router) toolLessResult(ctx context.Context, account accounts.Account, model string, result Result, execErr error, duration time.Duration) (*Response, error) {
	rec := receipt.Receipt{AccountID: account.ID, Brand: account.Brand, Model: model,
		ExitCode: result.ExitCode, DurationMs: duration.Milliseconds(), InputTokens: result.InputTokens,
		OutputTokens: result.OutputTokens, CostUSD: result.CostUSD, Result: receipt.ResultSuccess}
	switch {
	case execErr != nil:
		rec.Result, rec.ErrorMessage = receipt.ResultError, "tool-free model call failed"
	case r.isRateLimited(result):
		rec.Result, rec.ErrorMessage = receipt.ResultRateLimited, "rate limit detected"
		r.markCooldown(account.ID)
	case result.ExitCode != 0:
		rec.Result, rec.ErrorMessage = receipt.ResultError, "tool-free model call failed"
	}
	r.writeReceipt(rec)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if rec.Result == receipt.ResultRateLimited {
		return nil, ErrNoAvailableAccount
	}
	if errors.Is(execErr, ErrModelChatUnsupported) {
		return nil, ErrModelChatUnsupported
	}
	if execErr != nil || result.ExitCode != 0 {
		return nil, errors.New("router: tool-free model call failed")
	}
	return &Response{AccountID: account.ID, Brand: account.Brand, Output: result.Stdout,
		DurationMs: duration.Milliseconds(), InputTokens: result.InputTokens, OutputTokens: result.OutputTokens, CostUSD: result.CostUSD}, nil
}
