package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

// H3.2c: account failover of a native main chat.

// fixedNativeAccount is an acquireNative chooser that always answers account.
func fixedNativeAccount(account accounts.Account) func(*chatMetadata) (accounts.Account, error) {
	return func(*chatMetadata) (accounts.Account, error) { return account, nil }
}

// nativeRecordOf is the chat's record as it is on disk.
func nativeRecordOf(t *testing.T, f *nativeChatFixture, cli string) chatMetadata {
	t.Helper()
	var meta chatMetadata
	if err := json.Unmarshal([]byte(recordFile(t, f, cli)), &meta); err != nil {
		t.Fatal(err)
	}
	return meta
}

func setAccountsActive(t *testing.T, f *nativeChatFixture, active bool, ids ...string) {
	t.Helper()
	for _, id := range ids {
		a, ok := f.deps.Engine.Accounts.Resolve(id)
		if !ok {
			t.Fatalf("no account %s", id)
		}
		a.Active = active
		if err := f.deps.Engine.Accounts.Update(id, a); err != nil {
			t.Fatal(err)
		}
	}
}

// failoverKey is account id's own key: the provider tells the accounts apart
// by it.
func failoverKey(id string) string { return "sk-" + id + "-0123456789abcdef" }

// failoverFixture is a native chat fixture whose agent "ares" (openai-compat,
// model vendor/m) is pinned to fa-1, with fa-2 compatible after it, every
// account with its own key; receipts and the request log are kept.
type failoverFixture struct {
	*nativeChatFixture
	receipts string
	log      *accountLog
}

type accountLog struct {
	mu       sync.Mutex
	accounts []string
}

func (l *accountLog) RecordRequest(_ context.Context, rec harness.RequestRecord) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if rec.TurnSeq > 0 {
		l.accounts = append(l.accounts, rec.AccountID)
	}
	return fmt.Sprint(len(l.accounts)), nil
}

func (l *accountLog) RecordResponse(context.Context, string, harness.ResponseRecord) error {
	return nil
}

func (l *accountLog) list() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.accounts, ",")
}

func newFailoverFixture(t *testing.T, extra ...string) *failoverFixture {
	t.Helper()
	f := newNativeChatFixture(t)
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "ares", Name: "Ares", Brand: "openai-compat", Engine: agents.EngineNative,
		AccountID: "fa-1", Model: "vendor/m"}); err != nil {
		t.Fatal(err)
	}
	for _, spec := range append([]string{"fa-1"}, append(extra, "fa-2")...) {
		f.addAccount(t, spec)
	}
	// The base fixture's accounts serve the same endpoint and model: they
	// would be candidates too.
	setAccountsActive(t, f, false, "oc-1", "oc-2")
	ff := &failoverFixture{nativeChatFixture: f, receipts: t.TempDir(), log: &accountLog{}}
	f.deps.Engine.Receipts = receipt.NewWriter(ff.receipts)
	f.deps.Engine.RequestLog = ff.log
	return ff
}

// addAccount adds an account by spec: "id" (the fake provider, same
// endpoint), "id@localhost" (the same server under another name: another
// endpoint), "id#deepseek" (another brand at the same server), "id=model"
// (its own model), "id!" (disabled).
func (f *nativeChatFixture) addAccount(t *testing.T, spec string) {
	t.Helper()
	id, brand, url, model, active := spec, "openai-compat", f.llmURL+"/v1", "", true
	switch {
	case strings.HasSuffix(spec, "!"):
		id, active = strings.TrimSuffix(spec, "!"), false
	case strings.Contains(spec, "@localhost"):
		id = strings.TrimSuffix(spec, "@localhost")
		url = strings.Replace(url, "127.0.0.1", "localhost", 1)
	case strings.Contains(spec, "#"):
		id, brand, _ = strings.Cut(spec, "#")
	case strings.Contains(spec, "="):
		id, model, _ = strings.Cut(spec, "=")
	}
	body, _ := json.Marshal(map[string]any{"id": id, "brand": brand, "auth": "api-key", "api_key": failoverKey(id),
		"active": active, "base_url": url, "model": model})
	if rec := f.do(t, http.MethodPost, "/v1/accounts", string(body)); rec.Code != http.StatusCreated {
		t.Fatalf("account %s: %d %s", id, rec.Code, rec.Body.String())
	}
}

