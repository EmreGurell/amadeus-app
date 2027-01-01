package cliexec

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"strings"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/callerenv"
	"amadeus/internal/router"
	"amadeus/internal/turnbudget"
)

const (
	maxClaudeAttachmentBytes              int64 = 32 << 20
	maxConcurrentClaudeAttachmentRequests       = 1
)

// Claude attachment payloads keep both media and JSON in memory. One global
// slot bounds that cost across all Executor instances.
var claudeAttachmentRequestSlots = make(chan struct{}, maxConcurrentClaudeAttachmentRequests)

func (e *Executor) runClaudeStreamWithAttachments(ctx context.Context, account accounts.Account, prompt string, args []string, workDir, cliSessionID string, agent *agents.Agent, attachments []router.StreamAttachment, onStart func() error, onEvent func(router.StreamEvent)) (router.Result, error) {
	ctx, cancel := turnbudget.WithInactivityTimeout(ctx, resolveTimeout(e.Timeout, agent))
	defer cancel()
	release, err := acquireClaudeAttachmentSlot(ctx)
	if err != nil {
		return router.Result{}, fmt.Errorf("cliexec: wait for Claude attachment slot: %w", err)
	}
	defer release()
	if err := validateClaudeAttachmentSizes(attachments); err != nil {
		return router.Result{}, err
	}
	input, err := encodeClaudeStreamInput(prompt, attachments)
	if err != nil {
		return router.Result{}, err
	}
	cmd, effectiveWorkDir, cleanup, err := e.buildClaudeAttachmentCommand(ctx, account, args, workDir, cliSessionID, agent)
	if err != nil {
		return router.Result{}, err
	}
	defer func() { _ = cleanup() }()
	if onStart != nil {
		if err := onStart(); err != nil {
			return router.Result{}, err
		}
	}
	return e.runCommandStream(ctx, account, cmd, effectiveWorkDir, nil, input, streamTurn{resumed: cliSessionID != ""}, onEvent, cancel)
}

func (e *Executor) buildClaudeAttachmentCommand(ctx context.Context, account accounts.Account, args []string, workDir, cliSessionID string, agent *agents.Agent) (*exec.Cmd, string, func() error, error) {
	e.carrySession(account, cliSessionID)
	env, err := e.accountEnv(account)
	if err != nil {
		return nil, "", nil, fmt.Errorf("cliexec: %s (account %s): %w", account.Command, account.ID, err)
	}
	identity := ""
	if agent != nil {
		identity = agents.RuntimeContext(*agent)
	}
	idArgs, _, effectiveWorkDir, cleanupIdentity, err := prepareIdentity(account.Brand, identity, workDir)
	if err != nil {
		return nil, "", nil, fmt.Errorf("cliexec: %s (account %s): %w", account.Command, account.ID, err)
	}
	cmd := exec.CommandContext(ctx, account.Command, buildClaudeStreamArgs(ctx, account.Command, append(idArgs, args...), cliSessionID)...)
	cmd.Env = callerenv.Append(ctx, env)
	isolateProcessGroup(cmd)
	if effectiveWorkDir != "" {
		cmd.Dir = effectiveWorkDir
	}
	return cmd, effectiveWorkDir, cleanupIdentity, nil
}

func acquireClaudeAttachmentSlot(ctx context.Context) (func(), error) {
	select {
	case claudeAttachmentRequestSlots <- struct{}{}:
		if err := turnbudget.Error(ctx); err != nil {
			<-claudeAttachmentRequestSlots
			return nil, err
		}
		return func() { <-claudeAttachmentRequestSlots }, nil
	case <-ctx.Done():
		return nil, turnbudget.Error(ctx)
	}
}

// buildClaudeStreamArgs is every streamed Claude turn's argv; the prompt goes
// to stdin. --verbose is required alongside --output-format stream-json in
// --print mode (claude itself errors without it).
func buildClaudeStreamArgs(ctx context.Context, command string, extra []string, cliSessionID string) []string {
	return claudeStreamArgs(ctx, command, extra, cliSessionID, false)
}

// claudeStreamArgs is buildClaudeStreamArgs with, for a turn that takes input
// while it runs (H2.8b), --replay-user-messages: the CLI then echoes every
// stdin user message, with our uuid, when it starts on it. Turns without input
// never get the flag, so their argv and stream stay as they were.
func claudeStreamArgs(ctx context.Context, command string, extra []string, cliSessionID string, replay bool) []string {
	base := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose"}
	if claudeThinkingDisplaySupported(ctx, command) {
		base = append(base, "--thinking-display", "summarized")
	}
	if replay {
		base = append(base, "--replay-user-messages")
	}
	if cliSessionID != "" {
		base = append(base, "--resume", cliSessionID)
		if anchor := claudeForkAnchor(ctx); anchor != "" {
			// A branch of that session (H2.8c, RunForkStream): only these
			// arguments differ from resuming it.
			base = append(base, claudeForkArgs(anchor)...)
		}
	}
	return append(base, extra...)
}

