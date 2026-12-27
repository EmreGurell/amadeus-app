package harness

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// skillLoad is one Skill call and its body result.
func skillLoad(id, name, body string) []Message {
	return []Message{
		{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall(id, tools.ToolSkill, `{"skill":"`+name+`"}`)}},
		{Role: RoleTool, ToolCallID: id, ToolName: tools.ToolSkill, Content: tools.SkillHeader(name) + "\n" + body},
	}
}

func readCall(id string, size int) []Message {
	return []Message{
		{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall(id, "Read", `{}`)}},
		{Role: RoleTool, ToolCallID: id, ToolName: "Read", Content: strings.Repeat("r", size)},
	}
}

// skillConversation: skill A loaded twice, skill B once, reads in between;
// the model has seen every result (it ends with the assistant).
func skillConversation() []Message {
	msgs := []Message{{Role: RoleUser, Content: "başla"}}
	msgs = append(msgs, skillLoad("a1", "alpha", "eski "+strings.Repeat("A", 3000))...) // 1, 2
	msgs = append(msgs, readCall("r1", 3000)...)                                        // 3, 4
	msgs = append(msgs, skillLoad("a2", "alpha", "yeni "+strings.Repeat("A", 3000))...) // 5, 6
	msgs = append(msgs, skillLoad("b1", "beta", strings.Repeat("B", 3000))...)          // 7, 8
	msgs = append(msgs, readCall("r2", 3000)...)                                        // 9, 10
	return append(msgs, Message{Role: RoleAssistant, Content: "tamam"})
}

// Pruning keeps each skill's newest load and prunes the older load of the
// same skill, into a placeholder that names the skill to reload.
func TestPruneKeepsTheNewestLoadOfEachSkill(t *testing.T) {
	msgs := skillConversation()
	orig := append([]Message(nil), msgs...)
	out, changed := pruneToolResults(msgs, 0, compactSkillKeepMaxTokens, mediaCost{})
	if !changed {
		t.Fatal("nothing pruned")
	}
	if !reflect.DeepEqual(msgs, orig) {
		t.Fatal("input was modified")
	}
	if out[6].Content != msgs[6].Content || out[8].Content != msgs[8].Content {
		t.Fatal("the newest load of a skill was pruned")
	}
	if want := prunedSkillPlaceholder("alpha"); out[2].Content != want {
		t.Fatalf("older load = %q, want %q", out[2].Content, want)
	}
	if !strings.Contains(out[2].Content, "Skill ile yeniden yükle: alpha") || !strings.HasPrefix(out[2].Content, prunedToolResultPrefix) {
		t.Fatalf("placeholder = %q", out[2].Content)
	}
	if _, ok := tools.LoadedSkillName(out[2].Content); ok {
		t.Fatal("a pruned body still reads as a loaded one")
	}
	for _, i := range []int{4, 10} {
		if !strings.HasPrefix(out[i].Content, prunedToolResultPrefix) || strings.Contains(out[i].Content, "skill") {
			t.Fatalf("read %d = %.80q, want an ordinary placeholder", i, out[i].Content)
		}
	}
	if err := validConversation(out, false); err != nil {
		t.Fatal(err)
	}
	again, changedAgain := pruneToolResults(out, 0, compactSkillKeepMaxTokens, mediaCost{})
	if changedAgain || !reflect.DeepEqual(again, out) {
		t.Fatal("second pruning changed the conversation")
	}
}

// Over the skill budget the oldest kept body goes first: only the newest
// skill's load fits, so alpha's newest load is pruned as well.
func TestPruneSkillBudgetDropsTheOldestFirst(t *testing.T) {
	msgs := skillConversation()
	budget := estimateMessage(msgs[8], mediaCost{}) // beta's body exactly
	out, _ := pruneToolResults(msgs, 0, budget, mediaCost{})
	if out[8].Content != msgs[8].Content {
		t.Fatal("the newest skill body within the budget was pruned")
	}
	if out[6].Content != prunedSkillPlaceholder("alpha") || out[2].Content != prunedSkillPlaceholder("alpha") {
		t.Fatalf("alpha loads = %q / %q, want placeholders", out[6].Content, out[2].Content)
	}
	// No budget at all (the last resort before a summary): every seen body goes.
	all, _ := pruneToolResults(msgs, 0, 0, mediaCost{})
	if all[8].Content != prunedSkillPlaceholder("beta") {
		t.Fatalf("beta with no budget = %.80q", all[8].Content)
	}
}