func (f *failoverFixture) body(extra map[string]any) map[string]any {
	out := map[string]any{"agent_id": "ares"}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// served is the account each provider request went to, by its key.
func (f *nativeChatFixture) served(t *testing.T) []string {
	t.Helper()
	f.llm.mu.Lock()
	defer f.llm.mu.Unlock()
	var out []string
	for _, h := range f.llm.auth {
		key := strings.TrimPrefix(h, "Bearer ")
		id := strings.TrimSuffix(strings.TrimPrefix(key, "sk-"), "-0123456789abcdef")
		out = append(out, id)
	}
	return out
}

func quotaReply() func(http.ResponseWriter) {
	return llmStatus(http.StatusTooManyRequests, `{"error":{"code":"insufficient_quota","message":"HAM-GOVDE quota"}}`)
}

func typesOf(events []turnregistry.Event) string { return turnEventTypes(events) }

// (1) At a turn's start: a chat whose account is cooling down, disabled or
// gone goes on with a compatible one, which its record keeps; a chat whose
// account is fine stays on it, whichever account serves the agent today.
func TestNativeFailoverAtTurnStart(t *testing.T) {
	for _, tc := range []struct {
		name   string
		break_ func(t *testing.T, f *failoverFixture)
	}{
		{"cooling", func(t *testing.T, f *failoverFixture) { f.router.MarkAccountCooldown("fa-1", time.Hour) }},
		{"disabled", func(t *testing.T, f *failoverFixture) { setAccountsActive(t, f.nativeChatFixture, false, "fa-1") }},
		{"removed", func(t *testing.T, f *failoverFixture) {
			if err := f.deps.Engine.Accounts.Remove("fa-1"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFailoverFixture(t)
			f.llm.queue(sseText("bir"), sseText("iki"), sseText("üç"))
			s := f.start(t, f.body(nil))
			session := s.expect(t, "session", "text", "done")[0]
			s.rest(t)
			cli := session.CLISessionID
			if got := nativeRecordOf(t, f.nativeChatFixture, cli).AccountID; got != "fa-1" {
				t.Fatalf("first turn on %s", got)
			}
			tc.break_(t, f)
			s2 := f.start(t, f.body(map[string]any{"cli_session_id": cli, "prompt": "ikinci"}))
			events := s2.expect(t, "session", "text", "done")
			s2.rest(t)
			if events[2].Account != "fa-2" {
				t.Fatalf("done account %q", events[2].Account)
			}
			rec := nativeRecordOf(t, f.nativeChatFixture, cli)
			if rec.AccountID != "fa-2" || rec.HistoryUnsaved {
				t.Fatalf("record %+v", rec)
			}
			// The next turn stays on the new account, even once the old one is
			// back.
			if tc.name == "disabled" {
				setAccountsActive(t, f.nativeChatFixture, true, "fa-1")
			}
			s3 := f.start(t, f.body(map[string]any{"cli_session_id": cli, "prompt": "üçüncü"}))
			s3.expect(t, "session", "text", "done")
			s3.rest(t)
			if got := strings.Join(f.served(t), ","); got != "fa-1,fa-2,fa-2" {
				t.Fatalf("served %s", got)
			}
			// The conversation went on: the third request carries the first two
			// turns.
			if got := userTexts(f.llm.request(t, 2)); len(got) != 3 {
				t.Fatalf("third request users %q", got)
			}
		})
	}
}

// (2, 6) Inside a turn: a tool ran on fa-1, the next request hits a spent
// quota and goes to fa-2 with the same conversation; the tool ran once, the
// turn ends well, the switch is on the stream, the record is on fa-2, fa-1 is
// cooling, and each account's requests and receipts are its own.
func TestNativeFailoverInsideATurn(t *testing.T) {
	f := newFailoverFixture(t)
	if err := os.WriteFile(filepath.Join(f.workDir, "a.txt"), []byte("içerik"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.llm.queue(sseTools(llmCall{"call_r", "Read", `{"file_path":"a.txt"}`}), quotaReply(), sseText("bitti"))
	s := f.start(t, f.body(nil))
	events := s.expect(t, "session", "tool_use", "tool_result", "provider_retry", "account_switch", "text", "done")
	s.rest(t)
	sw, done := events[4], events[6]
	if sw.FromAccount != "fa-1" || sw.ToAccount != "fa-2" || sw.ErrorClass != harness.FailoverQuotaExhausted ||
		sw.Message != "Hesap değişti: fa-1 → fa-2 (kota doldu)" {
		t.Fatalf("switch %+v", sw.StreamEvent)
	}
	if done.Account != "fa-2" {
		t.Fatalf("done %+v", done.StreamEvent)
	}
	if got := strings.Join(f.served(t), ","); got != "fa-1,fa-1,fa-2" {
		t.Fatalf("served %s", got)
	}
	failed, resent := f.llm.request(t, 1), f.llm.request(t, 2)
	a, _ := json.Marshal(failed.Messages)
	b, _ := json.Marshal(resent.Messages)
	if string(a) != string(b) {
		t.Fatalf("the resend is not the failed request:\n%s\n%s", a, b)
	}
	assertValidHistory(t, resent)
	cli := events[0].CLISessionID
	rec := nativeRecordOf(t, f.nativeChatFixture, cli)
	if rec.AccountID != "fa-2" || rec.HistoryUnsaved {
		t.Fatalf("record %+v", rec)
	}
	saved := f.conversation(t, events[0].SessionID)
	results := 0
	for _, m := range saved {
		if m.Role == harness.RoleTool {
			results++
		}
	}
	if results != 1 || saved[len(saved)-1].Content != "bitti" {
		t.Fatalf("saved %+v", saved)
	}
	if until, ok := f.router.AccountCooldown("fa-1"); !ok || time.Until(until) < 29*time.Minute {
		t.Fatalf("fa-1 cooldown %v %v", until, ok)
	}
	if _, ok := f.router.AccountCooldown("fa-2"); ok {
		t.Fatal("fa-2 cooling")
	}
	// Attribution: the request log and the receipts.
	if got := f.log.list(); got != "fa-1,fa-1,fa-2" {
		t.Fatalf("request log %s", got)
	}
	var turns, tools []string
	for _, r := range readFailoverReceipts(t, f.receipts) {
		if r.Result == receipt.ResultToolCall {
			tools = append(tools, r.AccountID)
			continue
		}
		turns = append(turns, r.AccountID+":"+string(r.Result))
		if strings.Contains(r.ErrorMessage, nativeTestKey) || strings.Contains(r.ErrorMessage, failoverKey("fa-1")) {
			t.Fatalf("receipt carries a key: %+v", r)
		}
	}
	if got := strings.Join(turns, " "); got != "fa-1:rate_limited fa-2:success" {
		t.Fatalf("turn receipts %s", got)
	}
	if strings.Join(tools, ",") != "fa-1" {
		t.Fatalf("tool receipts %v", tools)
	}
	// The next turn is on fa-2.
	f.llm.queue(sseText("sonraki"))
	s2 := f.start(t, f.body(map[string]any{"cli_session_id": cli, "prompt": "devam"}))
	s2.expect(t, "session", "text", "done")
	s2.rest(t)
	if got := f.served(t); got[len(got)-1] != "fa-2" {
		t.Fatalf("next turn on %s", got[len(got)-1])
	}
}

func readFailoverReceipts(t *testing.T, dir string) []receipt.Receipt {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "receipts-*.jsonl"))
	var out []receipt.Receipt
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var r receipt.Receipt
			if err := json.Unmarshal([]byte(line), &r); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
	}
	return out
}

// (3) Each account failure the chat sees moves it; a refused request (400)
// does not. 5xx, network failures, a stop and a spent retry budget are the
// loop's (harness TestFailoverTriggers): resent there with real waits.
func TestNativeFailoverTriggers(t *testing.T) {
	for name, tc := range map[string]struct {
		reply func(http.ResponseWriter)
		moves bool
		class string
	}{
		"quota":            {quotaReply(), true, harness.FailoverQuotaExhausted},
		"payment":          {llmStatus(http.StatusPaymentRequired, `{"error":"x"}`), true, harness.FailoverPaymentRequired},
		"unauthorized":     {llmStatus(http.StatusUnauthorized, `{"error":"x"}`), true, harness.FailoverAuth},
		"forbidden":        {llmStatus(http.StatusForbidden, `{"error":"x"}`), true, harness.FailoverAuth},
		"long retry-after": {retryAfterReply("3600"), true, harness.FailoverRateLimited},
		"bad request":      {llmStatus(http.StatusBadRequest, `{"error":"x"}`), false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFailoverFixture(t)
			f.llm.queue(tc.reply, sseText("yedekten"))
			s := f.start(t, f.body(nil))
			events := append(s.expect(t, "session"), s.rest(t)...)
			if !tc.moves {
				if got := typesOf(events); got != "session,error" || f.llm.count() != 1 {
					t.Fatalf("events %s, requests %d", got, f.llm.count())
				}
				if events[1].ErrorClass != "" || events[1].Account != "" {
					t.Fatalf("error %+v", events[1].StreamEvent)
				}
				if _, ok := f.router.AccountCooldown("fa-1"); ok {
					t.Fatal("fa-1 cooling after a refused request")
				}
				return
			}
			if got := typesOf(events); got != "session,provider_retry,account_switch,text,done" {
				t.Fatalf("events %s", got)
			}
			if events[2].ErrorClass != tc.class {
				t.Fatalf("switch %+v", events[2].StreamEvent)
			}
			if got := strings.Join(f.served(t), ","); got != "fa-1,fa-2" {
				t.Fatalf("served %s", got)
			}
		})
	}
}

