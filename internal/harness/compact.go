package harness

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"amadeus/internal/router"
)

// Context compaction in the native loop (H2.7a).
//
// Nothing shrank a native conversation before this: once it outgrew the
// model's window the provider refused every request, and because the stored
// conversation stayed the same size every later turn of that session failed
// the same way. The loop now measures how full the window is before each
// request and, past a threshold, makes room in one go:
//
//  1. Prune: old tool results become a one-line placeholder (no model call).
//  2. Summarize: the session's own model summarizes the older part of the
//     conversation; the summary replaces it, the recent tail stays verbatim.
//
// It stops at the first stage that reaches the target. Compaction is the one
// deliberate exception to ProviderRequest's prompt-prefix rule: it rewrites
// the conversation once, at the threshold, down to well below it, so the
// prefix only grows at the end again for a long stretch afterwards. Tools and
// System never change.
//
// Every limit is one of the constants below. They are shares of the usable
// window: the model's context window minus the room kept for its answer.
const (
	// compactTriggerPercent: compaction starts when the context estimate
	// passes this share of the usable window. 80 % leaves room for one more
	// turn's tool results (estimated pessimistically) before the hard limit,
	// and the summary request itself still fits.
	compactTriggerPercent = 80
	// compactTargetPercent: compaction aims below this share. Halving the
	// usage means the prefix cache is broken once per half-window of new
	// conversation, not on every turn.
	compactTargetPercent = 50
	// compactKeepToolPercent: the most recent tool results, up to this share
	// of the usable window, stay verbatim when older ones are pruned. The
	// model is usually still working with what it just read.
	compactKeepToolPercent = 20
	// compactKeepToolMinTokens is a floor under that share, so a small window
	// still keeps the last result or two.
	compactKeepToolMinTokens = 2_000
	// compactTailPercent bounds the verbatim tail kept after a summary. The
	// rest of the target is left for the system prompt, tools and summary.
	compactTailPercent = 20
	// compactManualTailPercent bounds the verbatim tail of a manual
	// compaction (Loop.Compact) by the conversation's own size as well: with
	// a large known window the window's share alone holds a short or
	// medium conversation whole, so the cut falls on its first message and
	// the summary replaces almost nothing (H3.6c). Automatic compaction runs
	// only near the window's limit and keeps the window's share alone.
	compactManualTailPercent = 20
	// compactDefaultOutputReserve is the room kept for the answer when the
	// Loop has no MaxTokens: the Anthropic adapter's default (16 000), never
	// more than a quarter of the window.
	compactDefaultOutputReserve = 16_000
	// compactSummaryMaxTokens caps the summary request's answer.
	compactSummaryMaxTokens = 8_000
	// compactShortToolResultBytes: tool results this short are never pruned;
	// the placeholder would be about as long.
	compactShortToolResultBytes = 400
	// compactTrimMinBytes is the least an unseen tool result is cut down to
	// by the last resort (trimUnseenResults): below this the model would be
	// shown too little to decide how to ask again.
	compactTrimMinBytes = 2_000
	// compactTrimLastBytes is the floor of the second, harsher pass, taken
	// only when the first still does not fit (many results in a small
	// window): little more than the first lines of each result, but the run
	// goes on and the session does not end up holding a conversation no
	// request can carry.
	compactTrimLastBytes = 256
	// compactTrimSlackBytes: a result this close to its share is left as it
	// is. It covers the note a trim inserts, so trimming an already trimmed
	// result to the same goal changes nothing.
	compactTrimSlackBytes = 512
)

// Compaction triggers, the vocabulary router.StreamEvent.CompactTrigger
// already uses for the CLI engines.
const (
	CompactTriggerAuto   = "auto"
	CompactTriggerManual = "manual"
)

// StopContextFull is RunResult.StopReason when the loop stopped because
// compaction could not make room (see contextFullError).
const StopContextFull = "context_full"

// ErrContextFull is matched (errors.Is) by every "compaction could not make
// room" stop.
var ErrContextFull = errors.New("bağlam penceresi dolu")

// contextFullError is the stop error; reason says which guard fired.
type contextFullError struct{ reason string }

func (e *contextFullError) Error() string {
	return "bağlam penceresi dolu ve sıkıştırma yer açamadı: " + e.reason +
		" - konuşmayı kısaltın ya da yeni bir konuşma başlatın"
}

func (e *contextFullError) Is(target error) bool { return target == ErrContextFull }

// Marker texts. The prefixes are how a later compaction recognizes its own
// work, so they must stay stable.
const (
	prunedToolResultPrefix = "[Amadeus: eski araç sonucu budandı"
	// trimmedToolResultMark opens the note left in the middle of a tool
	// result the last resort cut down (trimUnseenResults).
	trimmedToolResultMark = "[Amadeus: bu araç sonucu bağlam penceresine sığmadığı için kırpıldı"
	compactSummaryHeader  = "[Amadeus bağlam özeti]"
)

// compactSummaryInstruction is the one user message appended to the
// conversation for the summary request.
const compactSummaryInstruction = `Bağlam penceresi doluyor; bu konuşma bundan sonra yalnız senin yazacağın özetle ve en son birkaç mesajla sürecek. Hiçbir araç çağırma, yalnız özeti düz metin olarak yaz. Özet şunları içersin:
1. Kullanıcının istekleri ve verdiği talimatlar, mümkün olduğunca kendi sözleriyle.
2. Verilen kararlar ve gerekçeleri.
3. Yapılanlar: atılan adımlar ve sonuçları.
4. Okunan ve değiştirilen dosyalar, tam yollarıyla; önemli ayrıntılar (fonksiyon adları, hata mesajları, komutlar).
5. Açık kalan işler ve çözülmemiş hatalar.
6. Bir sonraki adım: tam olarak nerede kalındı.`

