package httpapi

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
)

// H3.2c fix 1: an account is checked again, on its value in the table, right
// before it is used; and a failed turn leaves the record's account alone.

// changeAccount updates account id in the table with change.
func changeAccount(t *testing.T, f *nativeChatFixture, id string, change func(*accounts.Account)) {
	t.Helper()
	a, ok := f.deps.Engine.Accounts.Resolve(id)
	if !ok {
		t.Fatalf("no account %s", id)
	}
	change(&a)
	if err := f.deps.Engine.Accounts.Update(id, a); err != nil {
		t.Fatal(err)
	}
}

// otherEndpoint is the fake provider under another name: another endpoint.
func otherEndpoint(f *nativeChatFixture) string {
	return strings.Replace(f.llmURL, "127.0.0.1", "localhost", 1) + "/v1"
}

// once runs fn the first time the returned hook is called.
func once(fn func()) func() {
	var o sync.Once
	return func() { o.Do(fn) }
}

// accountChanges are the changes after which an account no longer serves the
// chat. model needs an agent without a model of its own (newModelFixture).
func accountChanges(t *testing.T, f *nativeChatFixture, id string) map[string]func() {
	return map[string]func(){
		"disabled": func() { setAccountsActive(t, f, false, id) },
		"removed": func() {
			if err := f.deps.Engine.Accounts.Remove(id); err != nil {
				t.Fatal(err)
			}
		},
		"base url": func() { moveAccount(t, f, id) },
	}
}

// moveAccount gives account id another endpoint, its key entered again for it
// (as the accounts screen does): the account stays usable, elsewhere.
func moveAccount(t *testing.T, f *nativeChatFixture, id string) {
	t.Helper()
	a, ok := f.deps.Engine.Accounts.Resolve(id)
	if !ok {
		t.Fatalf("no account %s", id)
	}
	body, _ := json.Marshal(map[string]any{"brand": a.Brand, "auth": "api-key", "api_key": failoverKey(id), "active": true,
		"base_url": otherEndpoint(f), "model": a.Model})
	if rec := f.do(t, http.MethodPut, "/v1/accounts/"+id, string(body)); rec.Code != http.StatusOK {
		t.Fatalf("move %s: %d %s", id, rec.Code, rec.Body.String())
	}
}

// newModelFixture is a chat whose agent "ares" has no model of its own,
// pinned to fm-1; every account given takes model m1.
func newModelFixture(t *testing.T, ids ...string) *nativeChatFixture {
	t.Helper()
	f := newNativeChatFixture(t)
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "ares", Name: "Ares", Brand: "openai-compat", Engine: agents.EngineNative,
		AccountID: ids[0]}); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		f.addAccount(t, id+"=m1")
	}
	setAccountsActive(t, f, false, "oc-1", "oc-2")
	return f
}

// Inside a turn: a replacement changed after the failover listed it gets no
// request; the next compatible one does, or the turn runs out of accounts.
func TestNativeFailoverRechecksTheReplacement(t *testing.T) {
	type setup struct {
		f      *nativeChatFixture
		change func()
	}
	cases := map[string]func(t *testing.T, spare bool) setup{}
	for _, name := range []string{"disabled", "removed", "base url"} {
		cases[name] = func(t *testing.T, spare bool) setup {
			f := newFailoverFixture(t)
			if spare {
				f.addAccount(t, "fa-3")
			}
			return setup{f.nativeChatFixture, accountChanges(t, f.nativeChatFixture, "fa-2")[name]}
		}
	}
	cases["model"] = func(t *testing.T, spare bool) setup {
		ids := []string{"fa-1", "fa-2"}
		if spare {
			ids = append(ids, "fa-3")
		}
		f := newModelFixture(t, ids...)
		return setup{f, func() { changeAccount(t, f, "fa-2", func(a *accounts.Account) { a.Model = "m2" }) }}
	}
	for name, build := range cases {
		for _, spare := range []bool{true, false} {
			label := name + "/no spare"
			if spare {
				label = name + "/spare"
			}
			t.Run(label, func(t *testing.T) {
				s := build(t, spare)
				f := s.f
				f.sessions.nativeFailoverListed = once(s.change)
				f.llm.queue(quotaReply(), sseText("yedekten"))
				stream := f.start(t, map[string]any{"agent_id": "ares"})
				events := append(stream.expect(t, "session"), stream.rest(t)...)
				served := strings.Join(f.served(t), ",")
				if !spare {
					if got := typesOf(events); got != "session,error" || served != "fa-1" {
						t.Fatalf("events %s, served %s", got, served)
					}
					if last := events[1]; !last.Terminal || last.Account != "fa-1" {
						t.Fatalf("last error %+v", last.StreamEvent)
					}
					return
				}
				if got := typesOf(events); got != "session,provider_retry,account_switch,text,done" || served != "fa-1,fa-3" {
					t.Fatalf("events %s, served %s", got, served)
				}
				if events[2].ToAccount != "fa-3" || events[4].Account != "fa-3" {
					t.Fatalf("switch %+v, done %+v", events[2].StreamEvent, events[4].StreamEvent)
				}
				if got := nativeRecordOf(t, f, events[0].CLISessionID).AccountID; got != "fa-3" {
					t.Fatalf("record on %s", got)
				}
			})
		}
	}
}

