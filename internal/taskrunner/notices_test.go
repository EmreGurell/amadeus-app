package taskrunner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/tools"
)

// H7.3e-3b: what a run's NotifyUser says for each answer of POST
// /tasks/:id/deliveries, and which notices are the same one. The whole path,
// with the engine, is internal/httpapi's taskrunner_notices_test.go.

// noticeBackend answers deliveries from a script; past its end, as taken.
type noticeBackend struct {
	mu      sync.Mutex
	script  []noticeAnswer
	ids     []string
	headers []http.Header
	paths   []string
}

type noticeAnswer struct {
	status int    // 0 drops the connection after the request was read
	body   string // $id is the request's id
}

func (b *noticeBackend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	data, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(data, &body)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ids = append(b.ids, body.ID)
	b.headers = append(b.headers, r.Header.Clone())
	b.paths = append(b.paths, r.Method+" "+r.URL.Path)
	answer := noticeAnswer{http.StatusOK, `{"id":"$id","chat_session_id":1,"message_id":"m"}`}
	if len(b.script) > 0 {
		answer, b.script = b.script[0], b.script[1:]
	}
	if answer.status == 0 {
		panic(http.ErrAbortHandler)
	}
	w.WriteHeader(answer.status)
	_, _ = io.WriteString(w, strings.ReplaceAll(answer.body, "$id", body.ID))
}

// requests are the ids asked for so far, in order.
func (b *noticeBackend) requests() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.ids)
}

type noticeRun struct {
	*RunNotices
	backend *noticeBackend
	runner  *Runner
	now     time.Time
}

func newNoticeRun(t *testing.T, script ...noticeAnswer) *noticeRun {
	t.Helper()
	b := &noticeBackend{script: script}
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	r, err := New(Config{SourceURL: srv.URL, Token: "task-token", RunnerID: "runner-1", RunnerLabel: "test",
		Executor: executorFunc(func(context.Context, Task, ApprovalHooks) (ExecutionResult, error) { return ExecutionResult{}, nil })})
	if err != nil {
		t.Fatal(err)
	}
	r.noticeRetryDelay = time.Millisecond
	return &noticeRun{RunNotices: r.runNotices(context.Background(), automationTask(3, 7)), backend: b, runner: r,
		now: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)}
}

func automationTask(id, rule int64) Task {
	return Task{ID: id, RuleID: &rule, Notify: TaskNotify{Allowed: true}}
}

// tool is NotifyUser for a run of turnID; every call of it comes a minute after
// the one before.
func (r *noticeRun) tool(turnID string, resumed bool) func(message string) tools.Result {
	host := r.Host(turnID, resumed)
	host.Now = func() time.Time { return r.now }
	tool := tools.NewNotifyUser(host)
	return func(message string) tools.Result {
		r.now = r.now.Add(time.Minute)
		input, _ := json.Marshal(map[string]string{"message": message})
		return tool.Execute(context.Background(), input)
	}
}