// CompactHooks connect compaction to things the loop does not own. The engine
// wires them; a bare Loop runs without them.
type CompactHooks struct {
	// Compacted is called after a compaction rewrote the conversation of
	// sessionID (whichever stage). The engine forgets the session's file read
	// record: the model may no longer remember what it read, so Edit and
	// Write must ask for a fresh Read.
	Compacted func(sessionID string)
	// SaveTranscript stores the conversation as it was before a summary and
	// returns a path the session's own tools can Read; "" when nothing was
	// stored. Without it no transcript is kept and the summary names none.
	SaveTranscript func(sessionID string, text []byte) (string, error)
}

// WithCompactHooks wires CompactHooks.
func WithCompactHooks(h CompactHooks) Option { return func(l *Loop) { l.hooks = h } }

// compactPlan is the token budgets of one compaction.
type compactPlan struct {
	usable, threshold, target, keepTool, tail int
	// skillKeep is the separate budget of loaded skill bodies pruning keeps
	// (protectedSkillResults, H2.9c).
	skillKeep int
}

// plan derives the budgets. With a known window they are shares of the
// usable window. With an unknown one (only the reactive path compacts then),
// or on the reactive path when the provider refused a request the estimate
// thought would fit, they are shares of the size just measured or estimated:
// the target is then relative ("half of what did not fit").
func (l *Loop) plan(window, before int, reactive bool) compactPlan {
	usable := 0
	if window > 0 {
		reserve := l.maxTokens
		if reserve <= 0 {
			reserve = compactDefaultOutputReserve
		}
		if reserve > window/4 {
			reserve = window / 4
		}
		usable = window - reserve
	}
	if usable <= 0 || (reactive && before > 0 && before < usable) {
		usable = before
	}
	p := compactPlan{
		usable:    usable,
		threshold: usable * compactTriggerPercent / 100,
		target:    usable * compactTargetPercent / 100,
		keepTool:  max(usable*compactKeepToolPercent/100, compactKeepToolMinTokens),
		tail:      usable * compactTailPercent / 100,
	}
	p.keepTool = min(p.keepTool, p.target)
	p.skillKeep = min(compactSkillKeepMaxTokens, p.keepTool)
	return p
}

// compactOutcome is what compactMessages produced.
type compactOutcome struct {
	messages []Message
	// stage is "prune" or "summary", "" when nothing changed.
	stage string
	// fits reports the result is at or below the plan's threshold.
	fits bool
	// before/after are estimates; preTokens is a real count or 0.
	before, after int
	preTokens     int
	threshold     int
	summaryErr    error
	// summaryNoGain: a summary came back but the conversation with it was
	// not smaller, so it was not used.
	summaryNoGain bool
	// trimmed: the last resort cut down tool results the model has not seen
	// yet (trimUnseenResults).
	trimmed bool
	// summaryModel names the summarizer when it wrote the summary in use
	// (WithSummarizer); "" when the session's own model did, or none was
	// written.
	summaryModel string
	// fallback says why a configured summarizer did not write it; "" when it
	// did, or when none is configured.
	fallback string
}

// maybeCompact runs before every model request. Below the threshold, or with
// an unknown window, it returns messages untouched: the request is then
// exactly what it was before H2.7a.
func (l *Loop) maybeCompact(ctx context.Context, req RunRequest, cs *contextState, system string, schemas []ToolSchema,
	messages []Message, usage *RunResult, onEvent func(router.StreamEvent)) ([]Message, error) {
	if cs.window <= 0 {
		return messages, nil
	}
	est := cs.estimate(system, schemas, messages)
	if est <= l.plan(cs.window, est, false).threshold {
		return messages, nil
	}
	if cs.justCompacted {
		return messages, &contextFullError{reason: "iki sıkıştırma arasında başarılı bir model isteği olmadı"}
	}
	return l.runCompaction(ctx, req, cs, system, schemas, messages, CompactTriggerAuto, false, usage, onEvent)
}

// runCompaction compacts and applies the outcome: events, hooks, measurement
// reset, and the stop when no room was made. On cancellation the conversation
// comes back as it was before compaction started.
func (l *Loop) runCompaction(ctx context.Context, req RunRequest, cs *contextState, system string, schemas []ToolSchema,
	messages []Message, trigger string, reactive bool, usage *RunResult, onEvent func(router.StreamEvent)) ([]Message, error) {
	onEvent(router.StreamEvent{Type: "compacting", CompactTrigger: trigger})
	out, err := l.compactMessages(ctx, req, cs, system, schemas, messages, trigger, reactive, usage)
	if err != nil {
		return messages, err
	}
	if out.stage != "" {
		// The prefix changes here anyway: the memory block is read from
		// disk again and pinned to the compacted conversation (H4.1a).
		out.messages = l.repinMemory(out.messages)
		l.afterCompaction(req.SessionID, cs, out, trigger, onEvent)
	}
	if !out.fits {
		reason := fmt.Sprintf("sıkıştırmadan sonra da eşiğin üstünde (tahmini %d token, eşik %d)", out.after, out.threshold)
		if out.stage == "" || out.stage == "prune" || out.trimmed {
			switch {
			case out.trimmed:
				reason = fmt.Sprintf("modelin henüz görmediği araç sonuçları kırpıldıktan sonra da bağlam penceresine sığmıyor (tahmini %d token, eşik %d)", out.after, out.threshold)
			case out.summaryNoGain:
				reason = "özet konuşmayı küçültmedi; yer kaplayan, sıkıştırılamayan kısım (sistem prompt'u, araçlar ya da son mesaj)"
			default:
				reason = "eski araç sonuçlarını budamak yetmedi ve özet alınamadı"
				if out.summaryErr != nil {
					reason += " (" + out.summaryErr.Error() + ")"
				}
			}
		}
		return out.messages, &contextFullError{reason: reason}
	}
	return out.messages, nil
}

