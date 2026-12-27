package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
)

// usageSchemaVersion is bumped when a field changes meaning or is removed.
// Adding a field normally does not bump it.
//
// 2 is the exception: it added the cache counters, and a v1 file's missing
// cache fields mean "not measured" while a v2 file's 0 means "measured, none".
// A reader has to tell those apart before it computes a cost, so the number
// carries that.
const usageSchemaVersion = 2

// usageReport is the file `-usage-out` leaves behind: what one-shot native run
// cost, in a shape a benchmark harness can read without parsing the transcript.
//
// InputTokens is the uncached input only, exactly as Anthropic returns it;
// CacheReadInputTokens and CacheCreationInputTokens are reported beside it, not
// inside it. They come from the Anthropic stream's usage block; the OpenAI
// adapter reports its cached_tokens as the read counter (and takes them out of
// input_tokens, H2.2a) and no write counter; Ollama reports 0.
type usageReport struct {
	SchemaVersion int    `json:"schema_version"`
	SessionID     string `json:"session_id"`
	AgentID       string `json:"agent_id"`
	AccountID     string `json:"account_id"`
	Engine        string `json:"engine"`
	Model         string `json:"model"`
	// StopReason is the loop's own reason when the turn completed. A turn that
	// failed reports "error" (or "canceled"): the loop leaves its default
	// "end_turn" on a failed run, which would read as success.
	StopReason   string `json:"stop_reason"`
	Turns        int    `json:"turns"`
	ToolCalls    int    `json:"tool_calls"`
	InputTokens  int    `json:"input_tokens"`
	OutputTokens int    `json:"output_tokens"`
	// Since schema 2.
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	// CostUSD is null when no provider priced the run. Anthropic's adapter does
	// not, so for the benchmark's own model this is null and the cost has to be
	// computed from the token counts.
	CostUSD    *float64 `json:"cost_usd"`
	DurationMS int64    `json:"duration_ms"`
	Error      string   `json:"error"`
	// ProviderRetries is how many model requests were resent after a
	// transient provider failure (H2.10). Added within schema 2: a file
	// without it predates retrying, which means none happened.
	ProviderRetries int `json:"provider_retries"`
}

func newUsageReport(
	opts *chatOptions, agent agents.Agent, account accounts.Account,
	mode agents.EngineMode, model string, t *turnReport,
) usageReport {
	r := usageReport{
		SchemaVersion:            usageSchemaVersion,
		SessionID:                opts.sessionID,
		AgentID:                  agent.ID,
		AccountID:                account.ID,
		Engine:                   string(mode),
		Model:                    model,
		StopReason:               t.res.StopReason,
		Turns:                    t.res.Turns,
		ToolCalls:                t.res.ToolCalls,
		InputTokens:              t.res.InputTokens,
		OutputTokens:             t.res.OutputTokens,
		CacheReadInputTokens:     t.res.CacheReadInputTokens,
		CacheCreationInputTokens: t.res.CacheCreationInputTokens,
		CostUSD:                  t.res.CostUSD,
		DurationMS:               t.duration.Milliseconds(),
		ProviderRetries:          t.res.ProviderRetries,
	}
	if t.err != nil {
		r.Error = t.err.Error()
		r.StopReason = "error"
		if errors.Is(t.err, context.Canceled) {
			r.StopReason = "canceled"
		}
	}
	return r
}

// writeUsageReport writes the report atomically: a reader polling the path
// sees either no file or a complete one, never half of it.
func writeUsageReport(path string, r usageReport) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".usage-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	// CreateTemp makes the file 0600; the harness reads it as another user.
	if err := os.Chmod(tmpName, 0o644); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return fmt.Errorf("rename: %w", err)
	}
	return nil
}
