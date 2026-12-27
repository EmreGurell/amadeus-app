package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/chatjournal"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// H2.9b: the model asks the person a question over the bridge.

const questionToolUseID = "toolu_question"

const questionInput = `{"questions":[
 {"question":"Hangi veritabanı?","header":"Veritabanı","multiSelect":false,"options":[
   {"label":"SQLite (Önerilen)","description":"Tek dosya"},{"label":"Postgres","description":"Sunucu"}]},
 {"question":"Hangi testler?","header":"Testler","multiSelect":true,"options":[
   {"label":"Birim","description":""},{"label":"Uçtan uca","description":"Yavaş"}]}]}`

// questionCLIExecutor plays the Claude CLI calling the bridge's
// AskUserQuestion: it reports the tool_use, holds the MCP call open until the
// bridge answers, and reports the answer as the call's tool_result - or, when
// drop is closed first, gives up on the call as Claude Code does on its own
// tool timeout (the result is reported, the request stays open). It takes
// messages while it runs (port).
type questionCLIExecutor struct {
	drop, finish chan struct{}
	port         *fakeInputPort
	mu           sync.Mutex
	args         []string
	tools        []map[string]any
	result       string
}

func newQuestionCLIExecutor() *questionCLIExecutor {
	return &questionCLIExecutor{drop: make(chan struct{}), finish: make(chan struct{}),
		port: &fakeInputPort{accept: true, delivered: make(chan []router.TurnInputMessage, 4)}}
}

func (f *questionCLIExecutor) Run(context.Context, accounts.Account, string, []string, string, *agents.Agent) (router.Result, error) {
	return router.Result{}, nil
}

func (f *questionCLIExecutor) RunStreamWithInput(ctx context.Context, account accounts.Account, prompt string, args []string, workDir string, cliSessionID string, agent *agents.Agent, input *router.TurnInput, onEvent func(router.StreamEvent)) (router.Result, error) {
	input.Open(f.port)
	return f.RunStream(ctx, account, prompt, args, workDir, cliSessionID, agent, onEvent)
}

func mcpPost(ctx context.Context, url, body string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return "", err
	}
	authorizeFakeCLI(req)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	return string(data), err
}

// mcpResultText is the text of a tools/call answer, which the bridge may send
// as SSE (data: lines) or plain JSON.
func mcpResultText(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "data:"))
		var decoded struct {
			Result struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if json.Unmarshal([]byte(line), &decoded) == nil && len(decoded.Result.Content) > 0 {
			return decoded.Result.Content[0].Text
		}
	}
	return ""
}