// afterCompaction reports a compaction that changed the conversation.
//
// PreTokens follows router.StreamEvent's "never estimated" rule: it is set
// only from a real count - the last response's counters when they cover the
// whole conversation, else the summary request's measured input (the whole
// conversation plus the short instruction). PostTokens is never known at this
// point (no request has seen the new conversation yet) and stays empty; the
// next done event's ContextTokens is the real after-size.
func (l *Loop) afterCompaction(sessionID string, cs *contextState, out compactOutcome, trigger string, onEvent func(router.StreamEvent)) {
	cs.reset()
	if l.hooks.Compacted != nil {
		l.hooks.Compacted(sessionID)
	}
	log.Printf("harness: bağlam sıkıştırıldı (%s, aşama %s): tahmini %d → %d token", trigger, out.stage, out.before, out.after)
	onEvent(router.StreamEvent{Type: "compact", CompactTrigger: trigger, PreTokens: out.preTokens,
		CompactModel: out.summaryModel, CompactFallback: out.fallback})
}

// compactMessages runs the stages and returns the smallest valid conversation
// it reached. The only error is the context's: then nothing is applied.
func (l *Loop) compactMessages(ctx context.Context, req RunRequest, cs *contextState, system string, schemas []ToolSchema,
	messages []Message, trigger string, reactive bool, usage *RunResult) (compactOutcome, error) {
	// Every size compared inside a compaction is the same byte estimate, so
	// "smaller" means smaller: a measured size before against an estimated
	// size after would compare a tokenizer's count with a pessimistic guess
	// (and Ollama's prompt_eval_count leaves out the cached prompt, so its
	// "measurement" can be far below the real size). With a known window the
	// budgets come from it; without one (reactive, manual) they are shares of
	// this estimate.
	prefix, mc := estimatePrefix(system, schemas), cs.media
	before := prefix + estimateRequestMessages(messages, mc)
	p := l.plan(cs.window, before, reactive)
	manual := trigger == CompactTriggerManual
	out := compactOutcome{
		messages: messages, before: before, after: before,
		preTokens: cs.measuredWhole(messages), threshold: p.threshold,
	}

	// Stage 1: prune old tool results.
	pruned, prunedAny := pruneToolResults(messages, p.keepTool, p.skillKeep, mc)
	if prunedAny {
		out.messages, out.stage, out.after = pruned, "prune", prefix+estimateRequestMessages(pruned, mc)
		if out.after <= p.target && !manual {
			out.fits = true
			return out, nil
		}
	}

	// Stage 2: summarize the head, keep the tail.
	cut := tailStart(pruned, compactTailBudget(p, pruned, manual, mc), mc)
	if cut > 0 {
		// The first attempt sends the conversation exactly as the previous
		// request did, plus the instruction: a prefix-cache hit. The reactive
		// path already knows that does not fit and starts from the pruned
		// form; the last resort prunes every tool result.
		all, allDiffers := pruneToolResults(messages, 0, 0, mc)
		allDiffers = allDiffers && !sameContents(all, pruned)
		var attempts [][]Message
		if !reactive {
			attempts = append(attempts, messages)
		}
		if prunedAny {
			attempts = append(attempts, pruned)
		}
		if allDiffers {
			attempts = append(attempts, all)
		}
		// One transcript per compaction, however many summaries were asked
		// for: saved when the first one comes back.
		transcript, saved := "", false
		// The goal and task blocks (WithCompactNote, H7.1a, H2.9f), read once
		// per compaction, after the summary.
		note := ""
		for _, read := range l.compactNotes {
			if n := strings.TrimSpace(read(ctx)); n != "" {
				note += "\n\n" + n
			}
		}
		// build is the conversation with a summary in place of the head, and
		// its estimate. side says the summarizer wrote it, not the session's
		// own model.
		build := func(text string, side bool) ([]Message, int) {
			if !saved {
				transcript, saved = l.saveTranscript(req.SessionID, messages), true
			}
			next := make([]Message, 0, 1+len(pruned)-cut)
			skills := summarizedSkills(pruned[:cut], pruned[cut:])
			searched := summarizedSearchedTools(pruned[:cut], pruned[cut:])
			todos, _ := summarizedTodos(pruned, cut)
			if !l.todoWriteOffered() {
				// A list from before the Task tools took TodoWrite's place
				// (H2.9f): no block that says to send it with TodoWrite.
				todos = todoList{}
			}
			next = append(next, Message{Role: RoleUser, Content: l.summaryBlockWith(text, transcript, skills, searched, todos, side) + note, TurnID: req.TurnID, Summary: true})
			next = append(next, pruned[cut:]...)
			return next, prefix + estimateRequestMessages(next, mc)
		}
		// apply puts the session's own summary in place of the head when that
		// makes the conversation smaller, and reports whether it did.
		apply := func(text string) bool {
			if next, after := build(text, false); after < out.after {
				out.messages, out.stage, out.after = next, "summary", after
				return true
			}
			return false
		}
		// applyAside is apply for the summarizer's summary (summarizeAside),
		// with one more bar outside a manual compaction: the result must be
		// at or below p.threshold, the line out.fits is drawn on below and a
		// turn stops with context_full over (runCompaction). A summary that
		// gets only part of the way is refused, the conversation is left as
		// it was, and the session's model is asked: its summary may be
		// shorter, and when it is not either, everything after runs exactly
		// as it does without a summarizer. A manual compaction keeps any
		// smaller result and never stops a turn, so smaller is its only bar.
		// It returns why the summary was refused, "" when it is in use.
		applyAside := func(text string) string {
			next, after := build(text, true)
			switch {
			case after >= out.after:
				return fallbackNoGain
			case !manual && after > p.threshold:
				return fallbackNotEnough
			}
			out.messages, out.stage, out.after = next, "summary", after
			return ""
		}
		done := false
		if l.summarizer != nil {
			// Its own order: the session's prefix cache means nothing to
			// another model, and the session's window refusing the whole
			// conversation (reactive) says nothing about its window.
			side := [][]Message{messages}
			if prunedAny {
				side = append(side, pruned)
			}
			if allDiffers {
				side = append(side, all)
			}
			var err error
			if done, err = l.summarizeAside(ctx, req, system, schemas, side, &out, applyAside); err != nil {
				return compactOutcome{messages: messages, before: before, after: before}, err
			}
		}
		for i, src := range attempts {
			if done {
				break
			}
			text, res, err := l.summarize(ctx, req, system, schemas, src, usage)
			if ctx.Err() != nil {
				return compactOutcome{messages: messages, before: before, after: before}, ctx.Err()
			}
			if err != nil {
				out.summaryErr = err
				if IsContextOverflow(err) {
					continue
				}
				break
			}
			out.summaryErr = nil
			if out.preTokens == 0 && i == 0 && !reactive {
				out.preTokens = res.InputTokens + res.CacheReadInputTokens + res.CacheCreationInputTokens
			}
			if !apply(text) {
				out.summaryNoGain = true
			}
			break
		}
	}
	// Last resort: what still does not fit is the newest turn's tool
	// results, which pruning never touches because the model has not been
	// shown them yet. Cut them down in the middle rather than stop: the model
	// then sees the start and end of each and is told to ask more narrowly.
	// A manual compaction never does this - nothing forces it to make room.
	if !manual {
		for _, floor := range []int{compactTrimMinBytes, compactTrimLastBytes} {
			if out.after <= p.threshold {
				break
			}
			trimmed, ok := trimUnseenResults(out.messages, prefix, p.target, floor, mc)
			if !ok {
				continue
			}
			if after := prefix + estimateRequestMessages(trimmed, mc); after < out.after {
				out.messages, out.after, out.trimmed = trimmed, after, true
				if out.stage == "" {
					out.stage = "trim"
				}
			}
		}
	}
	if out.stage == "" {
		out.after = before
	}
	out.fits = out.stage != "" && out.after <= p.threshold
	return out, nil
}

