package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/chatjournal"
	"amadeus/internal/harness"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/provider/ollama"
	"amadeus/internal/harness/provider/registry"
	"amadeus/internal/harness/tools"
	"amadeus/internal/memoryreview"
	"amadeus/internal/providerusage"
	"amadeus/internal/router"
	"amadeus/internal/sourcesummary"
)

// H4.2a: the gateway's side of the memory review (internal/memoryreview).
// The review itself, its scheduler, its files and its checks are that
// package's; this file is what only the gateway knows:
//
//   - the hooks on the main chat's turns (chained after the sub-agent wake's,
//     chat_subagent_wake.go): which turn counts as the person writing, and the
//     ids the review will need to find the chat again. They touch memory only;
//     nothing here waits on a disk or a model on the turn's path.
//   - the text: a native chat's conversation store, a bridge chat's journal,
//     only the turns that were counted as the person writing (a goal, wakeup,
//     resume, hook or room_update turn can never be a source), only plain
//     text, with what the gateway adds to a message taken off again.
//   - the model: a small one on the chat's own account, without tools:
//     RouteToolless with this call's limits on the context (Claude, Ollama),
//     one request of the native adapter for a Codex subscription (H4.2b).
//   - the three routes, owner only.
//
// Off with -memory-review=false or AMADEUS_MEMORY_REVIEW=0: nothing here is
// built, the routes answer 404, the capability is not offered, no hook is set.

// memoryReviewCapability is the capability /v1/meta lists.
const memoryReviewCapability = "memory.review"

// Journal reads for a bridge chat are bounded: the newest rows only.
const (
	memoryReviewJournalRows  = 3000
	memoryReviewJournalPage  = 500
	memoryReviewJournalBytes = 16 << 20
)

// WithMemoryReview carries the -memory-review switch: the review keeps its
// files in <harnessDir>/memory-review. An empty harnessDir is off.
func WithMemoryReview(harnessDir string) HandlerOption {
	return func(config *handlerConfig) { config.memoryReviewDir = memoryReviewDir(harnessDir) }
}

// chatMemoryReview is the built feature.
type chatMemoryReview struct {
	svc     *memoryreview.Service
	backend *memoryReviewBackend
}

// StopMemoryReview stops the review's timers and any review in flight and
// waits for them; the gateway calls it before the turns stop.
func StopMemoryReview(deps *HarnessDeps) {
	if deps != nil && deps.memoryReview != nil {
		deps.memoryReview.svc.Close()
	}
}

// memoryReviewBackend is memoryreview.Backend over the gateway.
type memoryReviewBackend struct {
	router   *router.Router
	accounts *accounts.Table
	harness  *HarnessDeps
	sessions *ChatStreamSessions
	journal  *ChatJournal
	usage    *providerusage.Service
	selector *sourcesummary.Selector
	now      func() time.Time
	// codexProvider replaces the native adapter (tests).
	codexProvider func(accounts.Account) (harness.Provider, error)
}

// newChatMemoryReview builds the feature, or nil when the gateway lacks what
// it stands on (a harness with a memory store, the chat sessions).
func newChatMemoryReview(dir string, r *router.Router, table *accounts.Table, harnessDeps *HarnessDeps, config handlerConfig) *chatMemoryReview {
	if dir == "" || harnessDeps == nil || harnessDeps.Engine == nil || harnessDeps.Engine.Memory == nil || config.chatSessions == nil || table == nil {
		return nil
	}
	backend := &memoryReviewBackend{router: r, accounts: table, harness: harnessDeps, sessions: config.chatSessions,
		journal: config.chatJournal, usage: config.providerUsage, selector: config.sourceSummarySelector, now: time.Now}
	svc := memoryreview.New(memoryreview.Config{Dir: dir, Backend: backend, Memory: harnessDeps.Engine.Memory, Logf: log.Printf})
	return &chatMemoryReview{svc: svc, backend: backend}
}

// MemoryReviewDirName is the review's directory inside the harness directory
// (the gateway closes it to the Bash cage, bash_sandbox_protect.go).
const MemoryReviewDirName = "memory-review"