func retryAfterReply(seconds string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Retry-After", seconds)
		llmStatus(http.StatusTooManyRequests, `{"error":"slow down"}`)(w)
	}
}

// (4) Only a compatible account is a candidate: not one at another endpoint,
// of another brand, disabled or cooling down; and, for an agent without a
// model of its own, not one with another model.
func TestNativeFailoverSkipsIncompatibleAccounts(t *testing.T) {
	f := newFailoverFixture(t, "x-endpoint@localhost", "x-brand#deepseek", "x-off!", "x-cool")
	f.router.MarkAccountCooldown("x-cool", time.Hour)
	f.llm.queue(quotaReply(), sseText("yedekten"))
	s := f.start(t, f.body(nil))
	events := append(s.expect(t, "session"), s.rest(t)...)
	if got := typesOf(events); got != "session,provider_retry,account_switch,text,done" {
		t.Fatalf("events %s", got)
	}
	if events[2].ToAccount != "fa-2" {
		t.Fatalf("switched to %s", events[2].ToAccount)
	}

	t.Run("model", func(t *testing.T) {
		f := newNativeChatFixture(t)
		if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "ares", Name: "Ares", Brand: "openai-compat", Engine: agents.EngineNative,
			AccountID: "fm-1"}); err != nil {
			t.Fatal(err)
		}
		for _, spec := range []string{"fm-1=m1", "fm-2=m2", "fm-3=m1"} {
			f.addAccount(t, spec)
		}
		setAccountsActive(t, f, false, "oc-1", "oc-2")
		f.llm.queue(quotaReply(), sseText("yedekten"))
		s := f.start(t, map[string]any{"agent_id": "ares"})
		events := append(s.expect(t, "session"), s.rest(t)...)
		if got := typesOf(events); got != "session,provider_retry,account_switch,text,done" || events[2].ToAccount != "fm-3" {
			t.Fatalf("events %s (%+v)", got, events)
		}
		if f.llm.request(t, 1).Model != "m1" {
			t.Fatalf("model %q", f.llm.request(t, 1).Model)
		}
	})
}