// compactTailBudget is the token budget of the verbatim tail a summary keeps:
// the plan's share of the window, and for a manual compaction no more than a
// share of the conversation itself (compactManualTailPercent).
func compactTailBudget(p compactPlan, messages []Message, manual bool, mc mediaCost) int {
	if !manual {
		return p.tail
	}
	return min(p.tail, estimateRequestMessages(messages, mc)*compactManualTailPercent/100)
}

// summarize asks the session's model for a summary of src. Its text and
// thinking never reach the user (the events go nowhere); its tokens and cost
// are added to usage; transient failures are retried by complete like any
// request; the request log records it with TurnSeq 0, which no loop turn has.
// Tool calls in the answer are ignored, never run; an empty answer fails.
func (l *Loop) summarize(ctx context.Context, req RunRequest, system string, schemas []ToolSchema, src []Message, usage *RunResult) (string, ProviderResult, error) {
	return l.summarizeWith(ctx, l.mainTarget(req.AccountID), req, system, schemas, src, usage)
}

// errEmptySummary: the model answered the summary request with no text.
var errEmptySummary = errors.New("model boş özet döndürdü")

// summarizeWith is summarize against target t. The summarizer's request
// (t.side) adds nothing to usage: its tokens go to its own receipt line.
func (l *Loop) summarizeWith(ctx context.Context, t requestTarget, req RunRequest, system string, schemas []ToolSchema, src []Message, usage *RunResult) (string, ProviderResult, error) {
	// The summary never sees image bytes: each image is one text line
	// ("[görsel: <ad> <g>x<y>]", H2.9a-2).
	// Memory updates are text the model was sent; marks are not (H4.1a).
	plain := withMemoryNotes(textOnlyMedia(src))
	msgs := make([]Message, len(plain), len(plain)+1)
	copy(msgs, plain)
	msgs = append(msgs, Message{Role: RoleUser, Content: summaryInstruction(src)})
	start := time.Now()
	reqCtx := withCompactionRequest(ctx)
	if t.side {
		reqCtx = withSummarizerRequest(reqCtx)
	}
	res, retries, err := l.completeVia(reqCtx, t, req, 0, ProviderRequest{
		System:    system,
		Messages:  msgs,
		Tools:     schemas,
		Model:     t.model,
		MaxTokens: compactSummaryMaxTokens,
	}, func(router.StreamEvent) {})
	if t.side {
		l.writeSummarizerReceipt(req, t, res, err, time.Since(start))
	} else {
		usage.ProviderRetries += retries
	}
	if err != nil {
		return "", ProviderResult{}, err
	}
	if !t.side {
		addUsage(usage, res)
	}
	text := strings.TrimSpace(res.Content)
	if text == "" {
		return "", res, errEmptySummary
	}
	return text, res, nil
}