func TestRunNoticeAnswers(t *testing.T) {
	code := func(status int, code string, extra ...string) noticeAnswer {
		return noticeAnswer{status, `{"statusCode":1,"error":"x","code":"` + code + `","message":"sunucunun kendi metni"` + strings.Join(extra, "") + `}`}
	}
	down := noticeAnswer{http.StatusBadGateway, "nginx"}
	dropped := noticeAnswer{}
	// sized is the backend's own answer, size bytes long; an id is 20.
	sized := func(size int) noticeAnswer {
		const head, tail = `{"id":"$id","pad":"`, `"}`
		return noticeAnswer{http.StatusOK, head + strings.Repeat("x", size-len(head)+len("$id")-20-len(tail)) + tail}
	}
	over := sized(64<<10 + 1)
	for _, tc := range []struct {
		name     string
		script   []noticeAnswer
		requests int
		want     []string // in the tool's error; none: delivered
	}{
		{"200", nil, 1, nil},
		{"429 run", []noticeAnswer{code(429, "run_notice_limit", `,"limit":5`)}, 1, []string{"bu koşunun haber hakkı doldu (tavan 5)", "yeniden deneme"}},
		{"429 rule", []noticeAnswer{code(429, "rule_notice_limit", `,"limit":12,"retry_after_seconds":90`)}, 1, []string{"bu otomasyonun son bir saatteki haber hakkı doldu (tavan 12)", "90 saniyeden önce"}},
		{"429 owner", []noticeAnswer{code(429, "owner_notice_limit", `,"limit":30,"retry_after_seconds":60`)}, 1, []string{"bütün otomasyonların", "(tavan 30)"}},
		{"429 unknown", []noticeAnswer{{429, "yavaş"}}, 1, []string{"haber sınırı doldu"}},
		{"409 not owned", []noticeAnswer{code(409, "task_not_owned")}, 1, []string{"bu koşu haber veremez", "bu çalıştırıcıda"}},
		{"409 not running", []noticeAnswer{code(409, "task_not_running")}, 1, []string{"bu koşu haber veremez", "çalışır durumda"}},
		{"409 no chat", []noticeAnswer{code(409, "delivery_target_not_chat")}, 1, []string{"bu koşu haber veremez", "sohbete gitmiyor"}},
		{"409 no target", []noticeAnswer{code(409, "delivery_target_unavailable")}, 1, []string{"bu koşu haber veremez"}},
		{"409 chat taken", []noticeAnswer{code(409, "result_session_conflict")}, 1, []string{"bu koşu haber veremez"}},
		{"403 identity", []noticeAnswer{code(403, "runner_identity_mismatch")}, 1, []string{"bu koşu haber veremez", "kimlik"}},
		{"403 credential", []noticeAnswer{code(403, "runner_credential_required")}, 1, []string{"bu koşu haber veremez", "kimliği"}},
		{"403 unknown", []noticeAnswer{{403, ""}}, 1, []string{"bu koşu haber veremez"}},
		{"404, an older backend", []noticeAnswer{{404, `{"message":"Cannot POST /tasks/3/deliveries"}`}}, 1, []string{"desteklemiyor"}},
		{"400", []noticeAnswer{{400, `{}`}}, 1, []string{"HTTP 400"}},
		{"a lost answer, then taken", []noticeAnswer{dropped}, 2, nil},
		{"502 twice, then taken", []noticeAnswer{down, down}, 3, nil},
		{"never reached", []noticeAnswer{dropped, down, dropped}, 3, []string{"doğrulanamadı"}},
		{"a 200 that is not the backend's", []noticeAnswer{{200, `{"ok":true}`}, {200, `<html>`}, {200, `{"id":"ntc_baska"}`}}, 3, []string{"doğrulanamadı"}},
		{"an answer at the size bound", []noticeAnswer{sized(64 << 10)}, 1, nil},
		{"answers over the size bound", []noticeAnswer{over, over, over}, 3, []string{"doğrulanamadı"}},
		{"one over the size bound, then taken", []noticeAnswer{over}, 2, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNoticeRun(t, tc.script...)
			res := r.tool("", false)("yarısı bitti")
			if ids := r.backend.requests(); len(ids) != tc.requests || len(slices.Compact(slices.Clone(ids))) != 1 {
				t.Fatalf("requests %v, want %d under one id", ids, tc.requests)
			}
			r.backend.mu.Lock()
			defer r.backend.mu.Unlock()
			if r.backend.paths[0] != "POST /tasks/3/deliveries" || r.backend.headers[0].Get("Authorization") != "Bearer task-token" ||
				r.backend.headers[0].Get("Content-Type") != "application/json" {
				t.Fatalf("%s %v", r.backend.paths[0], r.backend.headers[0])
			}
			if len(tc.want) == 0 {
				if res.IsError || !strings.Contains(res.Output, `{"delivered":true}`) {
					t.Fatalf("result %+v", res)
				}
				return
			}
			if !res.IsError || strings.Contains(res.Output, `"delivered":true`) || strings.Contains(res.Output, "sunucunun kendi metni") {
				t.Fatalf("result %+v", res)
			}
			for _, want := range tc.want {
				if !strings.Contains(res.Output, want) {
					t.Fatalf("%q is not in %q", want, res.Output)
				}
			}
		})
	}
}

