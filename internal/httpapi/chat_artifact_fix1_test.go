package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/chatjournal"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// H7.3d-1 fix round 1.

// askRules are the person's ask rules for the tools whose arguments are shown
// in their place (tools.ShownInputTool).
func askRules(t *testing.T) *approval.RuleSet {
	t.Helper()
	path := filepath.Join(t.TempDir(), approval.RulesFileName)
	if err := os.WriteFile(path, []byte(`{"version":1,"rules":[
		{"id":"sor-artifact","tool":"Artifact","decision":"ask","reason":"önce sor"},
		{"id":"sor-bildirim","tool":"NotifyUser","decision":"ask","reason":"önce sor"},
		{"id":"sor-dosya","tool":"SendFileToUser","decision":"ask","reason":"önce sor"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return approval.NewRuleSet(path, nil)
}

// Finding 1: under an ask rule the card, the stream, the journal and the list
// of what waits carry what the tool shows of its arguments; the approved call
// runs on the arguments as the model wrote them.
func TestAskedCallShowsItsMaskedInputNative(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	f := newNativeChatFixture(t, WithChatJournal(cj))
	withPlanStore(t, f)
	f.deps.Engine.Rules = askRules(t)
	writeSendFile(t, filepath.Join(f.workDir, "a.txt"), "a")
	page := artifactPage(4 << 10)
	const secret = "password=hunter2x"
	f.llm.queue(
		sseTools(llmCall{"c_a", tools.ToolArtifact, artifactArgs(t, map[string]any{"html": page})}),
		sseTools(llmCall{"c_n", tools.ToolNotifyUser, toolInput(t, map[string]any{"message": "bitti " + secret})}),
		sseTools(llmCall{"c_f", tools.ToolSendFileToUser, sendFileArgs(t, "not "+secret, "a.txt")}),
		sseText("bitti"))
	s := f.start(t, map[string]any{"approval_mode": "full_auto", "conversation_id": "c1"})
	for _, want := range []struct{ rule, summary string }{
		{"sor-artifact", "Artifact: Haftalık rapor (" + tools.FileSizeText(int64(len(page))) + ")"}, {"sor-bildirim", "Bildirim: bitti"}, {"sor-dosya", "Dosya: a.txt"},
	} {
		card := s.next(t)
		for card.Type != "approval_request" {
			card = s.next(t)
		}
		if !strings.Contains(card.Summary, want.rule) || !strings.Contains(card.Summary, want.summary) || len(card.Input) == 0 {
			t.Errorf("card summary %.300q, input %.200s; want %q", card.Summary, card.Input, want.summary)
		}
		waiting := f.do(t, http.MethodGet, "/v1/harness/sessions?state=pending", "").Body.String()
		if !strings.Contains(waiting, card.ApprovalID) || strings.Contains(waiting, artifactMark) || strings.Contains(waiting, "hunter2x") {
			t.Errorf("the list of what waits: %.300s", waiting)
		}
		f.decide(t, card.ApprovalID, "once")
	}
	s.rest(t)
	results := resultsByCall(s.events)
	for _, id := range []string{"c_a", "c_n", "c_f"} {
		if results[id].IsError {
			t.Fatalf("%s: %+v", id, results[id].StreamEvent)
		}
	}
	checkStoredPage(t, f.attachments, eventsOfTypeTurn(s.events, "user_artifact")[0].AttachmentID, page)
	_, rows := journalArtifactItems(t, f.router, cj)
	raw, _ := json.Marshal(s.events)
	for _, hidden := range []string{artifactMark, "hunter2x"} {
		if strings.Contains(string(raw), hidden) {
			t.Errorf("%s is on the stream", hidden)
		}
		if strings.Contains(rows, hidden) {
			t.Errorf("%s is in the journal", hidden)
		}
	}
}

func checkStoredPage(t *testing.T, store *AttachmentStore, id, page string) {
	t.Helper()
	a, err := store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(a.Path); err != nil || string(data) != page {
		t.Fatalf("stored %d bytes of %d (%v)", len(data), len(page), err)
	}
}

func TestAskedArtifactShowsItsMaskedInputOnTheBridge(t *testing.T) {
	// Short enough for the journal to keep whole.
	page := artifactPage(0)
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			cj, _ := openTestChatJournal(t, chatjournal.Options{})
			f, store := sendFileBridge(t, WithChatJournal(cj))
			f.deps.Engine.Rules = askRules(t)
			f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": page})}}})
			s := f.start(t, map[string]any{"brand": brand, "approval_mode": "full_auto", "conversation_id": "c1"})
			card := s.until(t, "approval_request")
			if !strings.Contains(card.Summary, "Artifact: Haftalık rapor (") || !strings.Contains(string(card.Input), `"bytes":`) {
				t.Errorf("card summary %.300q, input %.200s", card.Summary, card.Input)
			}
			if waiting := doRequest(t, f.h, http.MethodGet, "/v1/harness/sessions?state=pending", "", nil).Body.String(); !strings.Contains(waiting, card.ApprovalID) || strings.Contains(waiting, artifactMark) {
				t.Errorf("the list of what waits: %.300s", waiting)
			}
			f.decide(t, card.ApprovalID, "once")
			events := s.rest(t)
			artifactID(t, resultOf(t, events, 1).Output, 1)
			checkStoredPage(t, store, eventsOf(events, "user_artifact")[0].AttachmentID, page)
			_, rows := journalArtifactItems(t, testRouter(t, &fakeExecutor{}), cj)
			if raw, _ := json.Marshal(events); strings.Contains(string(raw), artifactMark) {
				t.Error("the page is on the stream")
			}
			if strings.Contains(rows, artifactMark) {
				t.Error("the page is in the journal")
			}
		})
	}
}

func reopenStore(t *testing.T, s *AttachmentStore) *AttachmentStore {
	t.Helper()
	again, err := NewAttachmentStore(s.Dir())
	if err != nil {
		t.Fatal(err)
	}
	return again
}

func releaseAll(t *testing.T, s *AttachmentStore, ids ...string) {
	t.Helper()
	if err := s.Release(ids); err != nil {
		t.Fatal(err)
	}
}

// Finding 2: a version's number is not given again when its file goes, the
// gateway started again in between or not, and an artifact whose files are all
// gone goes on from where it was.
func TestArtifactNumberIsNeverGivenTwice(t *testing.T) {
	store := artifactStore(t)
	first := importArtifact(t, store, "", "c1", "s1")
	id := first.Sent.Artifact.ID
	next := func(want int) Attachment {
		t.Helper()
		a := importArtifact(t, store, id, "c1", "s1")
		if a.Sent.Artifact.ID != id || a.Sent.Artifact.Version != want {
			t.Fatalf("%+v, want version %d", a.Sent.Artifact, want)
		}
		return a
	}
	second := next(2)
	releaseAll(t, store, second.ID)
	third := next(3)
	releaseAll(t, store, third.ID)
	store = reopenStore(t, store)
	fourth := next(4)
	releaseAll(t, store, first.ID, fourth.ID)
	if n := storedAttachments(t, store); n != 0 {
		t.Fatalf("stored %d", n)
	}
	next(5)
	store = reopenStore(t, store)
	// Still its own chat's alone.
	if err := store.CheckArtifact(id, "c2", "s2"); !errors.Is(err, tools.ErrArtifactUnknown) {
		t.Fatalf("another chat: %v", err)
	}
	next(6)
}

// The record and the files are brought into step when the store opens: a
// record that is missing, behind or unreadable is made again from the files.
func TestArtifactRecordIsRebuiltFromItsFiles(t *testing.T) {
	store := artifactStore(t)
	id := importArtifact(t, store, "", "c1", "s1").Sent.Artifact.ID
	importArtifact(t, store, id, "c1", "s1")
	record := filepath.Join(store.Dir(), ".artifacts", id+".json")
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	store = reopenStore(t, store)
	if _, err := os.Stat(record); err != nil {
		t.Fatalf("the record was not written again: %v", err)
	}
	if v := importArtifact(t, store, id, "c1", "s1").Sent.Artifact.Version; v != 3 {
		t.Fatalf("version %d", v)
	}
	plantArtifact(t, store, id, 7, "c1")
	store = reopenStore(t, store)
	if v := importArtifact(t, store, id, "c1", "s1").Sent.Artifact.Version; v != 8 {
		t.Fatalf("version %d", v)
	}
	// Which numbers were given is no longer known: it takes no more of them.
	writeSendFile(t, record, "{bozuk")
	store = reopenStore(t, store)
	if err := store.CheckArtifact(id, "c1", "s1"); !errors.Is(err, tools.ErrArtifactVersions) {
		t.Fatalf("an unreadable record: %v", err)
	}
}

// The records are kept by the 90 day rule as the files are, counted from the
// last time a version was made or opened.
func TestArtifactRecordsExpire(t *testing.T) {
	store, now, _ := sentStore(t)
	records := func() int {
		entries, _ := os.ReadDir(filepath.Join(store.Dir(), ".artifacts"))
		return len(entries)
	}
	clean := func() {
		t.Helper()
		if err := store.CleanupExpired(*now); err != nil {
			t.Fatal(err)
		}
	}
	gone, opened := importArtifact(t, store, "", "c1", "s1"), importArtifact(t, store, "", "c1", "s1")
	releaseAll(t, store, gone.ID)
	*now = now.Add(30 * 24 * time.Hour)
	if err := store.touchSent(opened.ID); err != nil {
		t.Fatal(err)
	}
	releaseAll(t, store, opened.ID)
	clean()
	if n := records(); n != 2 {
		t.Fatalf("records %d", n)
	}
	*now = now.Add(sentFileRetention - 30*24*time.Hour)
	clean()
	if err := store.CheckArtifact(gone.Sent.Artifact.ID, "c1", "s1"); !errors.Is(err, tools.ErrArtifactUnknown) || records() != 1 {
		t.Fatalf("%v, records %d", err, records())
	}
	if err := store.CheckArtifact(opened.Sent.Artifact.ID, "c1", "s1"); err != nil {
		t.Fatalf("opened 60 days ago: %v", err)
	}
	*now = now.Add(30 * 24 * time.Hour)
	clean()
	if n := records(); n != 0 {
		t.Fatalf("records %d", n)
	}
}

// Finding 3: two updates of one artifact at once (the bridge's HTTP server
// runs them so): the second cannot be published while the first stands between
// its storing and its publishing.
func TestArtifactUpdatesArePublishedInOrder(t *testing.T) {
	store := artifactStore(t)
	id := importArtifact(t, store, "", "c1", "s1").Sent.Artifact.ID
	wd, err := tools.NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deps := &HarnessDeps{}
	var mu sync.Mutex
	var versions []int
	outlet := &turnOutlet{}
	outlet.open(func(ev router.StreamEvent) {
		mu.Lock()
		defer mu.Unlock()
		versions = append(versions, ev.Version)
	})
	stored, goOn := make(chan struct{}), make(chan struct{})
	// Each call through a tool of its own: the order is the chat's, not a tool's.
	update := func(hold bool) chan tools.Result {
		host := chatArtifactHost(deps, store, "s1", "c1", outlet, true)
		if publish := host.Publish; hold {
			host.Publish = func(ctx context.Context, a tools.Artifact) error {
				close(stored)
				<-goOn
				return publish(ctx, a)
			}
		}
		done := make(chan tools.Result, 1)
		go func() {
			done <- tools.NewArtifact(wd, host).Execute(context.Background(),
				json.RawMessage(artifactArgs(t, map[string]any{"action": "update", "artifact_id": id, "html": "<p>a</p>"})))
		}()
		return done
	}
	first := update(true)
	<-stored
	second := update(false)
	// Until the second waits for the first, or has passed it.
	for deadline := time.Now().Add(5 * time.Second); len(second) == 0 && deps.artifactOrder.waiting("s1") < 2; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the second call neither waits nor ends")
		}
	}
	close(goOn)
	for _, done := range []chan tools.Result{first, second} {
		if res := <-done; res.IsError {
			t.Fatalf("%+v", res)
		}
	}
	if !slices.Equal(versions, []int{2, 3}) {
		t.Fatalf("published in the order %v", versions)
	}
	if n := deps.artifactOrder.waiting("s1"); n != 0 {
		t.Fatalf("%d left holding the chat's order", n)
	}
}

// Fix round 2: a call waiting for the chat's order gives up with its context.
// It stores nothing, takes no number and counts toward neither bound.
func TestArtifactWaitForOrderIsCancellable(t *testing.T) {
	store := artifactStore(t)
	id := importArtifact(t, store, "", "c1", "s1").Sent.Artifact.ID
	wd, err := tools.NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deps := &HarnessDeps{}
	var mu sync.Mutex
	var versions []int
	outlet := &turnOutlet{}
	outlet.open(func(ev router.StreamEvent) {
		mu.Lock()
		defer mu.Unlock()
		versions = append(versions, ev.Version)
	})
	newTool := func() tools.Tool {
		return tools.NewArtifact(wd, chatArtifactHost(deps, store, "s1", "c1", outlet, true))
	}
	update := json.RawMessage(artifactArgs(t, map[string]any{"action": "update", "artifact_id": id, "html": "<p>a</p>"}))
	publish := json.RawMessage(artifactArgs(t, map[string]any{"html": "<p>b</p>"}))

	stored, goOn := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(goOn) })
	defer letGo()
	host := chatArtifactHost(deps, store, "s1", "c1", outlet, true)
	send := host.Publish
	host.Publish = func(ctx context.Context, a tools.Artifact) error {
		close(stored)
		<-goOn
		return send(ctx, a)
	}
	first := make(chan tools.Result, 1)
	go func() { first <- tools.NewArtifact(wd, host).Execute(context.Background(), update) }()
	<-stored

	cancelled := newTool()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	second := make(chan tools.Result, 1)
	go func() { second <- cancelled.Execute(ctx, publish) }()
	for len(second) == 0 && deps.artifactOrder.waiting("s1") < 2 {
		runtime.Gosched()
	}
	cancel()
	select {
	case res := <-second:
		if !res.IsError || !strings.Contains(res.Output, context.Canceled.Error()) {
			t.Fatalf("the cancelled call: %+v", res)
		}
	case <-time.After(5 * time.Second): // a watchdog, not a wait
		t.Fatal("the cancelled call still waits for the first")
	}
	if n := deps.artifactOrder.waiting("s1"); n != 1 {
		t.Fatalf("%d hold or wait for the chat's order, want the first alone", n)
	}

	letGo()
	if res := <-first; res.IsError {
		t.Fatalf("the first call: %+v", res)
	}
	if n := deps.artifactOrder.waiting("s1"); n != 0 {
		t.Fatalf("%d left holding the chat's order", n)
	}
	if records, err := os.ReadDir(filepath.Join(store.Dir(), ".artifacts")); err != nil || len(records) != 1 {
		t.Fatalf("records %d (%v)", len(records), err)
	}
	if n := storedAttachments(t, store); n != 2 || !slices.Equal(versions, []int{2}) {
		t.Fatalf("stored %d, published %v", n, versions)
	}

	// The cancelled call's tool still has its whole turn, and the chat its
	// whole hour but for the first call's one.
	tool, inTurn := cancelled, 0
	for i := range tools.ArtifactHourMax - 1 {
		if inTurn == tools.ArtifactTurnMax {
			tool, inTurn = newTool(), 0
		}
		if res := tool.Execute(t.Context(), update); res.IsError {
			t.Fatalf("call %d after the cancelled one: %+v", i+1, res)
		}
		inTurn++
	}
}

// A card is never waited for while the chat's order is held: another call of
// the chat goes while one waits for the person.
func TestArtifactCardHoldsNoOrder(t *testing.T) {
	store := artifactStore(t)
	wd, err := tools.NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outlet := &turnOutlet{}
	outlet.open(func(router.StreamEvent) {})
	host := chatArtifactHost(&HarnessDeps{}, store, "s1", "c1", outlet, true)
	asked, answer := make(chan struct{}), make(chan struct{})
	host.Confirm = func(context.Context, tools.Call, string) (bool, string) {
		close(asked)
		<-answer
		return true, ""
	}
	tool := tools.NewArtifact(wd, host)
	waiting := make(chan tools.Result, 1)
	go func() {
		waiting <- tool.Execute(context.Background(), json.RawMessage(artifactArgs(t, map[string]any{"html": "-----BEGIN PRIVATE " + "KEY-----"})))
	}()
	<-asked
	if res := tool.Execute(t.Context(), json.RawMessage(artifactArgs(t, map[string]any{"html": "<p>a</p>"}))); res.IsError {
		t.Fatalf("while a card is open: %+v", res)
	}
	close(answer)
	if res := <-waiting; res.IsError {
		t.Fatalf("after the card: %+v", res)
	}
}

// Finding 4: the sent files are bounded in number as well, plain ones and
// versions alike, the ones opened longest ago going first; so are the records
// of artifacts that have no file left.
func TestSentFilesCountIsBounded(t *testing.T) {
	if sentFilesMaxCount != 20_000 {
		t.Fatalf("bound %d", sentFilesMaxCount)
	}
	store, now, others := sentStore(t)
	store.sentMaxFiles = 3
	var ids []string
	step := func(id string) {
		ids = append(ids, id)
		*now = now.Add(2 * time.Hour)
	}
	step(importSent(t, store, "a.txt", "a"))
	old := importArtifact(t, store, "", "c1", "s1")
	step(old.ID)
	step(importSent(t, store, "b.txt", "b"))
	if err := store.touchSent(ids[0]); err != nil {
		t.Fatal(err)
	}
	step(importArtifact(t, store, "", "c1", "s1").ID)
	for i, want := range []bool{true, false, true, true} {
		if _, err := store.Get(ids[i]); (err == nil) != want {
			t.Errorf("file %d: %v, want it kept: %v", i, err, want)
		}
	}
	// Its file made room; the artifact itself goes on.
	if err := store.CheckArtifact(old.Sent.Artifact.ID, "c1", "s1"); err != nil {
		t.Error(err)
	}
	for range 6 {
		step(importArtifact(t, store, "", "c1", "s1").ID)
	}
	if err := store.CleanupExpired(*now); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(store.Dir(), ".artifacts"))
	if err != nil || len(entries) != 3 {
		t.Errorf("records %d (%v)", len(entries), err)
	}
	if err := store.CheckArtifact(old.Sent.Artifact.ID, "c1", "s1"); !errors.Is(err, tools.ErrArtifactUnknown) {
		t.Errorf("the oldest record: %v", err)
	}
	others()
}

// The store's directory is read when it opens and in the hourly cleanup, not
// by a call: a check and a new version work where it cannot be listed.
func TestArtifactCallDoesNotListTheStore(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root lists any directory")
	}
	store := artifactStore(t)
	id := importArtifact(t, store, "", "c1", "s1").Sent.Artifact.ID
	store = reopenStore(t, store)
	if err := os.Chmod(store.Dir(), 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(store.Dir(), 0o700) })
	if err := store.CheckArtifact(id, "c1", "s1"); err != nil {
		t.Fatal(err)
	}
	if v := importArtifact(t, store, id, "c1", "s1").Sent.Artifact.Version; v != 2 {
		t.Fatalf("version %d", v)
	}
}

// A call kept on disk for after a restart keeps its arguments there, for the
// resume to run; the list of what waits shows what the tool does.
func TestPendingListShowsMaskedInput(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	t.Cleanup(func() { _ = f.events.Close() })
	input := json.RawMessage(artifactArgs(t, map[string]any{"html": artifactPage(0)}))
	if err := f.deps.Pending.Save(pending.Session{SessionID: "s-1", ApprovalID: "ap-1", PendingCall: tools.Call{ID: "c", Name: tools.ToolArtifact, Input: input},
		Request: approval.Request{Tool: tools.ToolArtifact}, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	list := f.do(t, http.MethodGet, "/v1/harness/sessions?state=pending", "").Body.String()
	if !strings.Contains(list, "ap-1") || strings.Contains(list, artifactMark) || !strings.Contains(list, `"bytes":`) {
		t.Fatalf("list %.400s", list)
	}
	kept, err := f.deps.Pending.List()
	if err != nil || len(kept) != 1 || !strings.Contains(string(kept[0].PendingCall.Input), artifactMark) {
		t.Fatalf("kept %+v (%v)", kept, err)
	}
}