func mcpToolList(t *testing.T, url string) []map[string]any {
	t.Helper()
	raw, err := mcpPost(context.Background(), url, `{"jsonrpc":"2.0","id":9,"method":"tools/list"}`)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Result struct {
			Tools []map[string]any `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("tools/list %q: %v", raw, err)
	}
	return decoded.Result.Tools
}

func toolNamed(list []map[string]any, name string) map[string]any {
	for _, tool := range list {
		if tool["name"] == name {
			return tool
		}
	}
	return nil
}

func (f *questionCLIExecutor) RunStream(ctx context.Context, _ accounts.Account, _ string, args []string, _ string, _ string, _ *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	url, err := harnessMCPURL(args)
	if err != nil {
		return router.Result{}, err
	}
	raw, err := mcpPost(ctx, url, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if err != nil {
		return router.Result{}, err
	}
	var listed struct {
		Result struct {
			Tools []map[string]any `json:"tools"`
		} `json:"result"`
	}
	_ = json.Unmarshal([]byte(raw), &listed)
	f.mu.Lock()
	f.args, f.tools = append([]string(nil), args...), listed.Result.Tools
	f.mu.Unlock()

	onEvent(router.StreamEvent{Type: "tool_use", Tool: "mcp__amadeus__AskUserQuestion", CallID: questionToolUseID, Input: json.RawMessage(questionInput)})
	body := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"AskUserQuestion","arguments":` + questionInput +
		`,"_meta":{"claudecode/toolUseId":"` + questionToolUseID + `"}}}`
	answered := make(chan string, 1)
	go func() {
		out, _ := mcpPost(ctx, url, body)
		answered <- mcpResultText(out)
	}()
	select {
	case text := <-answered:
		f.mu.Lock()
		f.result = text
		f.mu.Unlock()
		onEvent(router.StreamEvent{Type: "tool_result", Tool: "mcp__amadeus__AskUserQuestion", CallID: questionToolUseID, Output: text})
	case <-f.drop:
		onEvent(router.StreamEvent{Type: "tool_result", Tool: "mcp__amadeus__AskUserQuestion", CallID: questionToolUseID, Output: "MCP tool timed out", IsError: true})
		select {
		case <-f.finish:
		case <-ctx.Done():
			return router.Result{}, ctx.Err()
		}
	case <-ctx.Done():
		return router.Result{}, ctx.Err()
	}
	onEvent(router.StreamEvent{Type: "text", Delta: "tamam"})
	onEvent(router.StreamEvent{Type: "done", CLISessionID: "provider-session"})
	return router.Result{}, nil
}

type questionChat struct {
	t       *testing.T
	srv     *httptest.Server
	exec    *questionCLIExecutor
	turnID  string
	events  chan router.StreamEvent
	journal *ChatJournal
}

func startQuestionChat(t *testing.T) *questionChat {
	t.Helper()
	exec := newQuestionCLIExecutor()
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	srv := httptest.NewServer(testChatJournalHandler(t, testRouter(t, exec), cj))
	t.Cleanup(srv.Close)
	body, _ := json.Marshal(map[string]any{"brand": "claude", "prompt": "sor bana", "workdir": t.TempDir(),
		"conversation_id": "c1", "client_message_id": "m1"})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/chat/stream", strings.NewReader(string(body)))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(res.Body)
		t.Fatalf("chat status %d: %s", res.StatusCode, data)
	}
	c := &questionChat{t: t, srv: srv, exec: exec, turnID: res.Header.Get("X-Amadeus-Turn-Id"), events: make(chan router.StreamEvent, 64), journal: cj}
	t.Cleanup(func() {
		select {
		case <-exec.drop:
		default:
			close(exec.drop)
		}
		select {
		case <-exec.finish:
		default:
			close(exec.finish)
		}
		if r, err := http.Post(srv.URL+"/v1/chat/turns/"+c.turnID+"/cancel", "application/json", nil); err == nil {
			r.Body.Close()
		}
	})
	go func() {
		defer close(c.events)
		defer res.Body.Close()
		sc := bufio.NewScanner(res.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			var e router.StreamEvent
			if json.Unmarshal(sc.Bytes(), &e) == nil && e.Type != "" {
				c.events <- e
			}
		}
	}()
	return c
}

func (c *questionChat) next(typ string) router.StreamEvent {
	c.t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case e, ok := <-c.events:
			if !ok {
				c.t.Fatalf("stream ended before %s", typ)
			}
			if e.Type == typ {
				return e
			}
			if e.Type == "error" {
				c.t.Fatalf("error before %s: %+v", typ, e)
			}
		case <-timeout:
			c.t.Fatalf("no %s event", typ)
		}
	}
}