// summaryInstruction is the user message the summary request ends with.
func summaryInstruction(src []Message) string {
	instruction := compactSummaryInstruction
	if len(loadedSkillNames(src)) > 0 {
		instruction += compactSummarySkillNote
	}
	return instruction
}

// summarizeAside asks the summarizer (WithSummarizer) for the summary, trying
// the forms of the conversation in order and skipping any that would not fit
// its window. It reports whether its summary is now in use (apply); when not,
// out.fallback says why and the session's model takes over. The only error
// is the context's.
func (l *Loop) summarizeAside(ctx context.Context, req RunRequest, system string, schemas []ToolSchema, attempts [][]Message,
	out *compactOutcome, apply func(text string) string) (bool, error) {
	s := l.summarizer
	window := s.contextWindow()
	if window <= 0 {
		out.fallback = fallbackWindowUnknown
		s.logFallback(out.fallback, nil)
		return false, nil
	}
	reason, reasonErr := fallbackDoesNotFit, error(nil)
	for _, src := range attempts {
		estimate := summaryRequestEstimate(system, schemas, src)
		if estimate+compactSummaryMaxTokens > window {
			continue
		}
		text, res, err := l.summarizeWith(ctx, l.summarizerTarget(), req, system, schemas, src, nil)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if err != nil {
			reason, reasonErr = fallbackFailed(err), err
			if IsContextOverflow(err) {
				reason = fallbackDoesNotFit
				continue
			}
			break
		}
		if res.StopReason == StopMaxTokens {
			// Cut at the output cap: the end of the summary - where the
			// conversation stands now - is missing.
			reason, reasonErr = fallbackCutOff, nil
			break
		}
		if len(res.ToolCalls) > 0 {
			// A summary request answered with a tool call: whatever text
			// came with it is not taken for the summary.
			reason, reasonErr = fallbackToolCall, nil
			break
		}
		if reported, cut := truncatedInput(res, estimate); cut {
			reason, reasonErr = fallbackTruncated(reported, estimate), nil
			break
		}
		if reason = apply(text); reason == "" {
			out.summaryModel = s.Model
			return true, nil
		}
		reasonErr = nil
		break
	}
	out.fallback = reason
	s.logFallback(reason, reasonErr)
	return false, nil
}

// compactionRequestKey marks the context of a compaction's summary request.
type compactionRequestKey struct{}

// withCompactionRequest marks ctx as the summary request's (summarize). The
// mark travels with the request, not in it: ProviderRequest is what the
// request log stores field for field, and this is not request content.
func withCompactionRequest(ctx context.Context) context.Context {
	return context.WithValue(ctx, compactionRequestKey{}, true)
}

// IsCompactionRequest reports whether ctx is that of a compaction's summary
// request, manual or automatic (H3.6d). An adapter configured with settings
// that are the conversation's, not the summary's (a chosen reasoning effort),
// leaves them out of this one request.
func IsCompactionRequest(ctx context.Context) bool {
	on, _ := ctx.Value(compactionRequestKey{}).(bool)
	return on
}

// summaryBlock is the user message that stands where the summarized part of
// the conversation was.
//
// skills are the skills loaded in the summarized part (summarizedSkills):
// named on one line, never their bodies - the model reloads one with the
// Skill tool if it still needs it (H2.9c).
//
// todos is the TodoWrite list of the summarized part (summarizedTodos): its
// open items follow, completed ones as a count; nothing when none is open
// (H2.9e).
func (l *Loop) summaryBlock(summary, transcript string, skills []string, todos todoList) string {
	return l.summaryBlockBy(summary, transcript, skills, todos, false)
}

// summaryBlockBy is summaryBlock with side: the summarizer (WithSummarizer)
// wrote the summary. When the session's own model did, the block reads exactly
// as it did before summarizers existed. The summarizer's model name is never
// in it: that is free text from the settings, and this is a message the
// session's model reads as the user's.
func (l *Loop) summaryBlockBy(summary, transcript string, skills []string, todos todoList, side bool) string {
	return l.summaryBlockWith(summary, transcript, skills, nil, todos, side)
}

// summaryBlockWith is summaryBlockBy with searched, the deferred tools whose
// schemas a ToolSearch result in the summarized part handed over
// (summarizedSearchedTools, H2.9d): named on one line after the skills,
// never their schemas. None: the block reads as before.
func (l *Loop) summaryBlockWith(summary, transcript string, skills, searched []string, todos todoList, side bool) string {
	var b strings.Builder
	b.WriteString(compactSummaryHeader)
	b.WriteString(" Bu konuşmanın önceki kısmı bağlam penceresine sığmadığı için Amadeus tarafından özetlendi. ")
	if !side {
		b.WriteString("Özeti asistan kendisi yazdı; özetten sonraki mesajlar olduğu gibi duruyor.\n")
	} else {
		b.WriteString("Özeti ayrı bir özet modeli yazdı; özetten sonraki mesajlar olduğu gibi duruyor.\n")
	}
	if transcript != "" {
		b.WriteString("Önceki konuşmanın tam dökümü: " + transcript + " (ayrıntı gerekirse Read veya Grep ile bak).\n")
	}
	if l.hooks.Compacted != nil {
		b.WriteString("Dosya okuma kaydı sıfırlandı: var olan bir dosyayı değiştirmeden önce yeniden oku.\n")
	}
	b.WriteString(skillReminderLine(skills))
	b.WriteString(searchedToolsReminderLine(searched))
	b.WriteString(todoBlock(todos))
	b.WriteString("\n<özet>\n")
	b.WriteString(summary)
	b.WriteString("\n</özet>")
	return b.String()
}

