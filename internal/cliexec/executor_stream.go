package cliexec

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/agyacp"
	"amadeus/internal/bridgeauth"
	"amadeus/internal/callerenv"
	"amadeus/internal/harness"
	ollamaprovider "amadeus/internal/harness/provider/ollama"
	"amadeus/internal/router"
	"amadeus/internal/turnbudget"
)

// RunStream implements router.StreamExecutor: runs one CLI invocation as a
// subprocess, forwarding normalized events to onEvent as they arrive
// instead of buffering the whole response like Run does. Reuses Run's
// account isolation (config-dir env var) and timeout handling (resolveTimeout)
// verbatim. agent - see Run's doc comment; identical identity-injection
// contract.
func (e *Executor) RunStream(ctx context.Context, account accounts.Account, prompt string, args []string, workDir string, cliSessionID string, agent *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	return e.runStream(ctx, account, prompt, args, workDir, cliSessionID, agent, false, nil, onEvent)
}

// RunStreamWithInput implements router.InputStreamExecutor: RunStream whose
// running turn can take more user messages through input (H2.8b). Only a
// Claude turn opens input, and only when the CLI accepts
// --replay-user-messages (the echo that tells which messages it started on);
// any other turn runs exactly like RunStream and input is never opened.
func (e *Executor) RunStreamWithInput(ctx context.Context, account accounts.Account, prompt string, args []string, workDir string, cliSessionID string, agent *agents.Agent, input *router.TurnInput, onEvent func(router.StreamEvent)) (router.Result, error) {
	return e.runStream(ctx, account, prompt, args, workDir, cliSessionID, agent, false, input, onEvent)
}

// RunStreamWithImageGeneration is used only by one-to-one chat streams. The
// ordinary RunStream path and durable harness turns leave rollout monitoring
// disabled.
func (e *Executor) RunStreamWithImageGeneration(ctx context.Context, account accounts.Account, prompt string, args []string, workDir string, cliSessionID string, agent *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	return e.runStream(ctx, account, prompt, args, workDir, cliSessionID, agent, true, nil, onEvent)
}

