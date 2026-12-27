package cliexec

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/agyacp"
	"amadeus/internal/callerenv"
	"amadeus/internal/gwtemp"
	"amadeus/internal/router"
	"amadeus/internal/turnbudget"
)

// An Antigravity turn runs through `agy acp` (internal/agyacp): one server per
// turn, closed when the turn ends; the conversation stays in the account's
// directory and the next turn resumes it by id. The CLI's prompt mode (`agy
// -p`) cannot take a session's MCP server with its key.

const (
	// antigravityExitGrace bounds how long the server may take to save and
	// exit after its stdin closed, or after a cancelled turn was told so.
	antigravityExitGrace = 3 * time.Second

	maxAntigravityImageBytes      int64 = 20 << 20
	maxAntigravityTotalImageBytes int64 = 30 << 20

	// antigravityFailurePrefix starts the message agy sends in place of an
	// answer when a turn failed (a missing licence, a limit); the turn itself
	// then ends normally. Seen live on 1.6.4.
	antigravityFailurePrefix = "\n⚠ "
)

// antigravityArgs is what a turn's argv can ask for. The argv is this
// package's own small language: agy takes these settings over the protocol.
type antigravityArgs struct{ mcpConfig, model, effort string }

func parseAntigravityArgs(args []string) (antigravityArgs, error) {
	var out antigravityArgs
	for i := 0; i < len(args); i++ {
		flag, value, inline := strings.Cut(args[i], "=")
		var target *string
		switch flag {
		case "--mcp-config":
			target = &out.mcpConfig
		case "--model":
			target = &out.model
		case "--effort":
			target = &out.effort
		default:
			return out, fmt.Errorf("cliexec: Antigravity %q seçeneğini desteklemiyor", flag)
		}
		if !inline {
			if i++; i >= len(args) {
				return out, fmt.Errorf("cliexec: %s değeri eksik", flag)
			}
			value = args[i]
		}
		*target = value
	}
	return out, nil
}

// antigravityServers reads the bridge's configuration file (mcpserver.HTTPConfig).
func antigravityServers(path string) ([]agyacp.MCPServer, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cliexec: bridge config: %w", err)
	}
	var config struct {
		Servers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if json.Unmarshal(data, &config) != nil {
		return nil, errors.New("cliexec: bridge config is not valid")
	}
	// The permission rules allow one server name; another would be refused.
	server, ok := config.Servers[agyacp.ServerName]
	if !ok || server.URL == "" || len(config.Servers) != 1 {
		return nil, errors.New("cliexec: bridge config must hold the Amadeus server alone")
	}
	out := agyacp.MCPServer{Type: "http", Name: agyacp.ServerName, URL: server.URL, Headers: []agyacp.Header{}}
	for name, value := range server.Headers {
		out.Headers = append(out.Headers, agyacp.Header{Name: name, Value: value})
	}
	return []agyacp.MCPServer{out}, nil
}

// antigravitySystemPrompt is the agent's identity plus what agy cannot see by
// itself: its session runs in an empty folder, so that the project's own agy
// settings (hooks, MCP servers) are never loaded, and it works on the project
// through Amadeus's tools.
func antigravitySystemPrompt(agent *agents.Agent, workDir string, bridged bool) string {
	var parts []string
	if agent != nil {
		if identity := agents.RuntimeContext(*agent); identity != "" {
			parts = append(parts, identity)
		}
	}
	if bridged {
		note := "Bu oturumda kendi komut, dosya yazma, web ve tarayıcı araçların kapalıdır; bu bilinçli bir durumdur. Bütün işleri `" + agyacp.ServerName + "` MCP sunucusunun araçlarıyla yap (Read, Write, Edit, Bash, Grep, Glob ve diğerleri). Bu araçların kullanıcı onayını beklemesi normaldir, hata değildir."
		if workDir != "" {
			note += "\nÇalışma klasörü: " + workDir + "\nOturumun kendi klasörü boştur, onu kullanma. Çalışma klasöründe AGENTS.md ya da CLAUDE.md varsa işe başlamadan önce Read ile oku ve uy."
		}
		parts = append(parts, note)
	}
	return strings.Join(parts, "\n\n")
}

