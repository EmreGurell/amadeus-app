package cliexec

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/router"
	"amadeus/internal/turnbudget"
)

// claudeCompactPrompt is the only prompt a compaction turn sends to Claude.
// It is a constant on purpose: slash commands are enabled for this turn alone,
// so what runs must never come from user text.
const claudeCompactPrompt = "/compact"

// codexPostCompactWait bounds the wait for the post-compaction rollout record
// (a variable only so tests can shorten it).
var codexPostCompactWait = codexContextHold

// RunCompactStream implements router.CompactStreamExecutor: it compacts the
// CLI conversation cliSessionID and streams compacting, compact and done.
func (e *Executor) RunCompactStream(ctx context.Context, account accounts.Account, args []string, workDir string, cliSessionID string, agent *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	if cliSessionID == "" {
		return router.Result{}, errors.New("cliexec: compaction needs an existing CLI session")
	}
	switch account.Brand {
	case "claude":
		return e.runStream(ctx, account, claudeCompactPrompt, claudeCompactArgs(args), workDir, cliSessionID, agent, false, nil, onEvent)
	case "codex":
		return e.runCodexCompact(ctx, account, args, workDir, cliSessionID, agent, onEvent)
	default:
		return router.Result{}, fmt.Errorf("cliexec: compaction is not supported for %s", account.Brand)
	}
}

// claudeCompactArgs is the turn's own argv minus --disable-slash-commands,
// which would answer /compact with "isn't available in this environment".
// Every other flag (bridge, tools, settings, model) stays as the chat has it.
func claudeCompactArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for _, arg := range args {
		if arg != "--disable-slash-commands" {
			out = append(out, arg)
		}
	}
	return out
}

// runCodexCompact compacts a Codex thread with a short-lived `codex app-server`
// over stdio JSON-RPC: `codex exec` has no compaction, it would send
// "/compact" to the model as a prompt. The account's (or agent's) CODEX_HOME
// is used, so the server writes to the same rollout `exec resume` reads. The
// chat's model, effort and service tier (args, as the turn's `exec` gets them)
// go to thread/resume, so the summary is written by the chat's own model.
func (e *Executor) runCodexCompact(ctx context.Context, account accounts.Account, args []string, workDir, threadID string, agent *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	ctx, cancel := turnbudget.WithInactivityTimeout(ctx, resolveTimeout(e.Timeout, agent))
	defer cancel()
	env, extra, err := e.agentAccountEnv(account, agent, threadID, nil)
	if err != nil {
		return router.Result{}, fmt.Errorf("cliexec: %s (account %s): %w", account.Command, account.ID, err)
	}
	codexHome := codexHomeOf(env)
	pre, _, preOK := codexUsageFromRollout(codexHome, threadID, time.Time{})
	startedAt := time.Now()

	if e.Usage != nil {
		defer e.Usage.BeginTurn(account)()
	}
	var session *codexCompactSession
	var outcome codexCompactOutcome
	run, err := e.runCodexAppServer(ctx, cancel, account, env, extra, workDir, func(rpc *codexRPCConn, stdout io.Reader) {
		session = &codexCompactSession{threadID: threadID, resume: codexCompactResumeParams(threadID, args), rpc: rpc, onEvent: onEvent}
		outcome = session.run(stdout)
	})
	if err != nil {
		return router.Result{}, err
	}
	lingered := run.lingered
	result := router.Result{Stderr: run.stderr}

	if !outcome.completed && ctx.Err() != nil && !lingered {
		return result, fmt.Errorf("cliexec: %s (account %s): %w", account.Command, account.ID, turnbudget.Error(ctx))
	}
	if !outcome.completed {
		// The terminal error event is the failure's only report: a nonzero
		// exit code would make the router send a second, generic one. The
		// router still sees the message in Stdout for rate limit detection.
		result.Stdout = outcome.message
		result.ReportedFailure = outcome.message
		onEvent(router.StreamEvent{Type: "error", Terminal: true, Message: outcome.message})
		return result, nil
	}

	compact := router.StreamEvent{Type: "compact", CompactTrigger: "manual"}
	if preOK {
		compact.PreTokens = pre.Tokens
	}
	post, postOK := codexPostCompactUsage(codexHome, threadID, startedAt, session.lastUsage)
	if postOK {
		compact.PostTokens = post.Tokens
	}
	onEvent(compact)
	done := router.StreamEvent{Type: "done", CLISessionID: threadID}
	if postOK {
		setCodexContext(&done, post)
	}
	onEvent(done)
	return result, nil
}