// saveTranscript stores the pre-compaction conversation through the hook.
// A failure costs the transcript line, never the compaction.
func (l *Loop) saveTranscript(sessionID string, messages []Message) string {
	if l.hooks.SaveTranscript == nil {
		return ""
	}
	path, err := l.hooks.SaveTranscript(sessionID, renderTranscript(messages))
	if err != nil {
		log.Printf("harness: sıkıştırma dökümü yazılamadı: %v", err)
		return ""
	}
	return path
}

// renderTranscript renders a conversation as plain text a model can page
// through with Read and search with Grep.
func renderTranscript(messages []Message) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# Amadeus: sıkıştırma öncesi konuşma dökümü (%d mesaj)\n", len(messages))
	for i, m := range messages {
		switch m.Role {
		case RoleUser:
			fmt.Fprintf(&b, "\n## [%d] kullanıcı\n", i+1)
		case RoleAssistant:
			fmt.Fprintf(&b, "\n## [%d] asistan\n", i+1)
		case RoleTool:
			status := ""
			if m.IsError {
				status = ", hata"
			}
			fmt.Fprintf(&b, "\n## [%d] araç sonucu: %s (%s%s)\n", i+1, m.ToolName, m.ToolCallID, status)
		default:
			fmt.Fprintf(&b, "\n## [%d] %s\n", i+1, m.Role)
		}
		if m.Content != "" {
			b.WriteString(m.Content)
			b.WriteByte('\n')
		}
		for _, r := range m.Media {
			b.WriteString(mediaTextLine(r))
			b.WriteByte('\n')
		}
		for _, c := range m.ToolCalls {
			fmt.Fprintf(&b, "→ araç çağrısı %s (%s): %s\n", c.Name, c.ID, string(c.Input))
		}
	}
	return []byte(b.String())
}

// unseenStart is the index of the first message after the last assistant
// message: everything from there on (the newest turn's tool results, a new
// user message) has not been shown to the model yet. len(messages) when the
// conversation ends with the assistant.
func unseenStart(messages []Message) int {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == RoleAssistant {
			return i + 1
		}
	}
	return 0
}

// pruneToolResults returns a copy of messages in which tool results older than
// the newest keep tokens' worth are replaced by a placeholder, and whether
// anything changed. messages itself is never modified. Results that are
// short, or already a placeholder, are left alone, so pruning twice changes
// nothing the second time. The message, its ToolCallID, ToolName and IsError,
// and the assistant's ToolCalls all stay: every provider pairs calls with
// results.
//
// Results the model has not seen yet (unseenStart) are never pruned, however
// large and whatever keep is: compaction runs right before the request that
// would show them, so a placeholder there - "call the tool again" - makes the
// model repeat the very call whose result was just thrown away, turn after
// turn. They still count against keep, so older results go sooner.
//
// Loaded skill bodies (H2.9c): each skill's newest load stays, within
// skillKeep tokens of its own (protectedSkillResults), outside keep. Every
// other skill body is pruned like any result, into a placeholder naming the
// skill to reload.
//
// The newest ToolSearch result (H2.9d) stays too, in what is left of
// skillKeep after the skill bodies (protectedToolSearchResult).
//
// The current TodoWrite list's result (H2.9e) is never pruned and not counted
// against keep: at most one, a line long, and without it the model would be
// told to call TodoWrite again for a list it already sent.
func pruneToolResults(messages []Message, keep, skillKeep int, mc mediaCost) ([]Message, bool) {
	out := append([]Message(nil), messages...)
	unseen := unseenStart(out)
	protected, skillUsed := protectedSkillResultsUsed(out, skillKeep, mc)
	// The newest ToolSearch result's schemas (H2.9d), in what the skill
	// bodies left of their budget.
	if i := protectedToolSearchResult(out, skillKeep-skillUsed, mc); i >= 0 {
		protected[i] = true
	}
	if todo := currentTodos(out); todo.result >= 0 {
		protected[todo.result] = true
	}
	for _, i := range latestTaskBoards(out) {
		protected[i] = true
	}
	used, keeping, changed := 0, true, false
	for i := len(out) - 1; i >= 0; i-- {
		m := out[i]
		if m.Role != RoleTool || protected[i] {
			continue
		}
		tok := estimateMessage(m, mc)
		if i >= unseen {
			used += tok
			continue
		}
		if keeping && used+tok <= keep {
			used += tok
			continue
		}
		keeping = false
		// An image result's text is a short summary, yet its images are
		// what it costs: it is pruned whatever its length, and its image
		// references go with it.
		if (len(m.Content) <= compactShortToolResultBytes && len(m.Media) == 0) || strings.HasPrefix(m.Content, prunedToolResultPrefix) {
			continue
		}
		if name, ok := loadedSkill(m); ok {
			out[i].Content = prunedSkillPlaceholder(name)
		} else {
			out[i].Content = prunedPlaceholder(m)
		}
		out[i].Media = nil
		changed = true
	}
	return out, changed
}