// memoryReviewDir is the review's directory under the harness directory.
func memoryReviewDir(harnessDir string) string {
	if harnessDir == "" {
		return ""
	}
	return filepath.Join(harnessDir, MemoryReviewDirName)
}

func (m *chatMemoryReview) turnStarted(info chatTurnStartedInfo) {
	if info.ChatID != "" {
		m.svc.TurnStarted(info.ChatID)
	}
}

func (m *chatMemoryReview) turnFinished(o chatTurnOutcome) {
	if o.ChatID == "" {
		return
	}
	m.svc.TurnFinished(o.ChatID, m.counted(o))
}

// counted says whether a finished turn is a message the person wrote in a main
// chat the review may learn from, and with what ids. Memory only.
func (m *chatMemoryReview) counted(o chatTurnOutcome) *memoryreview.Counted {
	if o.ChatID == "" || o.Source != chatTurnFromClient || o.compact || o.deviceID != "" || !o.body.personMessage() || o.body.RoomUpdate {
		return nil
	}
	if !o.native && !o.bridge {
		return nil
	}
	// A turn in plan mode, one that failed, was stopped or hit a limit.
	if o.planAtStart || o.planAtEnd || o.Err != nil || o.endError != nil || o.UsageLimited() {
		return nil
	}
	job := memoryreview.Job{ChatID: o.ChatID, Kind: memoryreview.KindBridge, AgentID: o.body.AgentID, AccountID: o.servedAccount, Model: o.servedModel}
	if o.native {
		job.Kind = memoryreview.KindNative
		job.AgentID = o.memoryAgent
	}
	if job.AccountID == "" && o.hasRecord {
		job.AccountID = o.record.AccountID
	}
	if job.AccountID == "" {
		job.AccountID = o.body.AccountID
	}
	if job.AgentID == "" {
		job.AgentID = "brand:" + o.brand
		if o.body.AgentID != "" {
			job.AgentID = o.body.AgentID
		}
	}
	if o.body.ChatProjectID != nil {
		job.ProjectID = *o.body.ChatProjectID
	}
	if journalIDPattern.MatchString(o.body.ConversationID) {
		job.ConversationID = o.body.ConversationID
	}
	account, ok := m.backend.reviewAccount(job)
	if !ok {
		return nil
	}
	job.Brand = account.Brand
	if !m.backend.memoryWritable(job) {
		return nil
	}
	return &memoryreview.Counted{Job: job, TurnID: o.TurnID}
}

// reviewAccount is the job's account when the review may run on it: a Claude
// or Codex subscription, or for a native chat a local Ollama account. Accounts
// with an API key and remote providers do not count.
func (b *memoryReviewBackend) reviewAccount(job memoryreview.Job) (accounts.Account, bool) {
	if job.AccountID == "" {
		return accounts.Account{}, false
	}
	account, ok := b.accounts.Resolve(job.AccountID)
	if !ok || !account.Active {
		return accounts.Account{}, false
	}
	switch job.Kind {
	case memoryreview.KindBridge:
		ok = codexReviewAccount(account) || (account.Brand == "claude" && router.SupportsToollessAccount(account))
	case memoryreview.KindNative:
		ok = codexReviewAccount(account) || (account.Brand == "ollama" && account.Local && router.SupportsToollessAccount(account))
	default:
		ok = false
	}
	return account, ok
}

// codexReviewAccount: a Codex subscription at OpenAI's own address (H4.2b).
// An account pointed at another address is left alone: the text would go to a
// server the check cannot name.
func codexReviewAccount(a accounts.Account) bool {
	return a.Brand == "codex" && !a.Local && a.BaseURL == "" && a.EffectiveAuth() == accounts.AuthSubscriptionCLI && registry.DrivesNatively(a)
}

// memoryView is the memory the job's agent sees now, its record's policy
// applied.
func (b *memoryReviewBackend) memoryView(job memoryreview.Job) (memory.View, bool) {
	if b.harness == nil || b.harness.Engine == nil {
		return memory.View{}, false
	}
	eng := b.harness.Engine
	req := eng.ResolveMemoryPolicy(engine.Request{AgentID: job.AgentID, ChatProjectID: job.ProjectID})
	return eng.MemoryView(req), true
}