// Which notices are one: in a room's turn the same words are, however often
// and in whichever attempt they are said, and count once; in another turn, in
// a turn that goes on after an approval and in a run of one turn they are
// another notice. One whose answer was lost keeps its id.
func TestRunNoticeIdentity(t *testing.T) {
	r := newNoticeRun(t)
	ok := func(res tools.Result) {
		t.Helper()
		if res.IsError {
			t.Fatalf("result %+v", res)
		}
	}
	first := r.tool("t1", false)
	ok(first("başladım"))
	ok(first("sürüyor"))
	ok(first("sürüyor"))
	if ids := r.backend.requests(); len(ids) != 2 || ids[0] == ids[1] {
		t.Fatalf("ids %v", ids)
	}
	again := r.tool("t1", false)
	for range 2 {
		ok(again("başladım"))
		ok(again("sürüyor"))
	}
	if ids := r.backend.requests(); len(ids) != 2 {
		t.Fatalf("repeated: %v", ids)
	}
	ok(again("bitiyor"))
	ok(again("bitti"))
	ok(again("kapanıyor"))
	if res := again("altıncı"); !res.IsError || !strings.Contains(res.Output, "bu turda en çok 5") {
		t.Fatalf("a sixth of the turn: %+v", res)
	}
	ok(r.tool("t2", false)("başladım"))
	// After an approval the model remembers what it said.
	ok(r.tool("t2", true)("başladım"))
	single := r.tool("", false)
	ok(single("başladım"))
	ok(single("başladım"))
	if ids := r.backend.requests(); len(ids) != 9 || len(slices.Compact(slices.Sorted(slices.Values(ids)))) != 9 {
		t.Fatalf("ids %v", ids)
	}

	// The next attempt of a notice nobody confirmed is the same notice, also
	// from a new claim of the task; another task's is not.
	lost := newNoticeRun(t, noticeAnswer{}, noticeAnswer{}, noticeAnswer{})
	call := lost.tool("", false)
	if res := call("bitti"); !res.IsError {
		t.Fatalf("result %+v", res)
	}
	ok(call("bitti"))
	lost.RunNotices = lost.runner.runNotices(context.Background(), automationTask(3, 7))
	ok(lost.tool("", false)("bitti"))
	if ids := lost.backend.requests(); len(ids) != 5 || len(slices.Compact(ids)) != 1 {
		t.Fatalf("ids %v", ids)
	}
	lost.RunNotices = lost.runner.runNotices(context.Background(), automationTask(4, 7))
	ok(lost.tool("", false)("bitti"))
	if ids := slices.Compact(lost.backend.requests()); len(ids) != 2 {
		t.Fatalf("another task's: %v", ids)
	}
}

// The gap between two notices is the rule's: its runs share it, another rule's
// do not.
func TestRunNoticeGapIsTheRules(t *testing.T) {
	r := newNoticeRun(t)
	send := func(task Task) tools.Result {
		host := r.runner.runNotices(context.Background(), task).Host("", false)
		host.Now = func() time.Time { return r.now }
		return tools.NewNotifyUser(host).Execute(context.Background(), json.RawMessage(`{"message":"bitti"}`))
	}
	if res := send(automationTask(3, 7)); res.IsError {
		t.Fatalf("result %+v", res)
	}
	r.now = r.now.Add(tools.NoticeMinGap - time.Second)
	if res := send(automationTask(4, 7)); !res.IsError || !strings.Contains(res.Output, "20 saniye") {
		t.Fatalf("the rule's next run: %+v", res)
	}
	if res := send(automationTask(5, 8)); res.IsError {
		t.Fatalf("another rule's: %+v", res)
	}
	if ids := r.backend.requests(); len(ids) != 2 {
		t.Fatalf("requests %v", ids)
	}
}