// A body the model has not seen yet is never pruned (the ordinary unseen
// rule), and it still counts as its skill's newest load.
func TestPruneLeavesAnUnseenSkillBody(t *testing.T) {
	msgs := skillConversation()
	msgs = msgs[:len(msgs)-1] // ends with read r2's result: r2 unseen
	msgs = append(msgs[:9:9], skillLoad("a3", "alpha", strings.Repeat("Z", 3000))...)
	out, _ := pruneToolResults(msgs, 0, compactSkillKeepMaxTokens, mediaCost{})
	if out[10].Content != msgs[10].Content {
		t.Fatal("an unseen skill body was pruned")
	}
	if out[6].Content != prunedSkillPlaceholder("alpha") {
		t.Fatalf("alpha's older load = %.80q", out[6].Content)
	}
}

// A failed Skill call or an "already loaded" answer is no body: ordinary
// pruning rules, ordinary placeholder.
func TestPruneTreatsSkillErrorsAsOrdinaryResults(t *testing.T) {
	msgs := []Message{
		{Role: RoleUser, Content: "x"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall("e", tools.ToolSkill, `{}`)}},
		{Role: RoleTool, ToolCallID: "e", ToolName: tools.ToolSkill, IsError: true, Content: tools.SkillHeader("x") + "\n" + strings.Repeat("e", 3000)},
		{Role: RoleAssistant, Content: "ok"},
	}
	out, _ := pruneToolResults(msgs, 0, compactSkillKeepMaxTokens, mediaCost{})
	if !strings.HasPrefix(out[2].Content, prunedToolResultPrefix) || strings.Contains(out[2].Content, "skill gövdesi") {
		t.Fatalf("error result = %.80q", out[2].Content)
	}
}