func (e *Executor) runStream(ctx context.Context, account accounts.Account, prompt string, args []string, workDir string, cliSessionID string, agent *agents.Agent, watchImageGeneration bool, input *router.TurnInput, onEvent func(router.StreamEvent)) (router.Result, error) {
	turnStartedAt := time.Now()
	timeout := resolveTimeout(e.Timeout, agent)
	ctx, cancel := turnbudget.WithInactivityTimeout(ctx, timeout)
	defer cancel()

	if account.Brand == agyacp.Brand {
		return e.runAntigravity(ctx, cancel, account, prompt, args, workDir, cliSessionID, agent, nil, nil, onEvent)
	}

	// Same per-machine config-dir resolution as the blocking Run - a streamed
	// invocation isolates the account's login exactly the same way.
	env, args, err := e.agentAccountEnv(account, agent, cliSessionID, args)
	if err != nil {
		return router.Result{}, fmt.Errorf("cliexec: %s (account %s): %w", account.Command, account.ID, err)
	}
	// Probes the CLI for the bridge's headers helper once per build and falls
	// back to the older variable route for a CLI that lacks it.
	streamEnv, args, err := bridgeauth.PrepareCodex(account.Command, callerenv.Append(ctx, env), args)
	if err != nil {
		return router.Result{}, err
	}

	identity := ""
	if agent != nil {
		identity = agents.RuntimeContext(*agent)
	}
	idArgs, promptPrefix, effectiveWorkDir, cleanupIdentity, err := prepareIdentity(account.Brand, identity, workDir, args...)
	if err != nil {
		return router.Result{}, fmt.Errorf("cliexec: %s (account %s): %w", account.Command, account.ID, err)
	}
	defer func() { _ = cleanupIdentity() }()

	// Claude reads the prompt from stdin (see claude_stdin.go), never argv.
	var claudeInput []byte
	if account.Brand == "claude" {
		if claudeInput, err = encodeClaudeTextInput(promptPrefix + prompt); err != nil {
			return router.Result{}, err
		}
	}
	if account.Brand != "claude" || (input != nil && !claudeReplaySupported(ctx, account.Command)) {
		// Without the echo the gateway cannot tell whether a message it wrote
		// was acted on, so such a turn takes no input at all.
		input = nil
	}
	var streamArgs []string
	if input != nil {
		streamArgs = claudeStreamArgs(ctx, account.Command, append(idArgs, args...), cliSessionID, true)
	} else {
		streamArgs = buildStreamArgs(ctx, account, promptPrefix+prompt, append(idArgs, args...), cliSessionID)
	}
	cmd := exec.CommandContext(ctx, account.Command, streamArgs...)
	doneArgv, err := shortenArgv(cmd, account.Brand, promptPrefix+prompt)
	if err != nil {
		return router.Result{}, err
	}
	defer doneArgv()
	cmd.Env = streamEnv
	// Cancelling this call must stop the agent's whole process tree, not just
	// the process Amadeus started - see isolateProcessGroup.
	isolateProcessGroup(cmd)
	if effectiveWorkDir != "" {
		cmd.Dir = effectiveWorkDir
	}
	if account.Brand == "codex" {
		if codexHome := codexHomeOf(env); codexHome != "" {
			filler := newCodexContextFiller(codexHome, turnStartedAt, onEvent)
			onEvent = filler.Emit
			// After the process has exited: a held done goes out before RunStream returns.
			defer filler.Flush()
		}
	}
	var rollout *codexRolloutWatcher
	if account.Brand == "codex" {
		rollout = watchCodexRollout(ctx, env, cliSessionID, turnStartedAt, watchImageGeneration, onEvent)
	}
	turn := streamTurn{resumed: cliSessionID != ""}
	if account.Brand == "codex" && turn.resumed {
		// Before codex starts: its own process adds this turn to the same total.
		turn.codexUsage = readCodexUsageBase(codexHomeOf(env), cliSessionID)
	}
	turn.input = input
	return e.runCommandStream(ctx, account, cmd, effectiveWorkDir, rollout, claudeInput, turn, onEvent, cancel)
}

// watchCodexRollout follows the turn's rollout for what its caller wants from
// it - generated images, and the ended tool calls of a bridged turn - or
// returns nil when that is nothing.
func watchCodexRollout(ctx context.Context, env []string, cliSessionID string, turnStartedAt time.Time, images bool, onEvent func(router.StreamEvent)) *codexRolloutWatcher {
	var image *codexImageGenRollout
	if codexHome := environmentValue(env, "CODEX_HOME"); images && codexHome != "" {
		image = newCodexImageGenRollout(codexHome, cliSessionID, turnStartedAt, func(generated codexImageGenerationEvent) {
			onEvent(router.StreamEvent{
				Type: "image_generation", Status: generated.status, CallID: generated.callID,
				Message: generated.message, ImagePath: generated.path,
			})
		})
	}
	codexHome := codexHomeOf(env)
	var calls *codexCallRollout
	if watch := router.CodexCallWatchFrom(ctx); watch != nil && codexHome != "" {
		calls = newCodexCallRollout(watch)
	}
	if image == nil && calls == nil {
		return nil
	}
	return startCodexRolloutWatcher(ctx, codexHome, cliSessionID, image, calls)
}

