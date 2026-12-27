package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/chatjournal"
	"amadeus/internal/harness"
	"amadeus/internal/router"
)

// (5) L1: a native main chat with one account whose turn ends on a usage
// limit carries the usage limit contract; a payment or auth failure keeps its
// class but is not one.
func TestNativeUsageLimitSingleAccount(t *testing.T) {
	for name, tc := range map[string]struct {
		reply  func(http.ResponseWriter)
		class  string
		code   string
		source string
		within [2]time.Duration
	}{
		"retry-after": {retryAfterReply("3600"), harness.FailoverRateLimited, router.CodeUsageLimit, router.RetrySourceRetryAfter, [2]time.Duration{59 * time.Minute, 61 * time.Minute}},
		// Over the 2 h cooldown cap: the server's hint is still the time.
		"long retry-after": {retryAfterReply("10800"), harness.FailoverRateLimited, router.CodeUsageLimit, router.RetrySourceRetryAfter, [2]time.Duration{179 * time.Minute, 181 * time.Minute}},
		"quota":            {quotaReply(), harness.FailoverQuotaExhausted, router.CodeUsageLimit, router.RetrySourceEstimate, [2]time.Duration{29 * time.Minute, 31 * time.Minute}},
		"payment":          {llmStatus(http.StatusPaymentRequired, `{"error":"x"}`), harness.FailoverPaymentRequired, "", router.RetrySourceEstimate, [2]time.Duration{29 * time.Minute, 31 * time.Minute}},
		"unauthorized":     {llmStatus(http.StatusUnauthorized, `{"error":"x"}`), harness.FailoverAuth, "", router.RetrySourceEstimate, [2]time.Duration{29 * time.Minute, 31 * time.Minute}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFailoverFixture(t)
			setAccountsActive(t, f.nativeChatFixture, false, "fa-2")
			f.llm.queue(tc.reply)
			s := f.start(t, f.body(nil))
			events := append(s.expect(t, "session"), s.rest(t)...)
			if got := typesOf(events); got != "session,error" {
				t.Fatalf("events %s", got)
			}
			last := events[1].StreamEvent
			if !last.Terminal || last.ErrorClass != tc.class || last.Code != tc.code || last.Account != "fa-1" || last.RetrySource != tc.source {
				t.Fatalf("last error %+v", last)
			}
			if d := time.Until(last.RetryAt); d < tc.within[0] || d > tc.within[1] {
				t.Fatalf("retry_at in %v", d)
			}
			if tc.code == "" {
				if last.HasFallback != nil || last.Brand != "" {
					t.Fatalf("not a usage limit, still %+v", last)
				}
				return
			}
			if last.Brand != "openai-compat" || last.HasFallback == nil || *last.HasFallback {
				t.Fatalf("limit %+v", last)
			}
			// No provider text in the fields, and they are on the wire.
			raw, _ := json.Marshal(last)
			var fields map[string]any
			_ = json.Unmarshal(raw, &fields)
			for _, k := range []string{"code", "error_class", "retry_source", "account", "brand", "has_fallback"} {
				if _, ok := fields[k]; !ok {
					t.Fatalf("wire lacks %s: %s", k, raw)
				}
			}
		})
	}
}