// codexPostCompactUsage is the context fill after the compaction: the rollout's
// token_count written since it started (the same record later turns' done
// reads), waited for briefly because the rollout may trail the protocol, and
// otherwise the server's own last thread/tokenUsage/updated.
func codexPostCompactUsage(codexHome, threadID string, since time.Time, notified *codexContextUsage) (codexContextUsage, bool) {
	deadline := time.Now().Add(codexPostCompactWait)
	for {
		if usage, _, ok := codexUsageFromRollout(codexHome, threadID, since); ok {
			return usage, true
		}
		if !time.Now().Before(deadline) {
			break
		}
		time.Sleep(codexContextPoll)
	}
	if notified != nil {
		return *notified, true
	}
	return codexContextUsage{}, false
}

// codexCompactResumeParams is thread/resume's params: the thread, plus the
// model, reasoning effort and service tier the chat's turns run with. The
// app-server has no -m flag; thread/resume takes model and serviceTier as
// fields and other settings in config (codex 0.160 ThreadResumeParams). Only
// these three are read from args; anything else there is exec's own.
func codexCompactResumeParams(threadID string, args []string) map[string]any {
	params := map[string]any{"threadId": threadID, "excludeTurns": true}
	config := map[string]any{}
	for i := 0; i < len(args); i++ {
		flag, value, inline := strings.Cut(args[i], "=")
		switch flag {
		case "-m", "--model", "-c", "--config":
		default:
			continue
		}
		if !inline {
			if i+1 >= len(args) {
				break
			}
			i++
			value = args[i]
		}
		if flag == "-m" || flag == "--model" {
			if value != "" {
				params["model"] = value
			}
			continue
		}
		key, setting, ok := strings.Cut(value, "=")
		if !ok || setting == "" {
			continue
		}
		switch key {
		case "model":
			params["model"] = strings.Trim(setting, `"`)
		case "model_reasoning_effort":
			config[key] = strings.Trim(setting, `"`)
		case "service_tier":
			params["serviceTier"] = strings.Trim(setting, `"`)
		}
	}
	if len(config) > 0 {
		params["config"] = config
	}
	return params
}

type codexCompactOutcome struct {
	completed bool
	message   string
}

// codexCompactSession drives one app-server through
// initialize → initialized → thread/resume → thread/compact/start and waits
// for the thread's turn/completed (the compaction runs as a turn whose item is
// a contextCompaction; no thread/compacted notification is sent).
type codexCompactSession struct {
	threadID string
	resume   map[string]any // thread/resume params
	rpc      *codexRPCConn
	onEvent  func(router.StreamEvent)

	compactSent bool
	compacting  bool
	lastError   string
	lastUsage   *codexContextUsage
}

func (s *codexCompactSession) run(stdout io.Reader) codexCompactOutcome {
	if err := s.rpc.initialize(); err != nil {
		return codexCompactOutcome{message: "Codex sıkıştırması başlatılamadı"}
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), streamMaxScanLine)
	for sc.Scan() {
		var msg codexRPCMessage
		if json.Unmarshal(sc.Bytes(), &msg) != nil {
			continue
		}
		if outcome, done := s.handle(msg); done {
			return outcome
		}
	}
	message := "Codex sıkıştırmayı bitirmeden kapandı"
	if s.lastError != "" {
		message += ": " + s.lastError
	}
	return codexCompactOutcome{message: message}
}