// killCommand ends a started command the way cancelling its context would:
// through cmd.Cancel, which isolateProcessGroup points at the whole process
// group on unix.
func killCommand(cmd *exec.Cmd) {
	if cmd.Cancel != nil {
		_ = cmd.Cancel()
		return
	}
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// streamTurn is what a stream parser needs to know about the CLI session the
// process continues: a resumed session reports running totals that include
// turns earlier processes already reported (see claudeTurnCost and
// codexUsageBase).
type streamTurn struct {
	resumed    bool
	codexUsage codexUsageBase
	// input: a Claude turn that takes user messages while it runs (H2.8b).
	input *router.TurnInput
}

// runCommandStream runs cmd and parses its stdout. claudeInput, when set, is a
// Claude turn's stream-json user message: it goes to stdin, which stays open
// for the post-result context usage request (claudeTurnIO).
func (e *Executor) runCommandStream(ctx context.Context, account accounts.Account, cmd *exec.Cmd, effectiveWorkDir string, rollout *codexRolloutWatcher, claudeInput []byte, turn streamTurn, onEvent func(router.StreamEvent), cancel context.CancelFunc) (router.Result, error) {
	if rollout != nil {
		defer rollout.Finish()
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return router.Result{}, fmt.Errorf("cliexec: stdout pipe %s (account %s): %w", account.Command, account.ID, err)
	}
	var claudeIO *claudeTurnIO
	if claudeInput != nil {
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return router.Result{}, fmt.Errorf("cliexec: stdin pipe %s (account %s): %w", account.Command, account.ID, err)
		}
		claudeIO = newClaudeTurnIO(stdin, onEvent)
		claudeIO.input = turn.input
		if turn.input != nil {
			claudeIO.kill = func() { killCommand(cmd) }
		}
		onEvent = claudeIO.Emit
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if e.Usage != nil {
		defer e.Usage.BeginTurn(account)()
	}
	if err := cmd.Start(); err != nil {
		if claudeIO != nil {
			claudeIO.closeStdin()
		}
		return router.Result{}, fmt.Errorf("cliexec: start %s (account %s): %w", account.Command, account.ID, err)
	}

	release := e.Processes.Track(ctx, cmd.Process.Pid, cancel)
	defer release()

	var observe func(json.RawMessage)
	if e.Usage != nil {
		observe = func(data json.RawMessage) { e.Usage.ObserveClaude(account, data, time.Now()) }
	}
	reader := activityReader{ctx: ctx, reader: stdout}
	var result router.Result
	if claudeIO != nil {
		claudeIO.start(claudeInput)
		parser := NewClaudeStreamParser(effectiveWorkDir)
		parser.resumed = turn.resumed
		parser.OnRateLimit = observe
		parser.OnControlResponse = claudeIO.controlResponse
		parser.OnResult = claudeIO.resultSeen
		if claudeIO.input != nil {
			parser.OnInputProcessed = claudeIO.processed
		}
		result = streamJSONL(reader, parser.Parse, onEvent)
		claudeIO.Finish()
		if done, ok := claudeIO.turnDone(); ok {
			// A turn that took input may span several CLI results; done
			// (and so the receipt) covers all of them.
			result.CostUSD, result.InputTokens, result.OutputTokens = done.CostUSD, done.InputTokens, done.OutputTokens
		}
	} else {
		result = streamAndParseTurn(account.Brand, reader, onEvent, rollout, observe, turn, effectiveWorkDir)
	}
	runErr := cmd.Wait()
	result.Stderr = stderrBuf.String()

	if ctx.Err() != nil {
		return result, fmt.Errorf("cliexec: %s (account %s): %w", account.Command, account.ID, turnbudget.Error(ctx))
	}

	var exitErr *exec.ExitError
	if runErr != nil && claudeIO != nil && claudeIO.killedAfterDone() && errors.As(runErr, &exitErr) {
		// The turn had ended; the gateway killed the process so it would
		// not start on a message nobody waits for (claudeTurnIO.cutProcessLocked).
		runErr = nil
	}
	switch {
	case runErr == nil:
		result.ExitCode = 0
		// ollama never self-reports success via its own event stream
		// (unlike claude/codex's "done"/"result" envelopes) - RunStream
		// emits the terminal event itself once the process is confirmed to
		// have exited cleanly, keeping this brand-specific knowledge inside
		// cliexec rather than leaking it to router/httpapi.
		if account.Brand == "ollama" {
			onEvent(OllamaDoneEvent())
		}
		return result, nil
	case errors.As(runErr, &exitErr):
		result.ExitCode = exitErr.ExitCode()
		return result, nil
	default:
		return result, fmt.Errorf("cliexec: start %s (account %s): %w", account.Command, account.ID, runErr)
	}
}

func (e *Executor) RunStreamWithAttachments(ctx context.Context, account accounts.Account, prompt string, args []string, workDir string, cliSessionID string, agent *agents.Agent, attachments []router.StreamAttachment, onStart func() error, onEvent func(router.StreamEvent)) (router.Result, error) {
	if len(attachments) == 0 {
		if onStart != nil {
			if err := onStart(); err != nil {
				return router.Result{}, err
			}
		}
		return e.RunStream(ctx, account, prompt, args, workDir, cliSessionID, agent, onEvent)
	}
	if account.Brand == "claude" {
		return e.runClaudeStreamWithAttachments(ctx, account, prompt, args, workDir, cliSessionID, agent, attachments, onStart, onEvent)
	}
	if account.Brand == agyacp.Brand {
		ctx, cancel := turnbudget.WithInactivityTimeout(ctx, resolveTimeout(e.Timeout, agent))
		defer cancel()
		return e.runAntigravity(ctx, cancel, account, prompt, args, workDir, cliSessionID, agent, attachments, onStart, onEvent)
	}
	if account.Brand != "ollama" {
		return router.Result{}, fmt.Errorf("cliexec: structured attachment input is not supported for %s", account.Brand)
	}
	ctx, cancel := turnbudget.WithInactivityTimeout(ctx, resolveTimeout(e.Timeout, agent))
	defer cancel()
	releaseImageSlot, err := acquireOllamaImageRequestSlot(ctx)
	if err != nil {
		return router.Result{}, fmt.Errorf("cliexec: wait for Ollama image request slot: %w", err)
	}
	defer releaseImageSlot()
	identity := ""
	if agent != nil {
		identity = agents.RuntimeContext(*agent)
	}
	_, promptPrefix, _, cleanup, err := prepareIdentity(account.Brand, identity, workDir)
	if err != nil {
		return router.Result{}, err
	}
	defer func() { _ = cleanup() }()
	images, err := encodeOllamaImages(attachments)
	if err != nil {
		return router.Result{}, err
	}
	if onStart != nil {
		if err := onStart(); err != nil {
			return router.Result{}, err
		}
	}
	result, err := runOllamaImageStream(ctx, account, promptPrefix+prompt, images, e.OllamaHTTPClient, onEvent)
	if err != nil {
		return result, err
	}
	onEvent(router.StreamEvent{Type: "done", InputTokens: result.InputTokens, OutputTokens: result.OutputTokens})
	return result, nil
}

const (
	maxOllamaImageBytes              int64 = 20 << 20
	maxOllamaTotalImageBytes         int64 = 40 << 20
	maxConcurrentOllamaImageRequests       = 2
)

// Ollama image calls keep both raw and base64 image bytes in memory. A
// package-level semaphore bounds that memory across every Executor instance.
var ollamaImageRequestSlots = make(chan struct{}, maxConcurrentOllamaImageRequests)

func acquireOllamaImageRequestSlot(ctx context.Context) (func(), error) {
	select {
	case ollamaImageRequestSlots <- struct{}{}:
		if err := turnbudget.Error(ctx); err != nil {
			<-ollamaImageRequestSlots
			return nil, err
		}
		return func() { <-ollamaImageRequestSlots }, nil
	case <-ctx.Done():
		return nil, turnbudget.Error(ctx)
	}
}

func encodeOllamaImages(attachments []router.StreamAttachment) ([]string, error) {
	if err := validateOllamaImageSizes(attachments); err != nil {
		return nil, err
	}
	rawImages, err := readOllamaImageBytes(attachments)
	if err != nil {
		return nil, err
	}
	images := make([]string, 0, len(rawImages))
	for _, data := range rawImages {
		images = append(images, base64.StdEncoding.EncodeToString(data))
	}
	return images, nil
}

func validateOllamaImageSizes(attachments []router.StreamAttachment) error {
	var totalBytes int64
	for _, attachment := range attachments {
		if attachment.Kind != "image" {
			return fmt.Errorf("cliexec: unsupported Ollama attachment kind %q", attachment.Kind)
		}
		info, err := os.Stat(attachment.Path)
		if err != nil {
			return fmt.Errorf("cliexec: stat attachment %s: %w", attachment.Name, err)
		}
		if !info.Mode().IsRegular() || info.Size() > maxOllamaImageBytes {
			return fmt.Errorf("cliexec: invalid image attachment %s", attachment.Name)
		}
		if info.Size() > maxOllamaTotalImageBytes-totalBytes {
			return totalOllamaImageLimitError()
		}
		totalBytes += info.Size()
	}
	return nil
}

func readOllamaImageBytes(attachments []router.StreamAttachment) ([][]byte, error) {
	rawImages := make([][]byte, 0, len(attachments))
	var totalBytes int64
	for _, attachment := range attachments {
		data, err := readOllamaImage(attachment)
		if err != nil {
			return nil, err
		}
		if int64(len(data)) > maxOllamaTotalImageBytes-totalBytes {
			return nil, totalOllamaImageLimitError()
		}
		totalBytes += int64(len(data))
		rawImages = append(rawImages, data)
	}
	return rawImages, nil
}

func readOllamaImage(attachment router.StreamAttachment) ([]byte, error) {
	file, err := os.Open(attachment.Path)
	if err != nil {
		return nil, fmt.Errorf("cliexec: open attachment %s: %w", attachment.Name, err)
	}
	data, readErr := io.ReadAll(io.LimitReader(file, maxOllamaImageBytes+1))
	closeErr := file.Close()
	if readErr != nil {
		return nil, fmt.Errorf("cliexec: read attachment %s: %w", attachment.Name, readErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("cliexec: close attachment %s: %w", attachment.Name, closeErr)
	}
	if int64(len(data)) > maxOllamaImageBytes {
		return nil, fmt.Errorf("cliexec: invalid image attachment %s", attachment.Name)
	}
	return data, nil
}

func totalOllamaImageLimitError() error {
	return fmt.Errorf("%w: cliexec: total Ollama image data exceeds the %d MiB limit", router.ErrStreamAttachmentTooLarge, maxOllamaTotalImageBytes>>20)
}

func runOllamaImageStream(ctx context.Context, account accounts.Account, prompt string, images []string, client *http.Client, onEvent func(router.StreamEvent)) (router.Result, error) {
	provider := ollamaprovider.New(
		ollamaprovider.WithBaseURL(account.BaseURL),
		ollamaprovider.WithHTTPClient(client),
		// Match the text CLI path's --hidethinking behavior for image chats.
		ollamaprovider.WithThinking(false),
	)
	result, err := provider.Complete(ctx, harness.ProviderRequest{
		Model:    account.Model,
		Messages: []harness.Message{{Role: harness.RoleUser, Content: prompt}},
		Images:   images,
	}, func(event harness.ProviderEvent) {
		turnbudget.Activity(ctx)
		switch event.Type {
		case harness.EventText:
			onEvent(router.StreamEvent{Type: "text", Delta: event.Delta})
		case harness.EventThinking:
			onEvent(router.StreamEvent{Type: "thinking", Delta: event.Delta})
		}
	})
	if err != nil {
		if strings.HasPrefix(err.Error(), fmt.Sprintf("ollama: HTTP %d:", http.StatusTooManyRequests)) {
			return router.Result{Stderr: err.Error(), ExitCode: 1}, nil
		}
		return router.Result{Stdout: result.Content}, err
	}
	return router.Result{Stdout: result.Content, ExitCode: 0, InputTokens: result.InputTokens, OutputTokens: result.OutputTokens}, nil
}

// Reset before parsing so provider heartbeats and ignored envelopes count too.
type activityReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r activityReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if n > 0 {
		turnbudget.Activity(r.ctx)
	}
	return n, err
}

// buildStreamArgs maps prompt + extra args to one CLI's streaming
// invocation shape. cliSessionID, when set, resumes an existing
// conversation instead of starting a new one - new sessions deliberately
// don't pre-generate an id: both claude and codex hand back their own
// auto-assigned session/thread id on the first event (confirmed live,
// Amadeus#18 adım 1-2), simpler than generating one upfront and passing
// --session-id.
func buildStreamArgs(ctx context.Context, account accounts.Account, prompt string, extra []string, cliSessionID string) []string {
	var base []string
	switch account.Brand {
	case "claude":
		// The prompt goes to stdin as stream-json (claude_stdin.go).
		return buildClaudeStreamArgs(ctx, account.Command, extra, cliSessionID)
	case "codex":
		return buildCodexStreamArgs(prompt, extra, cliSessionID)
	case "ollama":
		base = OllamaStreamArgs(account.Model, prompt)
	default:
		base = []string{prompt}
	}
	return append(base, extra...)
}

// buildCodexStreamArgs puts every flag before the prompt and the prompt after
// "--": codex reads a positional prompt that is one of its subcommand names
// (help, review, resume, fork) as that subcommand, and one starting with "-"
// as a flag. Seen live on 0.160.1: `exec --json help` printed exec's help,
// `exec --json -V` its version, and `exec --json resume <id> --last` ran a
// turn on the folder's last session with the id as its prompt. Image flags
// (--image=<path>) go after resume, which takes them as its own.
func buildCodexStreamArgs(prompt string, extra []string, cliSessionID string) []string {
	imageArgs, otherArgs := splitCodexImageArgs(extra)
	base := []string{"exec", "--json", "-c", "model_reasoning_summary=detailed"}
	base = append(base, otherArgs...)
	if cliSessionID != "" {
		base = append(base, "resume")
		base = append(base, imageArgs...)
		return append(base, cliSessionID, "--", prompt)
	}
	base = append(base, imageArgs...)
	return append(base, "--", prompt)
}

func splitCodexImageArgs(args []string) (imageArgs, otherArgs []string) {
	for i := 0; i < len(args); i++ {
		flag, value, inline := strings.Cut(args[i], "=")
		if flag != "-i" && flag != "--image" {
			otherArgs = append(otherArgs, args[i])
			continue
		}
		if inline {
			imageArgs = append(imageArgs, "--image="+value)
			continue
		}
		if i+1 < len(args) {
			i++
			imageArgs = append(imageArgs, "--image="+args[i])
			continue
		}
		imageArgs = append(imageArgs, "--image=")
	}
	return imageArgs, otherArgs
}

// maxScanLine mirrors the blocking parser's line-length ceiling (see
// cliexec.go) - large enough for real tool output in one JSONL line, small
// enough to not read an unbounded amount into memory.
const streamMaxScanLine = 10 * 1024 * 1024

// streamAndParse reads stdout incrementally and dispatches to the right
// brand parser, forwarding every normalized event to onEvent as it's
// produced. Returns a Result shaped exactly like the blocking Executor's:
// Stdout accumulates enough text (response content AND any self-reported
// error message) for the existing RateLimitDetector to scan it the same
// way it scans a blocking call's Stdout - ExitCode/Stderr are filled in by
// the caller after cmd.Wait().
func streamAndParse(brand string, stdout io.Reader, onEvent func(router.StreamEvent), workDirs ...string) router.Result {
	return streamAndParseWithImageGen(brand, stdout, onEvent, nil, workDirs...)
}

func streamAndParseWithImageGen(brand string, stdout io.Reader, onEvent func(router.StreamEvent), rollout *codexRolloutWatcher, workDirs ...string) router.Result {
	return streamAndParseWithUsage(brand, stdout, onEvent, rollout, nil, workDirs...)
}
func streamAndParseWithUsage(brand string, stdout io.Reader, onEvent func(router.StreamEvent), rollout *codexRolloutWatcher, observe func(json.RawMessage), workDirs ...string) router.Result {
	return streamAndParseTurn(brand, stdout, onEvent, rollout, observe, streamTurn{}, workDirs...)
}

func streamAndParseTurn(brand string, stdout io.Reader, onEvent func(router.StreamEvent), rollout *codexRolloutWatcher, observe func(json.RawMessage), turn streamTurn, workDirs ...string) router.Result {
	workDir := ""
	if len(workDirs) > 0 {
		workDir = workDirs[0]
	}
	switch brand {
	case "claude":
		parser := NewClaudeStreamParser(workDir)
		parser.resumed = turn.resumed
		parser.OnRateLimit = observe
		return streamJSONL(stdout, parser.Parse, onEvent)
	case "codex":
		parser := NewCodexStreamParser(workDir)
		parser.rollout = rollout
		parser.usageBase = turn.codexUsage
		streamEvent := onEvent
		if rollout != nil {
			streamEvent = func(event router.StreamEvent) {
				if event.Type == "done" {
					rollout.Finish()
				}
				onEvent(event)
			}
		}
		return streamJSONL(stdout, parser.Parse, streamEvent)
	case "ollama":
		return streamOllama(stdout, onEvent)
	default:
		// Unknown brand: no structured parsing (same "pass prompt through"
		// stance as blocking buildArgs' default case) - raw stdout becomes
		// Stdout, no events forwarded.
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, stdout)
		return router.Result{Stdout: buf.String()}
	}
}