// antigravityPrompt keeps a message that starts with "/" from running as one
// of agy's own slash commands.
func antigravityPrompt(prompt string) string {
	if strings.HasPrefix(strings.TrimSpace(prompt), "/") {
		return "Kullanıcının mesajı:\n" + prompt
	}
	return prompt
}

// antigravityContent builds the message: the images first, then the text.
// Text files are already inside the prompt (httpapi).
func antigravityContent(prompt string, attachments []router.StreamAttachment) ([]map[string]any, error) {
	var content []map[string]any
	var total int64
	for _, a := range attachments {
		switch a.Kind {
		case "text":
			continue
		case "image":
		default:
			return nil, fmt.Errorf("cliexec: Antigravity sohbetine bu dosya türü eklenemez: %s", a.Name)
		}
		info, err := os.Stat(a.Path)
		if err != nil {
			return nil, fmt.Errorf("cliexec: stat attachment %s: %w", a.Name, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("cliexec: invalid image attachment %s", a.Name)
		}
		if total += info.Size(); info.Size() > maxAntigravityImageBytes || total > maxAntigravityTotalImageBytes {
			return nil, fmt.Errorf("%w: Antigravity görsel sınırı dosya başına %d MiB, toplam %d MiB", router.ErrStreamAttachmentTooLarge, maxAntigravityImageBytes>>20, maxAntigravityTotalImageBytes>>20)
		}
		data, err := os.ReadFile(a.Path)
		if err != nil {
			return nil, fmt.Errorf("cliexec: read attachment %s: %w", a.Name, err)
		}
		content = append(content, map[string]any{"type": "image", "mimeType": a.MIME, "data": base64.StdEncoding.EncodeToString(data)})
	}
	return append(content, map[string]any{"type": "text", "text": antigravityPrompt(prompt)}), nil
}

// runAntigravity runs one turn. ctx carries the caller's time limit and cancel
// ends it.
func (e *Executor) runAntigravity(ctx context.Context, cancel context.CancelFunc, account accounts.Account, prompt string, args []string, workDir, cliSessionID string, agent *agents.Agent, attachments []router.StreamAttachment, onStart func() error, onEvent func(router.StreamEvent)) (router.Result, error) {
	fail := func(err error) (router.Result, error) {
		return router.Result{}, fmt.Errorf("cliexec: %s (account %s): %w", account.Command, account.ID, err)
	}
	opts, err := parseAntigravityArgs(args)
	if err != nil {
		return router.Result{}, err
	}
	servers, err := antigravityServers(opts.mcpConfig)
	if err != nil {
		return router.Result{}, err
	}
	content, err := antigravityContent(prompt, attachments)
	if err != nil {
		return router.Result{}, err
	}
	env, err := e.accountEnv(account)
	if err != nil {
		return fail(err)
	}
	dir, err := accounts.ResolveConfigDir(e.ConfigBaseDir, account)
	if err != nil {
		return fail(err)
	}
	if err := agyacp.Prepare(dir.Path); err != nil {
		return fail(err)
	}
	parent, err := gwtemp.Dir()
	if err != nil {
		return fail(err)
	}
	cwd, err := os.MkdirTemp(parent, "amadeus-antigravity-*")
	if err != nil {
		return fail(err)
	}
	defer os.RemoveAll(cwd)
	if onStart != nil {
		if err := onStart(); err != nil {
			return router.Result{}, err
		}
	}

	// The process outlives a cancelled turn by a moment, so agy can note that
	// the turn was stopped; procCancel kills its whole group.
	procCtx, procCancel := context.WithCancel(context.WithoutCancel(ctx))
	defer procCancel()
	cmd := exec.CommandContext(procCtx, account.Command, agyacp.Args(dir.Path)...)
	cmd.Env = callerenv.Append(ctx, env)
	cmd.Dir = cwd
	isolateProcessGroup(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fail(err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fail(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if e.Usage != nil {
		defer e.Usage.BeginTurn(account)()
	}
	if err := cmd.Start(); err != nil {
		return router.Result{}, fmt.Errorf("cliexec: start %s (account %s): %w", account.Command, account.ID, err)
	}
	release := e.Processes.Track(ctx, cmd.Process.Pid, cancel)
	defer release()
	// A server that stopped reading leaves a write waiting where a cancel
	// cannot reach it (a picture is larger than the pipe). Whatever the turn
	// is doing, its process is gone and its stdin closed after the grace.
	stopWatch := context.AfterFunc(ctx, func() {
		select {
		case <-procCtx.Done():
		case <-time.After(antigravityExitGrace):
			procCancel()
			_ = stdin.Close()
		}
	})
	defer stopWatch()

	turn := &antigravityTurn{onEvent: onEvent, workDir: workDir, calls: map[string]*antigravityCall{}}
	conn := agyacp.NewConn(stdin, activityReader{ctx: ctx, reader: stdout}, turn.update)
	runErr := turn.run(ctx, conn, cwd, antigravitySystemPrompt(agent, workDir, len(servers) > 0), servers, cliSessionID, opts, content)
	if ctx.Err() != nil && turn.sessionID != "" {
		// Best effort, on a server that may be gone.
		_ = conn.Notify("session/cancel", map[string]string{"sessionId": turn.sessionID})
	}
	_ = stdin.Close()
	kill := time.AfterFunc(antigravityExitGrace, procCancel)
	select {
	case <-conn.Done():
	case <-time.After(2 * antigravityExitGrace): // a descendant kept the pipe
	}
	_ = cmd.Wait() // the turn's outcome is the protocol's, not the exit code
	kill.Stop()

	result := turn.result()
	result.Stderr = stderr.String()
	if ctx.Err() != nil {
		return result, fmt.Errorf("cliexec: %s (account %s): %w", account.Command, account.ID, turnbudget.Error(ctx))
	}
	switch {
	case errors.Is(runErr, agyacp.ErrClosed):
		// The process ended by itself: like any CLI that failed, the router
		// reports it with its (masked) stderr.
		result.ExitCode = 1
	case runErr != nil:
		turn.fail(&result, runErr.Error())
	}
	return result, nil
}

// antigravityTurn turns one turn's protocol messages into stream events. The
// connection calls update from its own goroutine, never while run is between a
// request's answer and the next request with updates still to come from it.
type antigravityTurn struct {
	onEvent func(router.StreamEvent)
	workDir string

	mu        sync.Mutex
	sessionID string
	started   bool // the message was sent: updates before it are not the turn's
	ended     bool
	held      string // a message that looks like agy's own failure report
	text      strings.Builder
	calls     map[string]*antigravityCall
	usage     struct{ used, size int }
	in, out   int
	failure   string
}

type antigravityCall struct {
	tool  string
	input json.RawMessage
	sent  bool
	done  bool
}

func (t *antigravityTurn) run(ctx context.Context, conn *agyacp.Conn, cwd, systemPrompt string, servers []agyacp.MCPServer, cliSessionID string, opts antigravityArgs, content []map[string]any) error {
	if err := conn.Initialize(ctx); err != nil {
		return err
	}
	params := agyacp.SessionParams(cwd, systemPrompt, servers)
	method := "session/new"
	if cliSessionID != "" {
		method = "session/resume"
		params["sessionId"] = cliSessionID
	}
	var session agyacp.Session
	if err := conn.Call(ctx, method, params, &session); err != nil {
		return err
	}
	if session.SessionID == "" {
		session.SessionID = cliSessionID
	}
	if session.SessionID == "" {
		return errors.New("Antigravity oturum kimliği vermedi")
	}
	t.mu.Lock()
	t.sessionID = session.SessionID
	t.mu.Unlock()
	// The CLI's own default mode approves edits and commands by itself on a
	// personal account; the deny rules hold in every mode, this is the second
	// lock.
	if err := conn.Call(ctx, "session/set_mode", map[string]string{"sessionId": session.SessionID, "modeId": "default"}, nil); err != nil {
		return fmt.Errorf("Antigravity izin modu ayarlanamadı: %w", err)
	}
	for _, option := range []struct{ id, value string }{{"model", opts.model}, {"thought_level", opts.effort}} {
		if option.value == "" {
			continue
		}
		if err := conn.Call(ctx, "session/set_config_option", map[string]string{"sessionId": session.SessionID, "configId": option.id, "value": option.value}, nil); err != nil {
			return fmt.Errorf("Antigravity %q seçimini kabul etmedi: %w", option.value, err)
		}
	}
	t.mu.Lock()
	t.started = true
	t.emit(router.StreamEvent{Type: "session", CLISessionID: session.SessionID})
	t.mu.Unlock()

	var answer struct {
		StopReason string `json:"stopReason"`
		Usage      *struct {
			InputTokens  int `json:"inputTokens"`
			OutputTokens int `json:"outputTokens"`
		} `json:"usage"`
	}
	if err := conn.Call(ctx, "session/prompt", map[string]any{"sessionId": session.SessionID, "prompt": content}, &answer); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ended = true
	if answer.Usage != nil {
		t.in, t.out = answer.Usage.InputTokens, answer.Usage.OutputTokens
	}
	if t.held != "" {
		message := strings.TrimSpace(strings.TrimPrefix(t.held, antigravityFailurePrefix))
		t.held = ""
		return errors.New(message)
	}
	switch answer.StopReason {
	case "", "end_turn":
	case "refusal":
		return errors.New("Antigravity bu isteği yanıtlamayı reddetti")
	case "max_tokens", "max_turn_requests":
		t.emit(router.StreamEvent{Type: "notice", Message: "Antigravity yanıtı uzunluk sınırına takıldı; devam etmesini isteyebilirsin."})
	default:
		return fmt.Errorf("Antigravity turu bitirmeden durdu (%s)", answer.StopReason)
	}
	for id, call := range t.calls {
		if call.sent && !call.done {
			call.done = true
			t.emit(router.StreamEvent{Type: "tool_result", CallID: id, Tool: call.tool})
		}
	}
	done := router.StreamEvent{Type: "done", CLISessionID: session.SessionID, InputTokens: t.in, OutputTokens: t.out}
	if t.usage.used > 0 && t.usage.size > 0 {
		done.ContextTokens, done.ContextWindow = t.usage.used, t.usage.size
	}
	t.emit(done)
	return nil
}

func (t *antigravityTurn) emit(e router.StreamEvent) {
	if t.onEvent != nil {
		t.onEvent(e)
	}
}

type antigravityUpdate struct {
	Kind    string          `json:"sessionUpdate"`
	Content json.RawMessage `json:"content"`

	ToolCallID string          `json:"toolCallId"`
	Title      string          `json:"title"`
	ToolKind   string          `json:"kind"`
	Status     string          `json:"status"`
	RawInput   json.RawMessage `json:"rawInput"`
	RawOutput  json.RawMessage `json:"rawOutput"`

	Used int `json:"used"`
	Size int `json:"size"`
}

func (t *antigravityTurn) update(sessionID string, raw json.RawMessage) {
	var u antigravityUpdate
	if json.Unmarshal(raw, &u) != nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.started || t.ended || sessionID != t.sessionID {
		return
	}
	switch u.Kind {
	case "agent_message_chunk":
		text := antigravityText(u.Content)
		if text == "" {
			return
		}
		if t.held == "" && strings.HasPrefix(text, antigravityFailurePrefix) {
			t.held = text
			return
		}
		t.releaseHeld()
		t.sendText(text)
	case "agent_thought_chunk":
		if text := antigravityText(u.Content); text != "" {
			t.releaseHeld()
			t.emit(router.StreamEvent{Type: "thinking", Delta: text})
		}
	case "tool_call", "tool_call_update":
		t.releaseHeld()
		t.toolCall(u)
	case "usage_update":
		t.usage.used, t.usage.size = u.Used, u.Size
	}
}

// releaseHeld gives out a held message that turned out to be the model's: agy's
// failure report is the last thing of its turn.
func (t *antigravityTurn) releaseHeld() {
	if t.held != "" {
		text := t.held
		t.held = ""
		t.sendText(text)
	}
}

func (t *antigravityTurn) sendText(text string) {
	t.text.WriteString(text)
	t.emit(router.StreamEvent{Type: "text", Delta: text})
}

func (t *antigravityTurn) toolCall(u antigravityUpdate) {
	if u.ToolCallID == "" {
		return
	}
	call := t.calls[u.ToolCallID]
	if call == nil {
		call = &antigravityCall{}
		t.calls[u.ToolCallID] = call
	}
	if call.done {
		return
	}
	ended := u.Status == "completed" || u.Status == "failed"
	if !call.sent {
		tool, input := antigravityTool(u.Title, u.ToolKind, u.RawInput)
		if tool != "" {
			call.tool = tool
		}
		if len(input) > 0 {
			call.input = input
		}
		// The arguments may come after the call was announced: it is shown
		// once they are there, or once it runs or ends without any.
		if len(call.input) == 0 && !ended && u.Status != "in_progress" {
			return
		}
		if call.tool == "" {
			call.tool = "tool"
		}
		call.sent = true
		t.emit(router.StreamEvent{Type: "tool_use", CallID: u.ToolCallID, Tool: call.tool, Input: call.input})
	}
	if !ended {
		return
	}
	call.done = true
	t.emit(router.StreamEvent{Type: "tool_result", CallID: u.ToolCallID, Tool: call.tool, Output: antigravityOutput(u), IsError: u.Status == "failed"})
}

// antigravityTool names a call the way the other brands' bridges do
// (mcp__<server>__<tool>), so the app shows the same row. A tool loaded on
// demand is called through call_mcp_tool, which holds the real name and
// arguments; one loaded up front is named in the title.
func antigravityTool(title, kind string, rawInput json.RawMessage) (string, json.RawMessage) {
	input := rawInput
	if string(input) == "null" || string(input) == "{}" {
		input = nil
	}
	var proxy struct {
		ServerName string          `json:"ServerName"`
		ToolName   string          `json:"ToolName"`
		Arguments  json.RawMessage `json:"Arguments"`
	}
	if json.Unmarshal(input, &proxy) == nil && proxy.ServerName != "" && proxy.ToolName != "" {
		arguments := proxy.Arguments
		var encoded string
		if json.Unmarshal(arguments, &encoded) == nil && json.Valid([]byte(encoded)) {
			arguments = json.RawMessage(encoded)
		}
		return "mcp__" + proxy.ServerName + "__" + proxy.ToolName, arguments
	}
	if index := strings.Index(title, agyacp.ServerName); index >= 0 {
		rest := strings.TrimLeft(title[index+len(agyacp.ServerName):], "/_.:-> ")
		end := strings.IndexFunc(rest, func(r rune) bool {
			return r != '_' && r != '-' && (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z')
		})
		if end >= 0 {
			rest = rest[:end]
		}
		if rest != "" {
			return "mcp__" + agyacp.ServerName + "__" + rest, input
		}
	}
	if title == "" {
		title = kind
	}
	return title, input
}

// antigravityText reads one content block, or a list of them.
func antigravityText(raw json.RawMessage) string {
	type block struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Content *struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	var one block
	if json.Unmarshal(raw, &one) == nil {
		if one.Type == "text" {
			return one.Text
		}
		return ""
	}
	var many []block
	if json.Unmarshal(raw, &many) != nil {
		return ""
	}
	var parts []string
	for _, b := range many {
		if b.Type == "content" && b.Content != nil && b.Content.Type == "text" {
			parts = append(parts, b.Content.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func antigravityOutput(u antigravityUpdate) string {
	if text := antigravityText(u.Content); text != "" {
		return text
	}
	var text string
	if json.Unmarshal(u.RawOutput, &text) == nil {
		return text
	}
	if len(u.RawOutput) > 0 && string(u.RawOutput) != "null" {
		return string(u.RawOutput)
	}
	return ""
}

// fail records the turn's failure as the CLI's own report, which the router's
// limit detector reads, and sends the one terminal error. The exit code stays
// 0: a nonzero one would make the router send a second, generic error.
func (t *antigravityTurn) fail(result *router.Result, message string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	result.CLIErrorText, result.TerminalCLIError, result.ReportedFailure = message, message, message
	result.Stdout += message
	t.emit(router.StreamEvent{Type: "error", Terminal: true, Message: message})
}

func (t *antigravityTurn) result() router.Result {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ended = true
	return router.Result{Stdout: t.text.String(), StructuredErrors: true, InputTokens: t.in, OutputTokens: t.out}
}