// At a turn's start: an account changed between the choice and Build is
// refused before the turn's stream opens, and nothing is left behind - no
// mark, no account, no new chat, no request.
func TestNativeTurnStartRechecksTheAccount(t *testing.T) {
	type setup struct {
		f      *nativeChatFixture
		change func()
		status int
	}
	cases := map[string]func(t *testing.T) setup{
		"model": func(t *testing.T) setup {
			f := newModelFixture(t, "fa-1")
			return setup{f, func() { changeAccount(t, f, "fa-1", func(a *accounts.Account) { a.Model = "m2" }) }, http.StatusConflict}
		},
		"base url": func(t *testing.T) setup {
			f := newFailoverFixture(t)
			return setup{f.nativeChatFixture, accountChanges(t, f.nativeChatFixture, "fa-1")["base url"], http.StatusConflict}
		},
		// Build itself refuses a disabled account (400).
		"disabled": func(t *testing.T) setup {
			f := newFailoverFixture(t)
			return setup{f.nativeChatFixture, accountChanges(t, f.nativeChatFixture, "fa-1")["disabled"], http.StatusBadRequest}
		},
	}
	for name, build := range cases {
		t.Run(name+"/resumed", func(t *testing.T) {
			s := build(t)
			f := s.f
			f.llm.queue(sseText("bir"), sseText("iki"))
			first := f.start(t, map[string]any{"agent_id": "ares"})
			cli := first.expect(t, "session", "text", "done")[0].CLISessionID
			first.rest(t)
			before := recordFile(t, f, cli)
			f.sessions.beforeNativeBuild = once(s.change)
			rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"agent_id": "ares", "cli_session_id": cli, "prompt": "ikinci"}))
			if rec.Code != s.status {
				t.Fatalf("status %d %s", rec.Code, rec.Body.String())
			}
			if got := recordFile(t, f, cli); got != before {
				t.Fatalf("record changed:\n%s\n%s", before, got)
			}
			if f.llm.count() != 1 {
				t.Fatalf("requests %d", f.llm.count())
			}
		})
		t.Run(name+"/new", func(t *testing.T) {
			s := build(t)
			f := s.f
			entries, _ := os.ReadDir(f.sessions.dir)
			f.sessions.beforeNativeBuild = once(s.change)
			rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"agent_id": "ares"}))
			if rec.Code != s.status {
				t.Fatalf("status %d %s", rec.Code, rec.Body.String())
			}
			if after, _ := os.ReadDir(f.sessions.dir); len(after) != len(entries) {
				t.Fatalf("records %d, were %d", len(after), len(entries))
			}
			if f.llm.count() != 0 {
				t.Fatalf("requests %d", f.llm.count())
			}
		})
	}
}

// serverError is a 500 the loop resends after a second, every time.
func serverError() func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Retry-After", "1")
		llmStatus(http.StatusInternalServerError, `{"error":"boom"}`)(w)
	}
}