// memoryWritable: the agent's memory is neither read-only nor isolated.
func (b *memoryReviewBackend) memoryWritable(job memoryreview.Job) bool {
	_, ok := b.Writable(job)
	return ok
}

// Writable implements memoryreview.Backend.
func (b *memoryReviewBackend) Writable(job memoryreview.Job) (memory.View, bool) {
	view, ok := b.memoryView(job)
	return view, ok && !view.ReadOnly && !view.Isolated && len(view.Scopes()) > 0
}

// Resolve implements memoryreview.Backend.
func (b *memoryReviewBackend) Resolve(ctx context.Context, job memoryreview.Job) (memoryreview.Target, error) {
	account, ok := b.reviewAccount(job)
	if !ok {
		return memoryreview.Target{}, memoryreview.ErrSkip
	}
	view, ok := b.memoryView(job)
	if !ok || view.ReadOnly || view.Isolated || len(view.Scopes()) == 0 {
		return memoryreview.Target{}, memoryreview.ErrSkip
	}
	target := memoryreview.Target{View: view, AccountID: account.ID, Brand: account.Brand, Model: job.Model, Skills: b.skillNames()}
	local := account.Brand == "ollama"
	if !local {
		// The chat's own account: never another one. Cooling down or a window
		// past the line is a wait, not a failure.
		if b.router != nil {
			if _, cooling := b.router.AccountCooldown(account.ID); cooling {
				return memoryreview.Target{}, memoryreview.ErrLimit
			}
		}
		if b.usage != nil && usageLimited(b.usage.Snapshot(account, false), b.now()) {
			return memoryreview.Target{}, memoryreview.ErrLimit
		}
		small := b.selector.HaikuModel
		if account.Brand == "codex" {
			small = b.selector.CodexSmallModel
		}
		model, err := small(ctx, account)
		if err != nil {
			return memoryreview.Target{}, err
		}
		target.Model = model
	}
	if target.Model == "" {
		return memoryreview.Target{}, errors.New("no model")
	}
	if local {
		// The window the chat itself loads the model with, so the server
		// neither cuts the prompt nor reloads the model for this call.
		if target.ContextTokens, _ = b.harness.Engine.TaskModelWindow(ctx, account, target.Model, 0); target.ContextTokens <= 0 {
			target.ContextTokens = ollama.FallbackNumCtx
		}
	}
	return target, nil
}

// Suggest implements memoryreview.Backend: a notice in the chat, the way a
// sub-agent wake says something (chatSubagentWake.say). The Skills page shows
// the suggestion either way.
func (b *memoryReviewBackend) Suggest(job memoryreview.Job, task memoryreview.Task) {
	if b.harness == nil || b.harness.NotifyUserOff {
		return
	}
	n := tools.Notice{ID: "skill_" + task.ID, Title: "Bunu beceri yapalım mı?", At: b.now(),
		Message: tools.NoticeShownText("“"+task.Title+"” işini birkaç kez istedin. Özelleştir > Skills sayfasındaki öneriden beceri yapabilirsin.", tools.NoticeMessageMaxChars)}
	if b.harness.goals.notify(job.ChatID, userNoticeEvent(n)) > 0 {
		return
	}
	b.journal.appendNotice(job.ConversationID, n.ID, userNoticeEvent(n))
}

// skillNames is the names of the text skills in force.
func (b *memoryReviewBackend) skillNames() []string {
	if b.harness.Engine.Skills == nil {
		return nil
	}
	var out []string
	for _, s := range b.harness.Engine.Skills.List() {
		if s.Type == "prompt" && (s.Active == nil || *s.Active) {
			out = append(out, s.Name)
		}
	}
	return out
}

// usageLimited reports whether any window that has not reset is past the
// review's line. No window, no information: not limited.
func usageLimited(q providerusage.Quota, now time.Time) bool {
	for _, w := range q.Windows {
		if w.ResetsAt != nil && !w.ResetsAt.After(now) {
			continue
		}
		if w.PercentUsed > memoryreview.LimitPercent {
			return true
		}
	}
	return false
}