func (c *questionChat) post(path, body string) (int, map[string]any) {
	c.t.Helper()
	res, err := http.Post(c.srv.URL+path, "application/json", strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

func (c *questionChat) postRaw(path, body string) (int, string) {
	c.t.Helper()
	res, err := http.Post(c.srv.URL+path, "application/json", strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(data)
}

func (c *questionChat) awaiting() awaitingApproval {
	c.t.Helper()
	res, err := http.Get(c.srv.URL + "/v1/chat/turns")
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	var list []chatTurnListing
	if err := json.NewDecoder(res.Body).Decode(&list); err != nil {
		c.t.Fatal(err)
	}
	for _, item := range list {
		if item.TurnID == c.turnID {
			return item.AwaitingApproval
		}
	}
	c.t.Fatalf("turn %s not listed", c.turnID)
	return awaitingApproval{}
}

func TestChatStream_QuestionIsAnsweredAndReachesTheModel(t *testing.T) {
	c := startQuestionChat(t)
	asked := c.next("approval_request")
	if asked.Kind != approvalKindQuestion || asked.Tool != "AskUserQuestion" || asked.CallID != questionToolUseID ||
		asked.OnceOnly == nil || !*asked.OnceOnly || !strings.Contains(string(asked.Input), "Hangi veritabanı?") {
		t.Fatalf("question event = %+v", asked)
	}

	// The tool is on the Claude main chat's bridge, read-only, pre-approved
	// in the CLI, and Claude's own AskUserQuestion stays off (--tools "").
	c.exec.mu.Lock()
	args, listed := c.exec.args, c.exec.tools
	c.exec.mu.Unlock()
	tool := toolNamed(listed, "AskUserQuestion")
	if tool == nil {
		t.Fatalf("tools/list has no AskUserQuestion: %v", listed)
	}
	if ann, _ := tool["annotations"].(map[string]any); ann == nil || ann["readOnlyHint"] != true {
		t.Fatalf("AskUserQuestion annotations = %v", tool["annotations"])
	}
	if !slices.Contains(args, "mcp__amadeus__AskUserQuestion") {
		t.Fatalf("--allowedTools lacks the bridge tool: %v", args)
	}
	if i := slices.Index(args, "--tools"); i < 0 || args[i+1] != "" {
		t.Fatalf("built-in tools not off: %v", args)
	}

	// Listed like a pending approval, as a question.
	if got := c.awaiting(); got.Count != 1 || !slices.Equal(got.Kinds, []string{approvalKindQuestion}) {
		t.Fatalf("awaiting = %+v", got)
	}
	// A decision is not an answer; a bad answer is refused; neither ends it.
	if code, _ := c.post("/v1/harness/approvals/"+asked.ApprovalID, `{"decision":"once"}`); code != http.StatusBadRequest {
		t.Fatalf("decision on a question = %d", code)
	}
	for _, bad := range []string{
		`{"answers":{"Hangi veritabanı?":"SQLite (Önerilen)"}}`,
		`{"answers":{"Hangi veritabanı?":"Postgres","Hangi testler?":"Birim"}}`,
		`{"answers":{"Hangi veritabanı?":"Postgres","Hangi testler?":["Birim"],"Başka?":"x"}}`,
		`{"answers":{"Hangi veritabanı?":"Postgres","Hangi testler?":["Birim"]},"dismissed":true}`,
		`{}`, `{"dismissed":false}`, `{"decision":"once"}`,
	} {
		if code, out := c.post("/v1/harness/approvals/"+asked.ApprovalID+"/answer", bad); code != http.StatusBadRequest {
			t.Fatalf("answer %s = %d %v", bad, code, out)
		}
	}
	// A message given to the running turn goes to the CLI as it does today;
	// it neither answers nor closes the question.
	if code, out := c.post("/v1/chat/turns/"+c.turnID+"/input", `{"client_message_id":"q1","prompt":"bu arada şunu da düşün"}`); code != http.StatusAccepted {
		t.Fatalf("mid-turn input = %d %v", code, out)
	}
	select {
	case got := <-c.exec.port.delivered:
		if len(got) != 1 || got[0].Text != "bu arada şunu da düşün" {
			t.Fatalf("delivered %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("mid-turn message not delivered")
	}
	if got := c.awaiting(); got.Count != 1 {
		t.Fatalf("the message touched the question: %+v", got)
	}

	code, out := c.post("/v1/harness/approvals/"+asked.ApprovalID+"/answer",
		`{"answers":{"Hangi veritabanı?":"Postgres","Hangi testler?":["Birim","Kendi metnim"]}}`)
	if code != http.StatusOK || out["decision"] != questionAnswered {
		t.Fatalf("answer = %d %v", code, out)
	}
	decided := c.next(string(sessionlog.ApprovalDecided))
	if decided.ApprovalID != asked.ApprovalID || decided.Decision != questionAnswered || decided.Answers["Hangi veritabanı?"] != "Postgres" {
		t.Fatalf("decided = %+v", decided)
	}
	result := c.next("tool_result")
	const want = `{"answers":{"Hangi testler?":["Birim","Kendi metnim"],"Hangi veritabanı?":"Postgres"}}`
	if result.CallID != questionToolUseID || result.IsError || result.Output != want {
		t.Fatalf("tool_result = %+v", result)
	}
	c.next("done")
	if code, _ := c.post("/v1/harness/approvals/"+asked.ApprovalID+"/answer", `{"dismissed":true}`); code != http.StatusNotFound {
		t.Fatalf("second answer = %d", code)
	}

	// Replay gives the card and its answer again, in order.
	res, err := http.Get(c.srv.URL + "/v1/chat/turns/" + c.turnID + "/events?after=0")
	if err != nil {
		t.Fatal(err)
	}
	replayed := decodeNDJSONReader(t, res.Body)
	res.Body.Close()
	ask, dec := -1, -1
	for i, e := range replayed {
		if e.Type == "approval_request" && e.Kind == approvalKindQuestion {
			ask = i
		}
		if e.Type == string(sessionlog.ApprovalDecided) && e.Decision == questionAnswered && e.Answers != nil {
			dec = i
		}
	}
	if ask < 0 || dec < ask {
		t.Fatalf("replay lacks the question or its answer: %v", chatEventTypes(replayed))
	}

	// The journal reads as a tool call with its answer and a decided card;
	// no new row type.
	flushJournal(t, c.journal)
	h := c.srv.Config.Handler
	_, items := getItems(t, h, "")
	var call, card *chatjournal.ItemData
	for _, d := range lastItem(items.Rows) {
		d := d
		switch d.Type {
		case chatjournal.TypeToolCall:
			call = &d
		case chatjournal.TypeApproval:
			card = &d
		}
	}
	if call == nil || call.Output != want || !strings.Contains(string(call.Input), "Hangi testler?") {
		t.Fatalf("journal tool call = %+v", call)
	}
	if card == nil || card.Decision != questionAnswered || card.Tool != "AskUserQuestion" {
		t.Fatalf("journal card = %+v", card)
	}
}

func decodeNDJSONReader(t *testing.T, r io.Reader) []router.StreamEvent {
	t.Helper()
	var out []router.StreamEvent
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var e router.StreamEvent
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Type != "" {
			out = append(out, e)
		}
	}
	return out
}

func TestChatStream_QuestionDismissedIsNotAnError(t *testing.T) {
	c := startQuestionChat(t)
	asked := c.next("approval_request")
	if code, out := c.post("/v1/harness/approvals/"+asked.ApprovalID+"/answer", `{"dismissed":true}`); code != http.StatusOK || out["decision"] != questionDismissed {
		t.Fatalf("dismiss = %d %v", code, out)
	}
	if decided := c.next(string(sessionlog.ApprovalDecided)); decided.Decision != questionDismissed || decided.Answers != nil {
		t.Fatalf("decided = %+v", decided)
	}
	result := c.next("tool_result")
	var body struct {
		Answers map[string]any `json:"answers"`
		Note    string         `json:"note"`
	}
	if result.IsError || json.Unmarshal([]byte(result.Output), &body) != nil || body.Answers == nil || len(body.Answers) != 0 || body.Note == "" {
		t.Fatalf("tool_result = %+v", result)
	}
	c.next("done")
}

// The answer body is one JSON object of exactly two shapes, read whole within
// its limit. Every refused body leaves the question waiting: the valid
// answer after them is still taken. No refusal quotes the question, an
// option, the answer or an unknown key back.
func TestChatStream_RefusedAnswerBodiesLeaveTheQuestionWaiting(t *testing.T) {
	c := startQuestionChat(t)
	asked := c.next("approval_request")
	path := "/v1/harness/approvals/" + asked.ApprovalID + "/answer"
	const valid = `{"answers":{"Hangi veritabanı?":"Postgres","Hangi testler?":["Birim"]}}`
	const secret = "gizli-cevap-metni"
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"second JSON value", valid + ` {"dismissed":true}`, http.StatusBadRequest},
		{"trailing bytes", valid + `x`, http.StatusBadRequest},
		{"trailing value after dismiss", `{"dismissed":true}true`, http.StatusBadRequest},
		{"too large", `{"answers":{"Hangi veritabanı?":"` + strings.Repeat("a", maxQuestionAnswerBody) + `"}}`, http.StatusRequestEntityTooLarge},
		{"array", `[` + valid + `]`, http.StatusBadRequest},
		{"null", `null`, http.StatusBadRequest},
		{"string", `"x"`, http.StatusBadRequest},
		{"empty", ``, http.StatusBadRequest},
		{"empty object", `{}`, http.StatusBadRequest},
		{"answers null", `{"answers":null}`, http.StatusBadRequest},
		{"answers null and dismissed", `{"answers":null,"dismissed":true}`, http.StatusBadRequest},
		{"answers and dismissed", `{"answers":{"Hangi veritabanı?":"Postgres","Hangi testler?":["Birim"]},"dismissed":true}`, http.StatusBadRequest},
		{"dismissed false alone", `{"dismissed":false}`, http.StatusBadRequest},
		{"dismissed null", `{"dismissed":null}`, http.StatusBadRequest},
		{"dismissed not a bool", `{"dismissed":"true"}`, http.StatusBadRequest},
		{"answers not an object", `{"answers":["Postgres"]}`, http.StatusBadRequest},
		{"unknown field", `{"answers":{"Hangi veritabanı?":"Postgres","Hangi testler?":["Birim"]},"` + secret + `":1}`, http.StatusBadRequest},
		{"key in another case", `{"Answers":{"Hangi veritabanı?":"Postgres","Hangi testler?":["Birim"]}}`, http.StatusBadRequest},
		{"dismissed in another case", `{"Dismissed":true}`, http.StatusBadRequest},
		{"unknown question key", `{"answers":{"Hangi veritabanı?":"Postgres","Hangi testler?":["Birim"],"` + secret + `?":"x"}}`, http.StatusBadRequest},
		{"unanswered question", `{"answers":{"Hangi veritabanı?":"` + secret + `"}}`, http.StatusBadRequest},
		{"answer too long", `{"answers":{"Hangi veritabanı?":"` + secret + strings.Repeat("ç", 2000) + `","Hangi testler?":["Birim"]}}`, http.StatusBadRequest},
		{"list for single", `{"answers":{"Hangi veritabanı?":["Postgres","` + secret + `"],"Hangi testler?":["Birim"]}}`, http.StatusBadRequest},
		{"repeat in multi", `{"answers":{"Hangi veritabanı?":"Postgres","Hangi testler?":["` + secret + `","` + secret + `"]}}`, http.StatusBadRequest},
	} {
		code, raw := c.postRaw(path, tc.body)
		if code != tc.status {
			t.Errorf("%s: status %d, want %d (%s)", tc.name, code, tc.status, raw)
		}
		for _, leak := range []string{secret, "Hangi veritabanı", "Hangi testler", "Postgres", "SQLite", "Birim", "Uçtan uca"} {
			if strings.Contains(raw, leak) {
				t.Errorf("%s: response quotes %q: %s", tc.name, leak, raw)
			}
		}
	}
	if got := c.awaiting(); got.Count != 1 {
		t.Fatalf("a refused body consumed the question: %+v", got)
	}
	if code, out := c.post(path, `{"answers":{"Hangi veritabanı?":"Postgres","Hangi testler?":["Birim"]},"dismissed":false}`); code != http.StatusOK || out["decision"] != questionAnswered {
		t.Fatalf("valid answer after refusals = %d %v", code, out)
	}
	if result := c.next("tool_result"); result.IsError || !strings.Contains(result.Output, "Postgres") {
		t.Fatalf("tool_result = %+v", result)
	}
	c.next("done")
}

// The CLI letting go of the call withdraws the question as it withdraws an
// approval (H2.9b-0): the card closes as canceled while the turn goes on, and
// a late answer finds nothing.
func TestChatStream_AbandonedQuestionIsWithdrawn(t *testing.T) {
	c := startQuestionChat(t)
	asked := c.next("approval_request")
	close(c.exec.drop)
	decided := c.next(string(sessionlog.ApprovalDecided))
	if decided.ApprovalID != asked.ApprovalID || decided.Decision != approvalCanceledDecision {
		t.Fatalf("closure = %+v", decided)
	}
	if code, _ := c.post("/v1/harness/approvals/"+asked.ApprovalID+"/answer", `{"dismissed":true}`); code != http.StatusNotFound {
		t.Fatalf("late answer = %d", code)
	}
	if got := c.awaiting(); got.Count != 0 {
		t.Fatalf("withdrawn question still listed: %+v", got)
	}
	close(c.exec.finish)
	c.next("done")
}

// bridgeQuestion wires chatQuestioner to a broker as prepareChatBridge does
// (the card, and the withdrawal of a dropped call) and serves the answer
// endpoint, so the turn's end can be timed against an answer exactly.
type bridgeQuestion struct {
	broker  *approval.Broker
	answer  *httptest.Server
	events  chan router.StreamEvent
	stop    context.CancelFunc
	asked   chan approval.Request
	result  chan error
	approve string
}

func startBridgeQuestion(t *testing.T) *bridgeQuestion {
	t.Helper()
	b := approval.NewBroker()
	q := &bridgeQuestion{broker: b, events: make(chan router.StreamEvent, 16), asked: make(chan approval.Request, 1), result: make(chan error, 1)}
	mux := http.NewServeMux()
	deps := &HarnessDeps{Broker: b}
	mux.HandleFunc("/v1/harness/approvals/{approval_id}/answer", func(w http.ResponseWriter, r *http.Request) {
		handleHarnessQuestionAnswer(w, r, deps)
	})
	q.answer = httptest.NewServer(mux)
	t.Cleanup(q.answer.Close)
	sink := func(ev router.StreamEvent) { q.events <- ev }
	t.Cleanup(b.AttachWithWithdrawals("sess-q", func(r approval.Request) { q.asked <- r; sink(approvalEvent(r)) },
		func(r approval.Request) { sink(approvalWithdrawnEvent(r)) }))
	turnCtx, stop := context.WithCancel(context.Background())
	q.stop = stop
	t.Cleanup(stop)
	questions, err := tools.ParseQuestions(json.RawMessage(questionInput))
	if err != nil {
		t.Fatal(err)
	}
	ask := chatQuestioner(turnCtx, b, "sess-q", sink)
	go func() {
		_, err := ask.AskQuestions(context.Background(), questionToolUseID, questions)
		q.result <- err
	}()
	q.approve = (<-q.asked).ID
	return q
}

func (q *bridgeQuestion) postAnswer(t *testing.T) int {
	t.Helper()
	res, err := http.Post(q.answer.URL+"/v1/harness/approvals/"+q.approve+"/answer", "application/json",
		strings.NewReader(`{"answers":{"Hangi veritabanı?":"Postgres","Hangi testler?":["Birim"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

// closures drains what the stream got and returns the decisions of the
// question's approval.decided events.
func (q *bridgeQuestion) closures() []string {
	var out []string
	for {
		select {
		case ev := <-q.events:
			if ev.Type == string(sessionlog.ApprovalDecided) && ev.ApprovalID == q.approve {
				out = append(out, ev.Decision)
			}
		default:
			return out
		}
	}
}

// The bridge's question, answered and then the turn ends before the answer
// is handed to the CLI: 200, and the card closes once, as answered.
func TestChatQuestionAnsweredThenTurnEnds(t *testing.T) {
	q := startBridgeQuestion(t)
	hook := func() { q.stop() }
	testHookQuestionReplied.Store(&hook)
	defer testHookQuestionReplied.Store(nil)
	if code := q.postAnswer(t); code != http.StatusOK {
		t.Fatalf("answer = %d", code)
	}
	if err := <-q.result; !errors.Is(err, context.Canceled) {
		t.Fatalf("questioner = %v", err)
	}
	if got := q.closures(); len(got) != 1 || got[0] != questionAnswered {
		t.Fatalf("closures %v", got)
	}
}

// The turn ends first, the answer comes after: 404, and the card closes once,
// withdrawn.
func TestChatQuestionTurnEndsThenAnswered(t *testing.T) {
	q := startBridgeQuestion(t)
	q.stop()
	if err := <-q.result; !errors.Is(err, context.Canceled) {
		t.Fatalf("questioner = %v", err)
	}
	if code := q.postAnswer(t); code != http.StatusNotFound {
		t.Fatalf("answer = %d", code)
	}
	if got := q.closures(); len(got) != 1 || got[0] != approvalCanceledDecision {
		t.Fatalf("closures %v", got)
	}
}

// Only the Claude main chat registers the tool. A Codex main chat's bridge,
// and a queued (room, task, routine) turn's bridge, list exactly what they
// listed before.
func TestAskUserQuestionOnlyOnTheClaudeMainChat(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	t.Cleanup(func() { _ = f.events.Close() })
	list := func(args []string) []map[string]any {
		url, err := harnessMCPURL(args)
		if err != nil {
			t.Fatal(err)
		}
		return mcpToolList(t, url)
	}
	for _, brand := range []string{"claude", "codex"} {
		req := engine.Request{SessionID: "chat-" + brand, AgentID: "brand:" + brand, WorkDir: t.TempDir()}
		args, _, cleanup, err := prepareChatBridge(context.Background(), f.deps, req, brand, false, false, "", nil, func(router.StreamEvent) {})
		if err != nil {
			t.Fatalf("%s: %v", brand, err)
		}
		has := toolNamed(list(args), "AskUserQuestion") != nil
		cleanup()
		if has != (brand == "claude") {
			t.Fatalf("%s main chat has AskUserQuestion = %v", brand, has)
		}
	}
	for _, brand := range []string{"claude", "codex"} {
		args, _, cleanup, err := startHarnessBridge(context.Background(), f.deps.Engine, engine.Request{SessionID: "queued-" + brand, AgentID: "brand:" + brand, WorkDir: t.TempDir()}, brand)
		if err != nil {
			t.Fatalf("%s: %v", brand, err)
		}
		listed := list(args)
		cleanup()
		if toolNamed(listed, "AskUserQuestion") != nil {
			t.Fatalf("queued %s turn has AskUserQuestion", brand)
		}
		if brand == "claude" && slices.Contains(args, "mcp__amadeus__AskUserQuestion") {
			t.Fatalf("queued claude turn pre-approves AskUserQuestion: %v", args)
		}
	}
}