// A turn that moved to fa-2 and then failed leaves the record on fa-1, byte
// for byte; the next turn, with fa-1 cooling, runs on fa-2 and its success
// moves the record there.
func TestNativeFailoverFailedTurnKeepsTheRecord(t *testing.T) {
	if testing.Short() {
		t.Skip("the 500 is resent with real one-second waits")
	}
	f := newFailoverFixture(t)
	f.llm.queue(sseText("bir"))
	first := f.start(t, f.body(nil))
	cli := first.expect(t, "session", "text", "done")[0].CLISessionID
	first.rest(t)
	before := recordFile(t, f.nativeChatFixture, cli)

	// 1 + 4 resends of fa-2's 500.
	f.llm.queue(quotaReply(), serverError(), serverError(), serverError(), serverError(), serverError())
	s := f.start(t, f.body(map[string]any{"cli_session_id": cli, "prompt": "ikinci"}))
	events := append(s.expect(t, "session", "provider_retry", "account_switch"), s.rest(t)...)
	last := events[len(events)-1]
	if last.Type != "error" || !last.Terminal || last.ErrorClass != "" {
		t.Fatalf("events %s, last %+v", typesOf(events), last.StreamEvent)
	}
	if got := recordFile(t, f.nativeChatFixture, cli); got != before {
		t.Fatalf("record changed:\n%s\n%s", before, got)
	}
	if _, ok := f.router.AccountCooldown("fa-1"); !ok {
		t.Fatal("fa-1 not cooling")
	}

	f.llm.queue(sseText("yedekten"))
	s3 := f.start(t, f.body(map[string]any{"cli_session_id": cli, "prompt": "üçüncü"}))
	done := s3.expect(t, "session", "text", "done")[2]
	s3.rest(t)
	if got := f.served(t); got[len(got)-1] != "fa-2" || done.Account != "fa-2" {
		t.Fatalf("served %v, done %+v", got, done.StreamEvent)
	}
	if rec := nativeRecordOf(t, f.nativeChatFixture, cli); rec.AccountID != "fa-2" || rec.HistoryUnsaved {
		t.Fatalf("record %+v", rec)
	}
}

// A turn stopped after its switch leaves the record on fa-1; so does a turn
// that switched at its start and failed.
func TestNativeFailoverStoppedTurnKeepsTheRecord(t *testing.T) {
	t.Run("stopped after the switch", func(t *testing.T) {
		f := newFailoverFixture(t)
		f.llm.queue(sseText("bir"))
		first := f.start(t, f.body(nil))
		cli := first.expect(t, "session", "text", "done")[0].CLISessionID
		first.rest(t)
		before := recordFile(t, f.nativeChatFixture, cli)

		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		f.llm.queue(quotaReply(), func(w http.ResponseWriter) {
			chunk := `data: {"choices":[{"index":0,"delta":{"content":"yarım"}}]}` + "\n\n"
			_, _ = w.Write([]byte(chunk))
			w.(http.Flusher).Flush()
			<-release
		})
		s := f.start(t, f.body(map[string]any{"cli_session_id": cli, "prompt": "ikinci"}))
		s.expect(t, "session", "provider_retry", "account_switch", "text")
		f.cancelTurn(t, s.turnID)
		s.rest(t)
		if got := recordFile(t, f.nativeChatFixture, cli); got != before {
			t.Fatalf("record changed:\n%s\n%s", before, got)
		}
	})
	t.Run("switched at the start, failed", func(t *testing.T) {
		f := newFailoverFixture(t)
		f.llm.queue(sseText("bir"))
		first := f.start(t, f.body(nil))
		cli := first.expect(t, "session", "text", "done")[0].CLISessionID
		first.rest(t)
		before := recordFile(t, f.nativeChatFixture, cli)
		f.router.MarkAccountCooldown("fa-1", time.Hour)
		f.llm.queue(llmStatus(http.StatusBadRequest, `{"error":"x"}`))
		s := f.start(t, f.body(map[string]any{"cli_session_id": cli, "prompt": "ikinci"}))
		events := append(s.expect(t, "session"), s.rest(t)...)
		if got := typesOf(events); got != "session,error" {
			t.Fatalf("events %s", got)
		}
		if got := strings.Join(f.served(t), ","); got != "fa-1,fa-2" {
			t.Fatalf("served %s", got)
		}
		if got := recordFile(t, f.nativeChatFixture, cli); got != before {
			t.Fatalf("record changed:\n%s\n%s", before, got)
		}
	})
}
