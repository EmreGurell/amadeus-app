package taskrunner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/conversation"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// GatewayExecutor sends CLI agents through Router and native agents through
// the in-process harness. Both paths use the gateway's existing account data.
type GatewayExecutor struct {
	Router        *router.Router
	Engine        *engine.Deps
	Broker        *approval.Broker
	Conversations *conversation.Store
	WorkDir       string
}

func (e *GatewayExecutor) Execute(ctx context.Context, task Task, hooks ApprovalHooks) (ExecutionResult, error) {
	return e.ExecuteInWorkDir(ctx, task, hooks, e.WorkDir)
}

func (e *GatewayExecutor) ExecuteInWorkDir(ctx context.Context, task Task, hooks ApprovalHooks, workDir string) (ExecutionResult, error) {
	clone := *e
	clone.WorkDir = workDir
	workDir, err := clone.resolveWorkDir()
	if err != nil {
		return ExecutionResult{}, err
	}
	if isModelTargetTask(task) {
		return clone.executeCLI(ctx, task, workDir)
	}
	if e.Engine == nil {
		return ExecutionResult{}, fmt.Errorf("taskrunner: harness engine yapılandırılmamış")
	}
	req := engine.Request{
		SessionID: task.SessionID, AgentID: task.RequestedAgentID,
		WorkDir: workDir, PreApproved: task.PreApproved,
	}
	_, _, mode, err := e.Engine.Resolve(req)
	if err != nil {
		return ExecutionResult{}, err
	}
	if mode != agents.EngineNative {
		return clone.executeCLI(ctx, task, workDir)
	}
	return clone.executeNative(ctx, task, req, hooks)
}