// (5) A 429 without Retry-After leaves the loop only after its retries
// (real waits, so not driven end to end here): the failover marks the
// router's own cooldown, which is the estimate.
func TestNativeUsageLimitWithoutRetryAfter(t *testing.T) {
	f := newFailoverFixture(t)
	setAccountsActive(t, f.nativeChatFixture, false, "fa-2")
	a, ok := f.deps.Engine.Accounts.Resolve("fa-1")
	if !ok {
		t.Fatal("fa-1")
	}
	rule := nativeRuleFor(agents.Agent{Brand: "openai-compat", Model: "vendor/m"}, "", a, "fa-1")
	// fa-2 is off: no candidate is left, so no provider is ever made.
	fo := &nativeFailover{table: f.deps.Engine.Accounts, cooldowns: f.router, rule: rule, current: "fa-1",
		tried: map[string]bool{}, hinted: map[string]time.Time{}}
	if _, ok := fo.next(context.Background(), harness.AccountFailure{AccountID: "fa-1", Class: harness.FailoverRateLimited}); ok {
		t.Fatal("a fallback without a candidate")
	}
	at, source := fo.exhausted()
	until, cooling := f.router.AccountCooldown("fa-1")
	if !cooling || !at.Equal(until) || source != router.RetrySourceEstimate {
		t.Fatalf("exhausted %v %q, cooldown %v %v", at, source, until, cooling)
	}
	ev := router.StreamEvent{Type: "error", ErrorClass: harness.FailoverRateLimited, Account: "fa-1", RetryAt: at, RetrySource: source}
	nativeUsageLimit(&ev, "openai-compat")
	if ev.Code != router.CodeUsageLimit || ev.Brand != "openai-compat" || ev.HasFallback == nil || *ev.HasFallback || ev.RetrySource != router.RetrySourceEstimate {
		t.Fatalf("event %+v", ev)
	}
	// Unknown time: no source either.
	unknown := router.StreamEvent{Type: "error", ErrorClass: harness.FailoverQuotaExhausted, RetrySource: router.RetrySourceEstimate}
	nativeUsageLimit(&unknown, "openai-compat")
	if unknown.Code != router.CodeUsageLimit || unknown.RetrySource != "" {
		t.Fatalf("unknown %+v", unknown)
	}
	// Payment and auth are never usage limits.
	for _, class := range []string{harness.FailoverPaymentRequired, harness.FailoverAuth, ""} {
		ev := router.StreamEvent{Type: "error", ErrorClass: class}
		nativeUsageLimit(&ev, "openai-compat")
		if ev.Code != "" || ev.HasFallback != nil {
			t.Fatalf("%q marked %+v", class, ev)
		}
	}
}

// (6) The journal keeps a usage limit error's fields and its read side gives
// them back; an error without them (an older row) reads as before.
func TestJournalKeepsTheUsageLimit(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	deps := chatStreamDeps{journal: cj}
	turn := deps.beginJournal(chatStreamRequest{ConversationID: "c1", Prompt: "say"}, "turn-1")
	reset := time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)
	yes := true
	for _, ev := range []router.StreamEvent{
		{Type: "text", Delta: "yarım"},
		{Type: "error", Terminal: true, Message: "You've hit your session limit", Code: router.CodeUsageLimit, ErrorClass: "rate_limited",
			RetryAt: reset, RetrySource: router.RetrySourceProvider, LimitWindow: "five_hour", Brand: "claude", Account: "claude-1", HasFallback: &yes},
	} {
		turn.Event(ev)
	}
	turn.Finish(context.Background(), nil)
	turn2 := deps.beginJournal(chatStreamRequest{ConversationID: "c1", Prompt: "again"}, "turn-2")
	turn2.Event(router.StreamEvent{Type: "error", Terminal: true, Message: "boom"})
	turn2.Finish(context.Background(), nil)
	flushJournal(t, cj)
	h := testChatJournalHandler(t, testRouter(t, &fakeExecutor{}), cj)
	_, items := getItems(t, h, "")
	var limit, plain *chatjournal.ItemData
	for _, d := range lastItem(items.Rows) {
		if d.Type != chatjournal.TypeError {
			continue
		}
		d := d
		if d.Message == "boom" {
			plain = &d
		} else {
			limit = &d
		}
	}
	if limit == nil || plain == nil {
		t.Fatalf("items %+v", items.Rows)
	}
	if limit.Code != router.CodeUsageLimit || limit.ErrorClass != "rate_limited" || limit.RetryAt != "2026-11-30T01:00:00Z" ||
		limit.RetrySource != "provider" || limit.LimitWindow != "five_hour" || limit.Brand != "claude" || limit.Account != "claude-1" ||
		limit.HasFallback == nil || !*limit.HasFallback {
		t.Fatalf("limit %+v", *limit)
	}
	if plain.Code != "" || plain.RetryAt != "" || plain.HasFallback != nil || plain.ErrorClass != "" {
		t.Fatalf("plain %+v", *plain)
	}
	// An older row without the fields still decodes.
	var old chatjournal.ItemData
	if err := json.Unmarshal([]byte(`{"type":"error","status":"error","message":"rate limit hit mid-stream"}`), &old); err != nil || old.Message == "" {
		t.Fatalf("old row %v %+v", err, old)
	}
}