func streamJSONL(stdout io.Reader, parseLine func(string) []router.StreamEvent, onEvent func(router.StreamEvent)) router.Result {
	var textBuf strings.Builder
	var result router.Result

	// Only the CLI's own error reports go here (L1): the detector reads
	// them, never the model's text (router.Result.StructuredErrors).
	var cliErrors, terminalErrors strings.Builder
	addError := func(b *strings.Builder, text string) {
		if text == "" {
			return
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(text)
	}

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), streamMaxScanLine)
	for sc.Scan() {
		for _, e := range parseLine(sc.Text()) {
			if e.LimitSignal {
				result.LimitSignal = true
			}
			switch e.Type {
			case "text":
				textBuf.WriteString(e.Delta)
				if e.CLIError {
					addError(&cliErrors, e.Delta)
				}
			case "error":
				addError(&cliErrors, e.Message)
				if e.Terminal {
					addError(&terminalErrors, e.Message)
				}
				// Self-reported errors (e.g. claude's "session limit
				// reached") must land in Stdout too, not just onEvent -
				// DefaultRateLimitDetector scans Stdout/Stderr for
				// keywords, exactly as it does for a blocking call's
				// Stdout (which is the same result text either way).
				textBuf.WriteString(e.Message)
			case "done":
				result.CostUSD = e.CostUSD
				result.InputTokens = e.InputTokens
				result.OutputTokens = e.OutputTokens
			}
			onEvent(e)
		}
	}
	result.Stdout = textBuf.String()
	result.StructuredErrors = true
	result.CLIErrorText, result.TerminalCLIError = cliErrors.String(), terminalErrors.String()
	return result
}

// streamOllama has no JSON structure to parse - each raw stdout read
// becomes one "text" event verbatim (see stream_ollama.go). Unlike
// claude/codex, ollama never self-reports success/failure in its stdout,
// so this function does NOT emit a terminal event - RunStream emits
// OllamaDoneEvent itself once cmd.Wait() confirms a clean exit (see above).
func streamOllama(stdout io.Reader, onEvent func(router.StreamEvent)) router.Result {
	var textBuf strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := stdout.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			textBuf.Write(chunk)
			onEvent(OllamaTextEvent(chunk))
		}
		if err != nil {
			break
		}
	}
	return router.Result{Stdout: textBuf.String()}
}

func environmentValue(env []string, name string) string {
	prefix := name + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			return strings.TrimPrefix(entry, prefix)
		}
	}
	return ""
}