// trimUnseenResults cuts the middle out of the tool results the model has not
// seen yet (unseenStart) so that the whole request estimates at goal tokens or
// less, and reports whether anything changed. Only results longer than floor
// bytes are cut. The room left after everything else is shared equally
// between them; one that is already within its share is left alone, and none
// is cut below floor - when that does not fit, the caller tries a lower floor
// and then stops the run. messages itself is never modified.
func trimUnseenResults(messages []Message, prefix, goal, floor int, mc mediaCost) ([]Message, bool) {
	var long []int
	longTokens := 0
	for i := unseenStart(messages); i < len(messages); i++ {
		if m := messages[i]; m.Role == RoleTool && len(m.Content) > floor {
			long = append(long, i)
			longTokens += estimateTokens(len(m.Content))
		}
	}
	if len(long) == 0 {
		return messages, false
	}
	room := goal - (prefix + estimateRequestMessages(messages, mc) - longTokens)
	share := max(room, 0) / len(long) * estimateBytesPerToken
	share = max(share, floor)
	out := append([]Message(nil), messages...)
	changed := false
	for _, i := range long {
		if len(out[i].Content) <= share+compactTrimSlackBytes {
			continue
		}
		if trimmed, ok := trimMiddle(out[i].Content, share); ok {
			out[i].Content = trimmed
			changed = true
		}
	}
	return out, changed
}

// trimMiddle keeps about limit bytes of s - two thirds from its start, one
// third from its end, on rune boundaries - with a note in between saying what
// was removed. False when s is not worth cutting.
//
// The note does not tell the model to run the tool again: the result may be
// a command with side effects. When the removed part held the spill marker of
// a long command output ("tam çıktı: <path>", which output.go puts between
// head and tail - exactly where this cuts), that line is kept after the note:
// the file still has everything.
func trimMiddle(s string, limit int) (string, bool) {
	if limit <= 0 || limit >= len(s) {
		return s, false
	}
	head, tail := limit*2/3, limit/3
	for head > 0 && !utf8.RuneStart(s[head]) {
		head--
	}
	from := len(s) - tail
	for from < len(s) && !utf8.RuneStart(s[from]) {
		from++
	}
	if from <= head {
		return s, false
	}
	note := fmt.Sprintf("\n%s — özgün %d bayt, ortadan %d bayt çıkarıldı; eksik kısım gerekiyorsa daha dar bir aralık ya da desenle oku, yan etkili bir komutu bunun için yeniden çalıştırma]\n",
		trimmedToolResultMark, len(s), from-head)
	if line := spillMarkerLine(s[head:from]); line != "" {
		note += line + "\n"
	}
	if head+len(note)+len(s)-from >= len(s) {
		return s, false
	}
	return s[:head] + note + s[from:], true
}

// spillMarkerLine returns the line of s that names a spill file, "" if none.
func spillMarkerLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, "tam çıktı: ") {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// sameContents reports whether two prunings of one conversation are equal
// (pruning changes only Content and drops Media).
func sameContents(a, b []Message) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Content != b[i].Content || len(a[i].Media) != len(b[i].Media) {
			return false
		}
	}
	return true
}

// prunedPlaceholder is the one line that replaces a pruned tool result. When
// the result named a spill file (the "tam çıktı: <path>" marker of a long
// Bash output), that line is kept: the file still holds the full output.
func prunedPlaceholder(m Message) string {
	name := m.ToolName
	if name == "" {
		name = "araç"
	}
	s := fmt.Sprintf("%s — %s, %d bayt; içerik bağlamdan çıkarıldı, gerekirse aracı yeniden çağır]", prunedToolResultPrefix, name, len(m.Content))
	if line := spillMarkerLine(m.Content); line != "" {
		s += "\n" + line
	}
	return s
}

// tailStart returns where the verbatim tail begins: the earliest index whose
// suffix fits budget tokens, else the latest possible index; 0 when there is
// no place to cut. A tail never starts with a tool result - a cut there would
// separate results from the assistant message that asked for them - and the
// head is never empty. Nor does it start with a user message that joined a
// running turn right after tool results (Message.MidTurn, H2.8a): those
// results are the newest the model has not seen, and the cut would hand them
// to the summary instead of keeping them verbatim.
func tailStart(messages []Message, budget int, mc mediaCost) int {
	best, chosen, used := 0, 0, 0
	for i := len(messages) - 1; i >= 1; i-- {
		used += estimateMessage(messages[i], mc)
		if messages[i].Role == RoleTool {
			continue
		}
		if joinsUnseenResults(messages, i) {
			continue
		}
		if best == 0 {
			best = i
		}
		if used > budget {
			break
		}
		chosen = i
	}
	if chosen > 0 {
		return chosen
	}
	return best
}

// joinsUnseenResults reports whether messages[i] is a user message that
// joined a running turn (Message.MidTurn) behind tool results: going back
// over the mid-turn messages that arrived with it, the first other message is
// a tool result. Several steers taken at one boundary all count.
func joinsUnseenResults(messages []Message, i int) bool {
	if !messages[i].MidTurn {
		return false
	}
	j := i - 1
	for j >= 0 && messages[j].MidTurn && messages[j].Role == RoleUser {
		j--
	}
	return j >= 0 && messages[j].Role == RoleTool
}