func (s *codexCompactSession) handle(msg codexRPCMessage) (codexCompactOutcome, bool) {
	switch {
	case msg.isRequest():
		s.rpc.refuse(msg)
		return codexCompactOutcome{}, false
	case msg.isResponse():
		return s.handleResponse(msg)
	default:
		return s.handleNotification(msg)
	}
}

func (s *codexCompactSession) handleResponse(msg codexRPCMessage) (codexCompactOutcome, bool) {
	id, ok := msg.responseID()
	if !ok {
		return codexCompactOutcome{}, false
	}
	if msg.Error != nil {
		step := map[int]string{codexRPCInitialize: "başlatılamadı", codexRPCResume: "oturumu açamadı", codexRPCCompact: "başlatılamadı"}[id]
		if step == "" {
			return codexCompactOutcome{}, false
		}
		return codexCompactOutcome{message: "Codex sıkıştırması " + step + ": " + msg.Error.Message}, true
	}
	var err error
	switch id {
	case codexRPCInitialize:
		if err = s.rpc.initialized(); err == nil {
			err = s.rpc.request(codexRPCResume, "thread/resume", s.resume)
		}
	case codexRPCResume:
		s.compactSent = true
		err = s.rpc.request(codexRPCCompact, "thread/compact/start", map[string]string{"threadId": s.threadID})
	}
	if err != nil {
		return codexCompactOutcome{message: "Codex sıkıştırması başlatılamadı"}, true
	}
	return codexCompactOutcome{}, false
}

func (s *codexCompactSession) handleNotification(msg codexRPCMessage) (codexCompactOutcome, bool) {
	var params struct {
		ThreadID string `json:"threadId"`
		Item     *struct {
			Type string `json:"type"`
		} `json:"item"`
		Turn *struct {
			Status string `json:"status"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		} `json:"turn"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		WillRetry  bool `json:"willRetry"`
		TokenUsage *struct {
			Last *struct {
				InputTokens       int `json:"inputTokens"`
				CachedInputTokens int `json:"cachedInputTokens"`
				OutputTokens      int `json:"outputTokens"`
				TotalTokens       int `json:"totalTokens"`
			} `json:"last"`
			ModelContextWindow int `json:"modelContextWindow"`
		} `json:"tokenUsage"`
	}
	if json.Unmarshal(msg.Params, &params) != nil || (params.ThreadID != "" && params.ThreadID != s.threadID) {
		return codexCompactOutcome{}, false
	}
	switch msg.Method {
	case "item/started":
		if params.Item != nil && params.Item.Type == "contextCompaction" && !s.compacting {
			s.compacting = true
			s.onEvent(router.StreamEvent{Type: "compacting"})
		}
	case "thread/tokenUsage/updated":
		if u := params.TokenUsage; u != nil && u.Last != nil {
			usage := codexContextUsage{Tokens: u.Last.TotalTokens, Window: u.ModelContextWindow,
				Input: u.Last.InputTokens, Cached: u.Last.CachedInputTokens, Output: u.Last.OutputTokens}
			if usage.Tokens > 0 && usage.Window > 0 && usage.Tokens <= usage.Window {
				s.lastUsage = &usage
			}
		}
	case "error":
		if params.Error != nil && !params.WillRetry {
			s.lastError = params.Error.Message
		}
	case "turn/completed":
		if !s.compactSent || params.Turn == nil {
			return codexCompactOutcome{}, false
		}
		if params.Turn.Status == "completed" {
			if !s.compacting {
				// A turn that never ran a contextCompaction item did not
				// compact anything; reporting compact would be a lie.
				return codexCompactOutcome{message: "Codex sıkıştırması gerçekleşmedi: tur sıkıştırma yapmadan bitti"}, true
			}
			return codexCompactOutcome{completed: true}, true
		}
		message := s.lastError
		if params.Turn.Error != nil && params.Turn.Error.Message != "" {
			message = params.Turn.Error.Message
		}
		if message == "" {
			message = "durum " + params.Turn.Status
		}
		return codexCompactOutcome{message: "Codex sıkıştırması tamamlanamadı: " + message}, true
	}
	return codexCompactOutcome{}, false
}