// (5) No account left: the turn's last error says why, which account and
// when one is expected back, with no provider text in those fields; the
// conversation is saved, the mark is off, and the chat goes on next turn.
func TestNativeFailoverExhausted(t *testing.T) {
	f := newFailoverFixture(t)
	f.llm.queue(quotaReply(), llmStatus(http.StatusPaymentRequired, `{"error":"HAM-GOVDE"}`))
	s := f.start(t, f.body(nil))
	events := append(s.expect(t, "session"), s.rest(t)...)
	if got := typesOf(events); got != "session,provider_retry,account_switch,error" {
		t.Fatalf("events %s", got)
	}
	last := events[3]
	if !last.Terminal || last.ErrorClass != harness.FailoverPaymentRequired || last.Account != "fa-2" {
		t.Fatalf("last error %+v", last.StreamEvent)
	}
	if d := time.Until(last.RetryAt); d < 29*time.Minute || d > 31*time.Minute {
		t.Fatalf("retry_at in %v", d)
	}
	raw, _ := json.Marshal(last.StreamEvent)
	var fields map[string]any
	_ = json.Unmarshal(raw, &fields)
	for _, k := range []string{"error_class", "account", "retry_at"} {
		if v := fmt.Sprint(fields[k]); strings.Contains(v, "HAM-GOVDE") || strings.Contains(v, "sk-") {
			t.Fatalf("%s carries provider text: %s", k, v)
		}
	}
	assertNoKey(t, "error", string(raw))
	cli := events[0].CLISessionID
	// The turn failed: the record keeps the account it started on.
	rec := nativeRecordOf(t, f.nativeChatFixture, cli)
	if rec.HistoryUnsaved || rec.AccountID != "fa-1" {
		t.Fatalf("record %+v", rec)
	}
	if saved := f.conversation(t, events[0].SessionID); len(saved) == 0 || saved[0].Content != "selam" {
		t.Fatalf("saved %+v", saved)
	}
	// Every account is cooling: the next turn still runs, on the chat's own.
	f.llm.queue(sseText("geri geldi"))
	s2 := f.start(t, f.body(map[string]any{"cli_session_id": cli, "prompt": "tekrar"}))
	s2.expect(t, "session", "text", "done")
	s2.rest(t)
	if got := strings.Join(f.served(t), ","); got != "fa-1,fa-2,fa-1" {
		t.Fatalf("served %s", got)
	}
}

