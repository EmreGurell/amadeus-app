package harness_test

// End-to-end proof of H2.1a against the real SQLite store: every request a
// provider receives is captured at the provider boundary and compared with
// what requestlog rebuilds for the same sequence number. This lives in the
// external test package because requestlog imports harness.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/requestlog"
	"amadeus/internal/harness/tools"
)

// captureProvider replays results and keeps a deep copy of every request,
// taken inside Complete - exactly what the provider was handed.
type captureProvider struct {
	mu    sync.Mutex
	steps []captureStep
	got   []harness.ProviderRequest
}

type captureStep struct {
	err    error
	result harness.ProviderResult
}

func (p *captureProvider) Complete(ctx context.Context, req harness.ProviderRequest, _ func(harness.ProviderEvent)) (harness.ProviderResult, error) {
	p.mu.Lock()
	i := len(p.got)
	p.got = append(p.got, deepCopy(req))
	p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return harness.ProviderResult{}, err
	}
	if i >= len(p.steps) {
		return harness.ProviderResult{StopReason: harness.StopEndTurn, Content: "bitti"}, nil
	}
	s := p.steps[i]
	return s.result, s.err
}

func (p *captureProvider) requests() []harness.ProviderRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]harness.ProviderRequest(nil), p.got...)
}

func deepCopy(r harness.ProviderRequest) harness.ProviderRequest {
	out := r
	if r.Messages != nil {
		out.Messages = make([]harness.Message, len(r.Messages))
		for i, m := range r.Messages {
			if m.ToolCalls != nil {
				calls := make([]harness.ToolCall, len(m.ToolCalls))
				for j, c := range m.ToolCalls {
					if c.Input != nil {
						c.Input = append(json.RawMessage{}, c.Input...)
					}
					calls[j] = c
				}
				m.ToolCalls = calls
			}
			if m.Media != nil {
				m.Media = append([]harness.MediaRef(nil), m.Media...)
			}
			out.Messages[i] = m
		}
	}
	if r.Tools != nil {
		out.Tools = make([]harness.ToolSchema, len(r.Tools))
		for i, t := range r.Tools {
			if t.Parameters != nil {
				t.Parameters = append(json.RawMessage{}, t.Parameters...)
			}
			out.Tools[i] = t
		}
	}
	if r.Images != nil {
		out.Images = append([]string{}, r.Images...)
	}
	return out
}

type fileTool struct{ name string }

func (f fileTool) Name() string { return f.name }
func (f fileTool) Schema() tools.Schema {
	return tools.Schema{
		Name:        f.name,
		Description: "test aracı <" + f.name + ">",
		Parameters:  json.RawMessage("{\n  \"type\": \"object\",\n  \"properties\": {\"path\": {\"type\": \"string\"}}\n}"),
	}
}
func (f fileTool) Execute(_ context.Context, input json.RawMessage) tools.Result {
	return tools.Ok(f.name + " sonucu: " + string(input))
}

func registry() *tools.Registry {
	reg := tools.NewRegistry()
	reg.Register(fileTool{name: "Read"})
	reg.Register(fileTool{name: "Write"})
	return reg
}