// After a summary the block names the skills loaded in the summarized part,
// on one line, without their bodies; the summary request is told not to copy
// them. A skill whose body the kept tail carries again is not named.
func TestSummaryRemindsLoadedSkills(t *testing.T) {
	reg, _ := bigRegistry(10, false)
	reg.Register(tools.NewSkill([]tools.SkillEntry{{Name: "alpha", Content: "A"}, {Name: "beta", Content: "B"}}))
	p := &ctxProvider{}
	l := newLoop(t, p, reg)
	msgs := []Message{{Role: RoleUser, Content: "başla"}}
	msgs = append(msgs, skillLoad("a1", "alpha", "ALFA-GÖVDE "+strings.Repeat("A", 2000))...)
	msgs = append(msgs, skillLoad("b1", "beta", "BETA-ESKİ "+strings.Repeat("B", 2000))...)
	stored := storedConversation(6, 2000, 200)
	msgs = append(msgs, stored[1:len(stored)-1]...)
	msgs = append(msgs, Message{Role: RoleAssistant, Content: "devam"}, Message{Role: RoleUser, Content: "beta'yı yeniden yükle"})
	msgs = append(msgs, skillLoad("b2", "beta", "BETA-YENİ")...)
	msgs = append(msgs, Message{Role: RoleAssistant, Content: "yükledim"})

	res, err := l.Compact(context.Background(), CompactRequest{SessionID: "s1", Messages: msgs}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Stage != "summary" {
		t.Fatalf("stage = %q", res.Stage)
	}
	block := res.Messages[0].Content
	if !strings.Contains(block, "Yüklü skill'ler: alpha; gövde gerekiyorsa Skill ile yeniden yükle.\n") {
		t.Fatalf("summary block lacks the reminder for alpha only:\n%s", block)
	}
	if strings.Contains(block, "ALFA-GÖVDE") || strings.Contains(block, "beta;") {
		t.Fatalf("summary block carries a body or a skill still in the tail:\n%s", block)
	}
	if res.Messages[len(res.Messages)-2].Content != tools.SkillHeader("beta")+"\nBETA-YENİ" {
		t.Fatal("the tail's skill body changed")
	}
	reqs, kinds := p.snapshot()
	var sawNote bool
	for i, k := range kinds {
		if k == "summary" {
			last := reqs[i].Messages[len(reqs[i].Messages)-1].Content
			sawNote = last == compactSummaryInstruction+compactSummarySkillNote
		}
	}
	if !sawNote {
		t.Fatal("the summary request was not told to leave skill bodies out")
	}
}

// No skill loaded: the summary block and the summary request are what they
// were before H2.9c.
func TestSummaryWithoutSkillsHasNoReminder(t *testing.T) {
	reg, _ := bigRegistry(10, false)
	p := &ctxProvider{}
	l := newLoop(t, p, reg)
	res, err := l.Compact(context.Background(), CompactRequest{SessionID: "s1", Messages: storedConversation(6, 2000, 200)}, nil)
	if err != nil || res.Stage != "summary" {
		t.Fatalf("compact = %+v, %v", res, err)
	}
	if strings.Contains(res.Messages[0].Content, "skill") {
		t.Fatalf("summary block mentions skills:\n%s", res.Messages[0].Content)
	}
	reqs, kinds := p.snapshot()
	for i, k := range kinds {
		if k == "summary" && reqs[i].Messages[len(reqs[i].Messages)-1].Content != compactSummaryInstruction {
			t.Fatal("summary instruction changed for a conversation without skills")
		}
	}
}

// A turn paused for approval resumes with a Skill call still queued behind
// the decided one: the rest of the turn runs it (no card), the model gets the
// body, and every request of the resumed run carries the same system prompt
// and tools - the paused state holds neither, the resuming Build supplies
// both.
func TestResumeRunsAQueuedSkillCall(t *testing.T) {
	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Write"})
	reg.Register(tools.NewSkill([]tools.SkillEntry{{Name: "alpha", Content: "ALFA"}}))
	gate := approval.NewGate(approval.AskerFunc(func(_ context.Context, req approval.Request) (approval.Decision, error) {
		t.Errorf("asked about %s", req.Tool)
		return approval.DecisionDeny, nil
	}))
	p := &snapshotProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("3", tools.ToolSkill, `{"skill":"ALPHA"}`)}},
		{StopReason: StopEndTurn, Content: "devam ettim"},
	}}
	system := "SYS\n\n" + tools.SkillCatalog([]tools.SkillEntry{{Name: "alpha"}})
	l := newLoop(t, p, reg, WithGate(gate), WithSystemPrompt(system))

	write := toolCall("1", "Write", `{"path":"a.txt","content":"x"}`)
	skill := toolCall("2", tools.ToolSkill, `{"skill":"alpha"}`)
	prior := []Message{
		{Role: RoleUser, Content: "yaz ve skill'i yükle"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{write, skill}},
	}
	stored, _ := MarshalMessages(prior)
	restored, _ := UnmarshalMessages(stored)
	res, err := l.Resume(context.Background(), ResumeRequest{
		RunRequest: RunRequest{SessionID: "s1", Messages: restored},
		Call:       write,
		Decision:   approval.DecisionOnce,
		Request:    approval.Classify(tools.Call{ID: "1", Name: "Write", Input: write.Input}),
		Remaining:  []ToolCall{skill},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.ToolCalls != 3 {
		t.Fatalf("tool calls = %d", res.ToolCalls)
	}
	got := p.reqs[0].Messages[3]
	if got.ToolName != tools.ToolSkill || got.Content != tools.SkillHeader("alpha")+"\nALFA" {
		t.Fatalf("queued Skill result = %+v", got)
	}
	for _, r := range p.reqs {
		if r.System != system {
			t.Fatalf("resumed request system = %q", r.System)
		}
	}
	assertPrefixStable(t, p.reqs)
}