// Complete implements memoryreview.Backend: the tool-free call, pinned to the
// target's account (a request that names an account is never moved to
// another by the router), with this call's limits.
func (b *memoryReviewBackend) Complete(ctx context.Context, t memoryreview.Target, system, prompt string) (string, error) {
	if b.router == nil {
		return "", errors.New("no router")
	}
	if t.Brand == "codex" {
		return b.completeCodex(ctx, t, system, prompt)
	}
	ctx = router.WithToollessLimits(ctx, router.ToollessLimits{Timeout: memoryreview.ModelTimeout, MaxOutputTokens: memoryreview.ModelOutputTokens, ContextTokens: t.ContextTokens})
	resp, err := b.router.RouteToolless(ctx, router.Request{Brand: t.Brand, AccountID: t.AccountID, Model: t.Model, Prompt: prompt}, system)
	if errors.Is(err, router.ErrNoAvailableAccount) {
		return "", memoryreview.ErrLimit
	}
	if err != nil {
		return "", err
	}
	return resp.Output, nil
}

// completeCodex is Complete on a Codex subscription (H4.2b): one request of
// the native adapter with the token the Codex CLI keeps for this very account,
// no tools in it, nothing kept on either side (store: false, no CLI session).
func (b *memoryReviewBackend) completeCodex(ctx context.Context, t memoryreview.Target, system, prompt string) (string, error) {
	build := b.codexProvider
	if build == nil {
		build = func(a accounts.Account) (harness.Provider, error) {
			return b.harness.Engine.SideProviderFor(a, sourcesummary.CodexSmallEffort)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, memoryreview.ModelTimeout)
	defer cancel()
	throttled := false
	resp, err := b.router.RouteToollessWith(ctx, router.Request{Brand: t.Brand, AccountID: t.AccountID, Model: t.Model},
		func(ctx context.Context, account accounts.Account) (router.Result, error) {
			provider, err := build(account)
			if err != nil {
				return router.Result{}, err
			}
			res, err := provider.Complete(ctx, harness.ProviderRequest{Model: t.Model, System: system, MaxTokens: memoryreview.ReasoningOutputTokens,
				Messages: []harness.Message{{Role: harness.RoleUser, Content: prompt}}}, nil)
			out := router.Result{Stdout: res.Content, InputTokens: res.InputTokens + res.CacheReadInputTokens, OutputTokens: res.OutputTokens}
			var failure *harness.ProviderError
			if errors.As(err, &failure) && failure.Status == http.StatusTooManyRequests {
				if !failure.Transient {
					// The plan is used up: the account rests, as after a
					// chat turn that hits the limit.
					out.ExitCode, out.Stderr = 1, "rate limit"
					return out, nil
				}
				// A short throttle says nothing about the chats: only the
				// review waits.
				throttled = true
			}
			if err == nil && (len(res.ToolCalls) > 0 || res.StopReason == harness.StopMaxTokens) {
				err = errors.New("unusable answer")
			}
			return out, err
		})
	if throttled || errors.Is(err, router.ErrNoAvailableAccount) {
		return "", memoryreview.ErrLimit
	}
	if err != nil {
		return "", err
	}
	return resp.Output, nil
}

// Messages implements memoryreview.Backend.
func (b *memoryReviewBackend) Messages(ctx context.Context, job memoryreview.Job, turns map[string]bool) ([]memoryreview.Message, error) {
	switch job.Kind {
	case memoryreview.KindNative:
		if b.sessions == nil {
			return nil, memoryreview.ErrNoSource
		}
		store, err := b.sessions.nativeConversations()
		if err != nil {
			return nil, memoryreview.ErrNoSource
		}
		msgs, err := store.Load(job.ChatID)
		if err != nil {
			return nil, memoryreview.ErrNoSource
		}
		return nativeReviewMessages(msgs, turns), nil
	case memoryreview.KindBridge:
		return b.journalMessages(ctx, job, turns)
	}
	return nil, memoryreview.ErrNoSource
}

// nativeReviewMessages is a native conversation as plain text: the person's
// messages and the bot's words of the counted turns, nothing else. Tool calls
// and results, reasoning, summaries and every message of a turn that was not
// the person writing (no TurnID, or one the gateway did not count) are left.
func nativeReviewMessages(msgs []harness.Message, turns map[string]bool) []memoryreview.Message {
	var out []memoryreview.Message
	for _, m := range msgs {
		if m.TurnID == "" || !turns[m.TurnID] || m.Summary {
			continue
		}
		switch m.Role {
		case harness.RoleUser:
			if text := stripGatewayText(m.Content); text != "" {
				out = append(out, memoryreview.Message{Role: memoryreview.RoleUser, Text: text})
			}
		case harness.RoleAssistant:
			if text := strings.TrimSpace(m.Content); text != "" {
				out = append(out, memoryreview.Message{Role: memoryreview.RoleAssistant, Text: text})
			}
		}
	}
	return out
}

// What the gateway puts around the person's text in a native message
// (chatModelPrompt, applyTurnContext, withReadNotes, withPlanDirective,
// embedNativeTextAttachments): taken off again.
var gatewayTextSuffixes = []string{
	"\n\nEkli metin dosyaları:\n\n",
	"\n\nİsteme gömülmeyen ekler (Read ile okunur):",
	"\n\n[Plan modu - yalnız bu tur için]",
}

var gatewayTextBlocks = [][2]string{
	{"<bellek_guncellemesi", "</bellek_guncellemesi>"},
	{chatSkillBlockOpen, chatSkillBlockClose},
}

func stripGatewayText(content string) string {
	text := strings.TrimSpace(content)
	for changed := true; changed; {
		changed = false
		if rest, ok := strings.CutPrefix(text, chatProjectSourcesChangedNote); ok {
			text, changed = strings.TrimSpace(rest), true
		}
		for _, block := range gatewayTextBlocks {
			if strings.HasPrefix(text, block[0]) {
				if end := strings.Index(text, block[1]); end >= 0 {
					text, changed = strings.TrimSpace(text[end+len(block[1]):]), true
				}
			}
		}
	}
	cut := len(text)
	for _, marker := range gatewayTextSuffixes {
		if i := strings.Index(text, marker); i >= 0 && i < cut {
			cut = i
		}
	}
	return strings.TrimSpace(text[:cut])
}

// journalMessages reads a bridge chat's (Claude, Codex) text from its journal: only the tail
// (the newest memoryReviewJournalRows rows), only counted turns, user messages
// as typed and the bot's text items.
func (b *memoryReviewBackend) journalMessages(ctx context.Context, job memoryreview.Job, turns map[string]bool) ([]memoryreview.Message, error) {
	if b.journal == nil || b.journal.J == nil || !journalIDPattern.MatchString(job.ConversationID) {
		return nil, memoryreview.ErrNoSource
	}
	j := b.journal.J
	head, err := j.Read(ctx, job.ConversationID, 0, 0, 1, 1<<10)
	if err != nil || head.Reset != nil || head.LastSeq <= 0 {
		return nil, memoryreview.ErrNoSource
	}
	after := max(0, head.LastSeq-memoryReviewJournalRows)
	var (
		out     []memoryreview.Message
		byItem  = map[string]int{}
		total   int
		retried bool
	)
	for {
		page, err := j.Read(ctx, job.ConversationID, head.Epoch, after, memoryReviewJournalPage, 512<<10)
		if err != nil {
			return nil, memoryreview.ErrNoSource
		}
		if page.Reset != nil {
			if retried || page.Reset.Reason != chatjournal.ResetCursorCompacted {
				return nil, memoryreview.ErrNoSource
			}
			retried, after = true, page.Reset.FirstSeq
			continue
		}
		for _, row := range page.Rows {
			total += len(row.Data)
			if !turns[row.TurnID] {
				continue
			}
			switch row.Kind {
			case chatjournal.KindUserMessage:
				var data chatjournal.UserMessageData
				if json.Unmarshal(row.Data, &data) != nil || len(data.Input) > 0 || data.RoomDeliveredSeq > 0 {
					continue
				}
				if text := strings.TrimSpace(data.Text); text != "" {
					out = append(out, memoryreview.Message{Role: memoryreview.RoleUser, Text: text})
				}
			case chatjournal.KindItem:
				var data chatjournal.ItemData
				if json.Unmarshal(row.Data, &data) != nil || data.Type != chatjournal.TypeText {
					continue
				}
				text := strings.TrimSpace(data.Text)
				if i, seen := byItem[row.ItemID]; seen {
					out[i].Text = text
				} else if text != "" {
					byItem[row.ItemID] = len(out)
					out = append(out, memoryreview.Message{Role: memoryreview.RoleAssistant, Text: text})
				}
			}
		}
		if total > memoryReviewJournalBytes {
			return nil, memoryreview.ErrNoSource
		}
		if !page.More || page.NextSeq <= after {
			break
		}
		after = page.NextSeq
	}
	return out, nil
}

// requireOwner refuses a request that carries a paired device's id (403), as
// the sandbox setting does: a phone can neither read nor change this.
func requireOwner(w http.ResponseWriter, req *http.Request) bool {
	if values := req.Header.Values(deviceIDHeader); len(values) > 0 {
		if _, err := deviceOwner(req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid device id")
			return false
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "owner only", "code": "owner_only"})
		return false
	}
	return true
}