// A run that is over sends nothing more and does not wait out the retries.
func TestRunNoticeEndsWithTheRun(t *testing.T) {
	r := newNoticeRun(t, noticeAnswer{status: 502})
	r.runner.noticeRetryDelay = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	r.RunNotices = r.runner.runNotices(ctx, automationTask(3, 7))
	done := make(chan tools.Result, 1)
	go func() { done <- r.tool("", false)("bitti") }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if len(r.backend.requests()) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no request")
		}
	}
	cancel()
	select {
	case res := <-done:
		if ids := r.backend.requests(); !res.IsError || len(ids) != 1 {
			t.Fatalf("result %+v after %d requests", res, len(ids))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the call waits for a run that is over")
	}
}

// A request the backend holds is cut when its turn or its run is over: the
// call fails at once and is not tried again.
func TestRunNoticeCutsAnOpenRequest(t *testing.T) {
	for _, ends := range []string{"turn", "run"} {
		t.Run(ends, func(t *testing.T) {
			arrived, release := make(chan struct{}, noticeAttempts), make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				// Read to its end, so that the server sees the client leave.
				_, _ = io.Copy(io.Discard, r.Body)
				arrived <- struct{}{}
				select {
				case <-r.Context().Done():
				case <-release:
				}
			}))
			defer srv.Close()
			defer close(release)
			r := newNoticeRun(t)
			r.runner.backend.baseURL = srv.URL
			ctxs := map[string]context.Context{}
			cancels := map[string]context.CancelFunc{}
			for _, name := range []string{"turn", "run"} {
				ctxs[name], cancels[name] = context.WithCancel(context.Background())
				defer cancels[name]()
			}
			host := r.runner.runNotices(ctxs["run"], automationTask(3, 7)).Host("t1", false)
			done := make(chan error, 1)
			send := func() { done <- host.Publish(ctxs["turn"], tools.Notice{Message: "bitti", At: r.now}) }
			go send()
			<-arrived
			cancels[ends]()
			for _, when := range []string{"open", "after the end"} {
				select {
				case err := <-done:
					if err == nil || !strings.Contains(err.Error(), "durduruldu") {
						t.Fatalf("%s: %v", when, err)
					}
				case <-time.After(5 * time.Second):
					t.Fatalf("%s: the call waits for a %s that is over", when, ends)
				}
				if when == "open" {
					go send()
				}
			}
			if len(arrived) != 0 {
				t.Fatalf("%d more requests", len(arrived))
			}
		})
	}
}

func TestClaimNoticeFields(t *testing.T) {
	for _, tc := range []struct {
		name, claim string
		off, want   bool
	}{
		{"allowed", `{"id":1,"rule_id":7,"notify":{"allowed":true}}`, false, true},
		{"not allowed", `{"id":1,"rule_id":7,"notify":{"allowed":false,"reason":"delivery_target_not_chat"}}`, false, false},
		{"no rule", `{"id":1,"rule_id":null,"notify":{"allowed":true}}`, false, false},
		{"an older backend", `{"id":1}`, false, false},
		{"null notify", `{"id":1,"rule_id":7,"notify":null}`, false, false},
		{"-notify-user=false", `{"id":1,"rule_id":7,"notify":{"allowed":true}}`, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var task Task
			if err := json.Unmarshal([]byte(tc.claim), &task); err != nil {
				t.Fatal(err)
			}
			r := &Runner{notifyUserOff: tc.off}
			if got := r.runNotices(context.Background(), task) != nil; got != tc.want {
				t.Fatalf("notices %v, want %v", got, tc.want)
			}
		})
	}
}