func validateClaudeAttachmentSizes(attachments []router.StreamAttachment) error {
	var total int64
	for _, attachment := range attachments {
		size, err := claudeAttachmentSize(attachment, maxClaudeAttachmentBytes-total)
		if err != nil {
			return err
		}
		total += size
	}
	return nil
}

func claudeAttachmentSize(attachment router.StreamAttachment, remaining int64) (int64, error) {
	if attachment.Kind == "text" {
		return 0, nil
	}
	if attachment.Kind != "image" && attachment.Kind != "pdf" {
		return 0, fmt.Errorf("cliexec: unsupported Claude attachment kind %q", attachment.Kind)
	}
	info, err := os.Stat(attachment.Path)
	if err != nil {
		return 0, fmt.Errorf("cliexec: stat attachment %s: %w", attachment.Name, err)
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("cliexec: invalid attachment %s", attachment.Name)
	}
	if info.Size() > remaining {
		return 0, totalClaudeAttachmentLimitError()
	}
	return info.Size(), nil
}

type claudeAttachmentStreamInput struct {
	Type    string                        `json:"type"`
	Message claudeAttachmentStreamMessage `json:"message"`
}

type claudeAttachmentStreamMessage struct {
	Role    string                        `json:"role"`
	Content []claudeAttachmentStreamBlock `json:"content"`
}

type claudeAttachmentStreamBlock struct {
	Type   string                        `json:"type"`
	Source *claudeAttachmentStreamSource `json:"source,omitempty"`
	Text   string                        `json:"text,omitempty"`
}

type claudeAttachmentStreamSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

func encodeClaudeStreamInput(prompt string, attachments []router.StreamAttachment) ([]byte, error) {
	input := claudeAttachmentStreamInput{Type: "user", Message: claudeAttachmentStreamMessage{Role: "user"}}
	var total int64
	for index, attachment := range attachments {
		if attachment.Kind == "text" {
			continue
		}
		data, err := readClaudeAttachment(attachment, maxClaudeAttachmentBytes-total)
		if err != nil {
			return nil, err
		}
		total += int64(len(data))
		mediaType := claudeAttachmentMIME(attachment, data)
		if mediaType == "" {
			return nil, fmt.Errorf("cliexec: unsupported Claude media type for %s", attachment.Name)
		}
		blockType := "image"
		if attachment.Kind == "pdf" {
			blockType = "document"
		}
		input.Message.Content = append(input.Message.Content, claudeAttachmentStreamBlock{
			Type: "text",
			Text: fmt.Sprintf("Ek %d: %s (%s)", index+1, router.SanitizeAttachmentName(attachment.Name), mediaType),
		})
		input.Message.Content = append(input.Message.Content, claudeAttachmentStreamBlock{
			Type: blockType,
			Source: &claudeAttachmentStreamSource{
				Type: "base64", MediaType: mediaType, Data: base64.StdEncoding.EncodeToString(data),
			},
		})
	}
	input.Message.Content = append(input.Message.Content, claudeAttachmentStreamBlock{Type: "text", Text: prompt})
	encoded, err := json.Marshal(input)
	if err != nil {
		return nil, fmt.Errorf("cliexec: encode Claude attachment input: %w", err)
	}
	return append(encoded, '\n'), nil
}

func readClaudeAttachment(attachment router.StreamAttachment, remaining int64) ([]byte, error) {
	file, err := os.Open(attachment.Path)
	if err != nil {
		return nil, fmt.Errorf("cliexec: open attachment %s: %w", attachment.Name, err)
	}
	data, readErr := io.ReadAll(io.LimitReader(file, remaining+1))
	closeErr := file.Close()
	if readErr != nil {
		return nil, fmt.Errorf("cliexec: read attachment %s: %w", attachment.Name, readErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("cliexec: close attachment %s: %w", attachment.Name, closeErr)
	}
	if int64(len(data)) > remaining {
		return nil, totalClaudeAttachmentLimitError()
	}
	return data, nil
}

func claudeAttachmentMIME(attachment router.StreamAttachment, data []byte) string {
	mediaType := attachment.MIME
	if mediaType == "" {
		mediaType = http.DetectContentType(data)
	}
	parsed, _, err := mime.ParseMediaType(mediaType)
	if err != nil {
		return ""
	}
	if attachment.Kind == "image" && strings.HasPrefix(parsed, "image/") {
		return parsed
	}
	if attachment.Kind == "pdf" && parsed == "application/pdf" {
		return parsed
	}
	return ""
}

func totalClaudeAttachmentLimitError() error {
	return fmt.Errorf("%w: Claude attachments exceed the %d MiB raw-data limit", router.ErrStreamAttachmentTooLarge, maxClaudeAttachmentBytes>>20)
}