const memoryReviewReadError = "Bellek incelemesi okunamadı."

// handleMemoryReview serves GET and PUT /v1/harness/memory-review.
func handleMemoryReview(w http.ResponseWriter, req *http.Request, m *chatMemoryReview) {
	if !requireOwner(w, req) {
		return
	}
	switch req.Method {
	case http.MethodGet:
		writeMemoryReviewView(w, m)
	case http.MethodPut:
		dec := json.NewDecoder(io.LimitReader(req.Body, 1<<10))
		dec.DisallowUnknownFields()
		var body struct {
			Enabled *bool `json:"enabled"`
		}
		if err := dec.Decode(&body); err != nil || body.Enabled == nil {
			writeError(w, http.StatusBadRequest, `body must be {"enabled": true | false}`)
			return
		}
		if err := m.svc.SetEnabled(*body.Enabled); err != nil {
			writeError(w, http.StatusInternalServerError, "Ayar kaydedilemedi.")
			return
		}
		writeMemoryReviewView(w, m)
	default:
		w.Header().Set("Allow", "GET, PUT")
		writeError(w, http.StatusMethodNotAllowed, "only GET and PUT are supported")
	}
}

// handleMemoryReviewUndo serves POST /v1/harness/memory-review/changes/{id}/undo.
func handleMemoryReviewUndo(w http.ResponseWriter, req *http.Request, m *chatMemoryReview) {
	if !requireOwner(w, req) {
		return
	}
	if req.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	switch err := m.svc.Undo(req.PathValue("id")); {
	case err == nil:
		writeMemoryReviewView(w, m)
	case errors.Is(err, memoryreview.ErrNotFound):
		writeError(w, http.StatusNotFound, "Kayıt bulunamadı.")
	case errors.Is(err, memoryreview.ErrChanged), errors.Is(err, memoryreview.ErrFull):
		writeError(w, http.StatusConflict, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "Geri alınamadı.")
	}
}

// handleMemoryReviewSuggestion serves POST
// /v1/harness/memory-review/suggestions/{id}/{answer}: dismiss or done.
func handleMemoryReviewSuggestion(w http.ResponseWriter, req *http.Request, m *chatMemoryReview) {
	if !requireOwner(w, req) {
		return
	}
	if req.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	status := map[string]string{"dismiss": memoryreview.TaskDismissed, "done": memoryreview.TaskDone}[req.PathValue("answer")]
	switch err := m.svc.AnswerSuggestion(req.PathValue("id"), status); {
	case err == nil:
		writeMemoryReviewView(w, m)
	case errors.Is(err, memoryreview.ErrNotFound):
		writeError(w, http.StatusNotFound, "Öneri bulunamadı.")
	default:
		writeError(w, http.StatusInternalServerError, "Kaydedilemedi.")
	}
}

func writeMemoryReviewView(w http.ResponseWriter, m *chatMemoryReview) {
	view, err := m.svc.View()
	if err != nil {
		writeError(w, http.StatusInternalServerError, memoryReviewReadError)
		return
	}
	writeJSON(w, http.StatusOK, view)
}