// resolveWorkDir is the one working-directory contract both engines share
// (QA-6). The native engine has always demanded an explicit root; the CLI
// path used to send none at all, so the subprocess inherited the gateway's
// own cwd - the directory holding accounts, harness state and receipts.
// An unset or unusable root fails the task instead of running a coding agent
// there.
func (e *GatewayExecutor) resolveWorkDir() (string, error) {
	dir := strings.TrimSpace(e.WorkDir)
	if dir == "" {
		return "", fmt.Errorf("taskrunner: görev çalışma kökü yapılandırılmamış")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("taskrunner: çalışma kökü çözümlenemedi (%s): %w", dir, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("taskrunner: çalışma kökü kullanılamıyor (%s): %w", abs, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("taskrunner: çalışma kökü bir dizin değil: %s", abs)
	}
	return abs, nil
}

func (e *GatewayExecutor) executeCLI(ctx context.Context, task Task, workDir string) (ExecutionResult, error) {
	if e.Router == nil {
		return ExecutionResult{}, fmt.Errorf("taskrunner: router yapılandırılmamış")
	}
	result, err := e.Router.Route(ctx, router.Request{
		AgentID: task.RequestedAgentID, SessionID: task.SessionID, Prompt: task.Prompt,
		Brand: task.TargetBrand, Model: task.Model, AccountID: task.RequestedAccountID,
		Effort: task.Effort, Fast: task.Fast, WorkDir: workDir,
		// Amadeus#27 1b: this executor is a background, lease-renewed
		// runner (runner.go's taskLease), not a client blocking on an open
		// HTTP connection - it tolerates Route waiting out an exhausted
		// account instead of failing the task outright. See
		// router.Request.WaitForAccount's own doc comment.
		WaitForAccount: true,
	})
	if err != nil {
		return ExecutionResult{}, err
	}
	execution := ExecutionResult{Output: result.Output, AccountID: result.AccountID}
	if result.ExitCode != 0 {
		// QA-2: a CLI that ran and exited non-zero comes back as a Response,
		// not an error - Route's job is to report what happened, not to
		// decide what it means. For a queue task it means failure, whatever
		// the CLI printed on stdout first. The output travels with the error
		// so the failed row still shows what the agent said; the diagnostic
		// is the router's already masked and capped text (stderrdiag.go), so
		// no raw stderr passes through here.
		return execution, fmt.Errorf("taskrunner: %s hesabında CLI başarısız: %s",
			result.AccountID, exitDiagnostic(result))
	}
	return execution, nil
}

func exitDiagnostic(result *router.Response) string {
	if result.Diagnostic != "" {
		return result.Diagnostic
	}
	return fmt.Sprintf("exit code %d", result.ExitCode)
}

func (e *GatewayExecutor) executeNative(ctx context.Context, task Task, req engine.Request, hooks ApprovalHooks) (ExecutionResult, error) {
	if task.TargetBrand != "" || task.Model != "" || task.RequestedAccountID != "" || task.Effort != "" || task.Fast {
		return ExecutionResult{}, fmt.Errorf("taskrunner: native harness düz model/hesap/efor/fast hedefini desteklemiyor")
	}
	if e.Broker == nil || e.Conversations == nil {
		return ExecutionResult{}, fmt.Errorf("taskrunner: native harness yapılandırılmamış")
	}
	// A restore of this session must wait for the turn (H2.5b): the gateway's
	// own turn bookkeeping never sees task runner turns.
	defer e.Engine.Checkpoints.MarkActive(task.SessionID)()
	e.Engine.InitializePathSessions()
	if hooks.Notices != nil {
		// NotifyUser and no other delivery tool (H7.3e-3b). Nobody is there to
		// answer a card, and one would pause the task.
		req.Notices = hooks.Notices.Host("", false)
		req.NoCards = []string{tools.ToolNotifyUser}
	}
	deps := *e.Engine
	deps.Asker = hookedAsker{base: e.Broker, hooks: hooks}
	built, err := deps.Build(req)
	if err != nil {
		return ExecutionResult{}, err
	}
	messages, err := e.loadConversation(task.SessionID)
	if err != nil {
		return ExecutionResult{}, err
	}
	result, err := built.Loop.Run(ctx, harness.RunRequest{
		SessionID: task.SessionID, AgentID: built.Agent.ID, AccountID: built.Account.ID,
		Brand: built.Account.Brand, WorkDir: built.WorkDir, Prompt: task.Prompt, Messages: messages,
	}, nil)
	if err != nil {
		// The runner reports cancellation as a terminal task error. Leaving the
		// native pending file behind would let a later approval resume work whose
		// queue row is already terminal, outside runner ownership.
		if ctx.Err() != nil && deps.Pending != nil {
			if deleteErr := deps.Pending.Delete(task.SessionID); deleteErr != nil {
				return ExecutionResult{}, fmt.Errorf("%w; pending onay temizlenemedi: %v", err, deleteErr)
			}
		}
		return ExecutionResult{}, err
	}
	if err := e.Conversations.Save(task.SessionID, result.Messages); err != nil {
		return ExecutionResult{}, err
	}
	return ExecutionResult{Output: lastAssistantText(result.Messages), AccountID: built.Account.ID}, nil
}

func (e *GatewayExecutor) loadConversation(sessionID string) ([]harness.Message, error) {
	messages, err := e.Conversations.Load(sessionID)
	if errors.Is(err, conversation.ErrNotFound) {
		return nil, nil
	}
	return messages, err
}

type hookedAsker struct {
	base  approval.Asker
	hooks ApprovalHooks
}

func (a hookedAsker) Ask(ctx context.Context, req approval.Request) (approval.Decision, error) {
	if a.hooks.Waiting != nil {
		a.hooks.Waiting(req)
	}
	decision, err := a.base.Ask(ctx, req)
	if err == nil && a.hooks.Resolved != nil {
		a.hooks.Resolved(req)
	}
	return decision, err
}

func lastAssistantText(messages []harness.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == harness.RoleAssistant && messages[i].Content != "" {
			return messages[i].Content
		}
	}
	return ""
}