// (8) A turn that cannot be built on the replacement account writes nothing:
// the record keeps its account, no mark, no request.
func TestNativeFailoverBuildFailureWritesNothing(t *testing.T) {
	f := newFailoverFixture(t)
	f.llm.queue(sseText("bir"))
	s := f.start(t, f.body(nil))
	session := s.expect(t, "session", "text", "done")[0]
	s.rest(t)
	cli := session.CLISessionID
	before := recordFile(t, f.nativeChatFixture, cli)
	f.router.MarkAccountCooldown("fa-1", time.Hour)
	key := filepath.Join(f.secrets, "gateway-keys", strings.TrimPrefix(accounts.SecretRefFor("fa-2"), "gateway-key:")+".key")
	if _, err := os.Stat(key); err != nil {
		t.Fatalf("fa-2's key file: %v", err)
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.nativeChatFixture.body(f.body(map[string]any{"cli_session_id": cli, "prompt": "ikinci"})))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	if got := recordFile(t, f.nativeChatFixture, cli); got != before {
		t.Fatalf("record changed:\n%s\n%s", before, got)
	}
	if f.llm.count() != 1 {
		t.Fatalf("requests %d", f.llm.count())
	}
	// And a new chat that cannot be built leaves no record either.
	entries, _ := os.ReadDir(f.sessions.dir)
	rec = f.do(t, http.MethodPost, "/v1/chat/stream", f.nativeChatFixture.body(f.body(nil)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("new chat status %d %s", rec.Code, rec.Body.String())
	}
	if after, _ := os.ReadDir(f.sessions.dir); len(after) != len(entries) {
		t.Fatalf("records %d, were %d", len(after), len(entries))
	}
}

// (9) The paths given no failover keep their behavior: /v1/harness/stream
// ends on the same failure, with no switch and no new fields.
func TestNativeFailoverNotOnHarnessStream(t *testing.T) {
	f := newFailoverFixture(t)
	f.llm.queue(quotaReply(), sseText("yedekten"))
	rec := f.do(t, http.MethodPost, "/v1/harness/stream", fmt.Sprintf(`{"prompt":"x","session_id":"hs-1","agent_id":"ares","workdir":%q}`, f.workDir))
	body := rec.Body.String()
	if f.llm.count() != 1 || strings.Contains(body, "account_switch") || strings.Contains(body, "error_class") ||
		strings.Contains(body, `"account"`) || !strings.Contains(body, `"error"`) {
		t.Fatalf("harness stream: %d requests, %s", f.llm.count(), body)
	}
	if _, ok := f.router.AccountCooldown("fa-1"); ok {
		t.Fatal("a harness stream turn put the account in cooldown")
	}
}

// (11) A branch of a chat whose account is cooling down is a real branch on a
// compatible account (the same endpoint), as the parent's own next turn
// would be.
func TestNativeFailoverFork(t *testing.T) {
	f := newFailoverFixture(t)
	f.llm.queue(sseText("ebeveyn"), sseText("dal"))
	s := f.start(t, f.body(nil))
	events := s.expect(t, "session", "text", "done")
	s.rest(t)
	parent := events[0].CLISessionID
	f.router.MarkAccountCooldown("fa-1", time.Hour)
	fork := f.start(t, f.body(nativeForkExtra(parent, events[2].ForkAnchor, nil)))
	branch := fork.expect(t, "session")[0]
	fork.rest(t)
	if branch.ForkMode != router.ForkModeSession {
		t.Fatalf("fork_mode %q", branch.ForkMode)
	}
	if got := nativeRecordOf(t, f.nativeChatFixture, branch.CLISessionID).AccountID; got != "fa-2" {
		t.Fatalf("branch on %s", got)
	}
	if got := nativeRecordOf(t, f.nativeChatFixture, parent).AccountID; got != "fa-1" {
		t.Fatalf("parent moved to %s", got)
	}
	if got := strings.Join(f.served(t), ","); got != "fa-1,fa-2" {
		t.Fatalf("served %s", got)
	}
	// The branch sends the parent's turn and its own message only.
	if got := userTexts(f.llm.request(t, 1)); len(got) != 2 || got[1] != "dal sorusu" {
		t.Fatalf("branch users %q", got)
	}
}