// addUsage adds one response's counters to a run's totals.
func addUsage(result *RunResult, r ProviderResult) {
	result.InputTokens += r.InputTokens
	result.OutputTokens += r.OutputTokens
	result.CacheReadInputTokens += r.CacheReadInputTokens
	result.CacheCreationInputTokens += r.CacheCreationInputTokens
	if r.CostUSD != nil {
		total := *r.CostUSD
		if result.CostUSD != nil {
			total += *result.CostUSD
		}
		result.CostUSD = &total
	}
}

// CompactRequest asks for a compaction outside a turn.
type CompactRequest struct {
	SessionID string
	AgentID   string
	AccountID string
	Brand     string
	// Messages is the conversation to compact.
	Messages []Message
}

// CompactResult is what a manual compaction did.
type CompactResult struct {
	// Messages is the conversation to keep: compacted, or Messages unchanged
	// when Compacted is false.
	Messages  []Message
	Compacted bool
	// Stage is "prune" or "summary" when Compacted.
	Stage string
	// Note says, in one Turkish line, what happened.
	Note string
	// Usage of the summary request, if one was sent.
	InputTokens              int
	OutputTokens             int
	CacheReadInputTokens     int
	CacheCreationInputTokens int
	CostUSD                  *float64
	ProviderRetries          int
}

// Compact compacts a conversation without running a turn (trigger manual):
// no threshold is consulted, the summary stage runs whenever there is an
// older part to summarize, and the result is kept only when it is smaller.
// When nothing can be made smaller the conversation comes back unchanged with
// a Note saying so. Events: compacting, then compact when it compacted.
func (l *Loop) Compact(ctx context.Context, req CompactRequest, onEvent func(router.StreamEvent)) (CompactResult, error) {
	if onEvent == nil {
		onEvent = func(router.StreamEvent) {}
	}
	run := RunRequest{SessionID: req.SessionID, AgentID: req.AgentID, AccountID: req.AccountID, Brand: req.Brand}
	messages := append([]Message(nil), req.Messages...)
	var usage RunResult
	start := time.Now()
	var err error
	defer func() {
		// A summary request spends tokens like a turn; it gets the same
		// turn-level receipt. A prune-only compaction spent nothing and
		// leaves none.
		if usage.InputTokens+usage.OutputTokens+usage.CacheReadInputTokens+usage.CacheCreationInputTokens > 0 {
			usage.StopReason = StopEndTurn
			l.writeTurnReceipt(run, usage, err, time.Since(start))
		}
	}()

	result := CompactResult{Messages: messages}
	if len(messages) == 0 {
		result.Note = "sıkıştırılacak bir konuşma yok"
		return result, nil
	}
	// The summary request carries the session's own pinned block, as every
	// request of the session did; a conversation without a pin (saved
	// before pins existed, or pinned under another view) gets the block as
	// the disk has it now.
	block, ok := pinnedFor(messages, l.memoryView)
	if !ok && l.memory != nil {
		var err error
		if block, err = l.memory.BlockFor(l.memoryView); err != nil {
			log.Printf("harness: kalıcı bellek okunamadı: %v", err)
			block = ""
		}
	}
	cs := l.newContextState(req.SessionID, messages)
	system, schemas := l.systemPrompt(block), l.schemas(ctx, cs.window)
	onEvent(router.StreamEvent{Type: "compacting", CompactTrigger: CompactTriggerManual})
	var out compactOutcome
	out, err = l.compactMessages(ctx, run, cs, system, schemas, messages, CompactTriggerManual, false, &usage)
	result.InputTokens, result.OutputTokens = usage.InputTokens, usage.OutputTokens
	result.CacheReadInputTokens, result.CacheCreationInputTokens = usage.CacheReadInputTokens, usage.CacheCreationInputTokens
	result.CostUSD, result.ProviderRetries = usage.CostUSD, usage.ProviderRetries
	if err != nil {
		return result, err
	}
	if out.stage == "" {
		result.Note = "sıkıştırılacak bir şey yok"
		if out.summaryNoGain {
			result.Note = "sıkıştırılmadı: özet konuşmadan kısa değil"
		} else if out.summaryErr != nil {
			result.Note = "sıkıştırılamadı: özet alınamadı (" + out.summaryErr.Error() + ")"
		}
		result.Note += summarizerNote(out)
		return result, nil
	}
	l.afterCompaction(req.SessionID, cs, out, CompactTriggerManual, onEvent)
	result.Messages, result.Compacted, result.Stage = l.repinMemory(out.messages), true, out.stage
	result.Note = fmt.Sprintf("konuşma sıkıştırıldı (%s): %d → %d mesaj, tahmini %d → %d token",
		stageName(out.stage), len(messages), len(out.messages), out.before, out.after) + summarizerNote(out)
	return result, nil
}

// summarizerNote is what a Note adds about a configured summarizer: who
// wrote the summary, or why the session's model did. Nothing without one.
func summarizerNote(out compactOutcome) string {
	switch {
	case out.summaryModel != "":
		return "; özeti " + out.summaryModel + " yazdı"
	case out.fallback != "":
		return "; yan iş modeli kullanılmadı: " + out.fallback
	}
	return ""
}

func stageName(stage string) string {
	switch stage {
	case "summary":
		return "özet"
	case "trim":
		return "son araç sonuçları kırpıldı"
	}
	return "eski araç sonuçları budandı"
}