func openLog(t *testing.T) *requestlog.Store {
	t.Helper()
	s, err := requestlog.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func call(id, name, input string) harness.ToolCall {
	return harness.ToolCall{ID: id, Name: name, Input: json.RawMessage(input)}
}

// assertLogMatches checks that the log holds exactly as many requests as the
// provider received, and that each one rebuilds to what the provider got.
func assertLogMatches(t *testing.T, log *requestlog.Store, session string, got []harness.ProviderRequest) {
	t.Helper()
	list, err := log.List(context.Background(), session)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != len(got) {
		t.Fatalf("günlükte %d istek, sağlayıcı %d istek aldı", len(list), len(got))
	}
	for i, want := range got {
		rebuilt, err := log.Reconstruct(context.Background(), session, int64(i+1))
		if err != nil {
			t.Fatalf("Reconstruct %d: %v", i+1, err)
		}
		if !reflect.DeepEqual(rebuilt, want) {
			t.Fatalf("seq %d birebir değil\n got: %#v\nwant: %#v", i+1, rebuilt, want)
		}
	}
}

// A multi-turn Run with tool calls: one record per provider request, each
// rebuilt exactly, each with its response attached.
func TestRequestLogRebuildsEveryRequestOfAToolRun(t *testing.T) {
	log := openLog(t)
	p := &captureProvider{steps: []captureStep{
		{result: harness.ProviderResult{StopReason: harness.StopToolUse, Content: "okuyorum", InputTokens: 100, OutputTokens: 10,
			ToolCalls: []harness.ToolCall{call("1", "Read", `{ "path": "a.go" }`), call("2", "Read", `{"path":"b.go"}`)}}},
		{result: harness.ProviderResult{StopReason: harness.StopToolUse, InputTokens: 50, CacheReadInputTokens: 90,
			ToolCalls: []harness.ToolCall{call("3", "Write", `{"path":"c.go"}`)}}},
		{result: harness.ProviderResult{StopReason: harness.StopEndTurn, Content: "tamam", OutputTokens: 5}},
	}}
	l, err := harness.New(p, registry(),
		harness.WithSystemPrompt("Sen bir test ajanısın.\n<kural>"), harness.WithModel("m-1"), harness.WithMaxTokens(4096),
		harness.WithRequestRecorder(log))
	if err != nil {
		t.Fatal(err)
	}
	res, err := l.Run(context.Background(), harness.RunRequest{SessionID: "s1", AgentID: "hera", AccountID: "acc", Prompt: "üç dosyayla uğraş"}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Turns != 3 {
		t.Fatalf("Turns = %d", res.Turns)
	}
	got := p.requests()
	assertLogMatches(t, log, "s1", got)

	list, _ := log.List(context.Background(), "s1")
	for i, sm := range list {
		if sm.TurnSeq != i+1 || sm.AgentID != "hera" || sm.AccountID != "acc" || sm.Model != "m-1" || sm.MaxTokens != 4096 {
			t.Fatalf("özet %d = %+v", i, sm)
		}
		if !sm.HasResponse || !sm.OK || sm.MessageCount != len(got[i].Messages) {
			t.Fatalf("özet %d yanıt/mesaj = %+v", i, sm)
		}
	}
	resp, err := log.Response(context.Background(), "s1", 2)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Result.CacheReadInputTokens != 90 || len(resp.Result.ToolCalls) != 1 || resp.Result.ToolCalls[0].Name != "Write" {
		t.Fatalf("yanıt 2 = %+v", resp)
	}
}

// A run that parks on approval, dies, and is resumed by a different Loop
// (as after a gateway restart) keeps one continuous request log.
func TestRequestLogSpansAParkedAndResumedSession(t *testing.T) {
	log := openLog(t)
	store, err := pending.NewStore(filepath.Join(t.TempDir(), "pending"))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	parkGate := approval.NewGate(approval.AskerFunc(func(ctx context.Context, _ approval.Request) (approval.Decision, error) {
		cancel() // the process goes away while the card is on screen
		<-ctx.Done()
		return approval.DecisionDeny, ctx.Err()
	}))
	first := &captureProvider{steps: []captureStep{
		{result: harness.ProviderResult{StopReason: harness.StopToolUse, Content: "yazacağım",
			ToolCalls: []harness.ToolCall{call("w1", "Write", `{"path":"a.txt"}`), call("r1", "Read", `{"path":"a.txt"}`)}}},
	}}
	l1, err := harness.New(first, registry(), harness.WithGate(parkGate), harness.WithPending(store),
		harness.WithSystemPrompt("sistem"), harness.WithModel("m-1"), harness.WithRequestRecorder(log))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = l1.Run(ctx, harness.RunRequest{SessionID: "s1", Prompt: "a.txt yaz ve oku"}, nil)

	sess, err := store.Load("s1")
	if err != nil {
		t.Fatalf("park edilen oturum yok: %v", err)
	}
	msgs, err := harness.UnmarshalMessages(sess.Messages)
	if err != nil {
		t.Fatal(err)
	}
	var remaining []harness.ToolCall
	for _, c := range sess.RemainingCalls {
		remaining = append(remaining, harness.ToolCall{ID: c.ID, Name: c.Name, Input: c.Input})
	}

	second := &captureProvider{steps: []captureStep{
		{result: harness.ProviderResult{StopReason: harness.StopEndTurn, Content: "yazdım ve okudum"}},
	}}
	l2, err := harness.New(second, registry(), harness.WithGate(approval.NewGate(nil)),
		harness.WithSystemPrompt("sistem"), harness.WithModel("m-1"), harness.WithRequestRecorder(log))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l2.Resume(context.Background(), harness.ResumeRequest{
		RunRequest: harness.RunRequest{SessionID: "s1", Messages: msgs},
		Call:       harness.ToolCall{ID: sess.PendingCall.ID, Name: sess.PendingCall.Name, Input: sess.PendingCall.Input},
		Decision:   approval.DecisionOnce,
		Request:    sess.Request,
		Remaining:  remaining,
	}, nil); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	all := append(first.requests(), second.requests()...)
	if len(all) < 2 {
		t.Fatalf("sağlayıcı %d istek aldı", len(all))
	}
	assertLogMatches(t, log, "s1", all)

	// The resumed request carries both tool results; the last log entry is it.
	list, _ := log.List(context.Background(), "s1")
	last := list[len(list)-1]
	if last.MessageCount != 4 || !last.OK || last.TurnSeq != 1 {
		t.Fatalf("sürdürülen istek özeti = %+v", last)
	}
	// Whatever the cancelled first run still handed to the provider is
	// logged as failed, not dropped.
	for _, sm := range list[1 : len(list)-1] {
		if sm.OK || sm.Error == "" {
			t.Fatalf("iptal edilen istek başarılı görünüyor: %+v", sm)
		}
	}
}

// A transient failure resends the same request: one record, retries on the
// response, and every attempt the provider saw equals the rebuilt request.
func TestRetriedRequestIsRecordedOnce(t *testing.T) {
	log := openLog(t)
	transient := harness.Transient("stream_read", fmt.Errorf("akış koptu: %w", io.ErrUnexpectedEOF))
	p := &captureProvider{steps: []captureStep{
		{err: transient},
		{err: transient},
		{result: harness.ProviderResult{StopReason: harness.StopEndTurn, Content: "oldu", InputTokens: 7}},
	}}
	policy := harness.DefaultRetryPolicy()
	policy.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	l, err := harness.New(p, registry(), harness.WithRetryPolicy(policy), harness.WithRequestRecorder(log))
	if err != nil {
		t.Fatal(err)
	}
	res, err := l.Run(context.Background(), harness.RunRequest{SessionID: "s1", Prompt: "dene"}, nil)
	if err != nil || res.ProviderRetries != 2 {
		t.Fatalf("Run: %v, retries %d", err, res.ProviderRetries)
	}
	got := p.requests()
	if len(got) != 3 {
		t.Fatalf("sağlayıcı %d istek aldı, want 3", len(got))
	}
	list, err := log.List(context.Background(), "s1")
	if err != nil || len(list) != 1 {
		t.Fatalf("günlük = %d kayıt (%v), want 1", len(list), err)
	}
	if list[0].Retries != 2 || !list[0].OK || list[0].InputTokens != 7 {
		t.Fatalf("özet = %+v", list[0])
	}
	rebuilt, err := log.Reconstruct(context.Background(), "s1", 1)
	if err != nil {
		t.Fatal(err)
	}
	for i, attempt := range got {
		if !reflect.DeepEqual(rebuilt, attempt) {
			t.Fatalf("deneme %d kayıtlı istekten farklı", i+1)
		}
	}
}

// A final failure is recorded with its class.
func TestFailedRequestRecordsErrorClass(t *testing.T) {
	log := openLog(t)
	p := &captureProvider{steps: []captureStep{{err: harness.Permanent("http_401", errors.New("HTTP 401: yetkisiz"))}}}
	l, err := harness.New(p, registry(), harness.WithRequestRecorder(log))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Run(context.Background(), harness.RunRequest{SessionID: "s1", Prompt: "x"}, nil); err == nil {
		t.Fatal("hata bekleniyordu")
	}
	resp, err := log.Response(context.Background(), "s1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if resp.OK || resp.ErrorClass != "http_401" || resp.Error != "HTTP 401: yetkisiz" {
		t.Fatalf("yanıt = %+v", resp)
	}
}

// Without a session id there is nothing to file the request under; the loop
// skips recording rather than inventing one.
func TestNoSessionIDRecordsNothing(t *testing.T) {
	log := openLog(t)
	p := &captureProvider{}
	l, err := harness.New(p, registry(), harness.WithRequestRecorder(log))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Run(context.Background(), harness.RunRequest{Prompt: "x"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := log.List(context.Background(), ""); !errors.Is(err, requestlog.ErrNotFound) {
		t.Fatalf("oturumsuz kayıt yazılmış: %v", err)
	}
}
