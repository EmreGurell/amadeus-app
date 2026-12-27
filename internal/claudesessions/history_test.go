package claudesessions

import (
	"encoding/json"
	"strings"
	"testing"

	"amadeus/internal/redact"
)

func equal(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestHistoryFollowsTheLastLeafOfABranchedFile(t *testing.T) {
	h := historyOf(t, jsonl(t,
		userLine("u1", "", "ilk"),
		assistantLine("a1", "u1", textBlock("yanıt")),
		userLine("u2", "a1", "eski dal"),
		assistantLine("a2", "u2", textBlock("eski dal yanıtı")),
		userLine("u3", "a1", "yeni dal"),
		assistantLine("a3", "u3", textBlock("yeni dal yanıtı")),
	))
	equal(t, texts(h.Items), "user:ilk", "text:yanıt", "user:yeni dal", "text:yeni dal yanıtı")
	if h.Model != "claude-test-1" || h.Workdir != "/work/proj" {
		t.Fatalf("model %q workdir %q", h.Model, h.Workdir)
	}
	seen := map[string]bool{}
	for _, it := range h.Items {
		if it.ID == "" || seen[it.ID] || len(it.ID) > 128 {
			t.Fatalf("bad or repeated id %q", it.ID)
		}
		seen[it.ID] = true
	}
}

func TestHistoryIdsAreStable(t *testing.T) {
	data := jsonl(t, userLine("u1", "", "a"), assistantLine("a1", "u1", textBlock("b")))
	a, b := historyOf(t, data), historyOf(t, data)
	if a.Items[0].ID != b.Items[0].ID || a.Items[1].ID != b.Items[1].ID {
		t.Fatal("ids changed between reads")
	}
}

func TestHistoryChainRunsThroughSystemAndAttachmentLines(t *testing.T) {
	h := historyOf(t, jsonl(t,
		userLine("u1", "", "soru"),
		m{"type": "attachment", "uuid": "at1", "parentUuid": "u1", "attachment": m{"type": "hook"}},
		m{"type": "system", "uuid": "sy1", "parentUuid": "at1", "subtype": "informational"},
		assistantLine("a1", "sy1", textBlock("cevap")),
		m{"type": "file-history-snapshot", "messageId": "x"},
		m{"type": "some-future-type", "uuid": "zz", "parentUuid": "a1"},
	))
	equal(t, texts(h.Items), "user:soru", "text:cevap")
	if h.SkippedLines != 0 {
		t.Fatalf("unknown line types are normal, not skipped: %d", h.SkippedLines)
	}
}

func TestHistoryCompaction(t *testing.T) {
	h := historyOf(t, jsonl(t,
		userLine("u1", "", "eski soru"),
		assistantLine("a1", "u1", textBlock("eski cevap")),
		m{"type": "system", "subtype": "compact_boundary", "uuid": "cb", "parentUuid": nil, "logicalParentUuid": "a1",
			"compactMetadata": m{"trigger": "auto", "preTokens": 150000}},
		userLine("sum", "cb", "Bu oturum özetlendi: ...", m{"isCompactSummary": true}),
		userLine("u2", "sum", "yeni soru"),
		assistantLine("a2", "u2", textBlock("yeni cevap")),
	))
	equal(t, texts(h.Items), "user:eski soru", "text:eski cevap", "compact", "user:yeni soru", "text:yeni cevap")
	var in map[string]any
	if err := json.Unmarshal(h.Items[2].Input, &in); err != nil || in["compact_trigger"] != "auto" || in["pre_tokens"].(float64) != 150000 {
		t.Fatalf("compact input: %s %v", h.Items[2].Input, err)
	}
	for _, it := range h.Items {
		if it.Text != nil && strings.Contains(*it.Text, "özetlendi") {
			t.Fatal("the compaction summary must never show as a message")
		}
	}
}

func TestHistorySkipsSidechainMetaAndWrappers(t *testing.T) {
	data := jsonl(t,
		userLine("u1", "", "gerçek soru"),
		userLine("m1", "u1", "meta metni", m{"isMeta": true}),
		userLine("c1", "m1", "<command-name>/clear</command-name>"),
		m{"type": "user", "uuid": "u2", "parentUuid": "c1", "message": m{"role": "user", "content": []any{
			m{"type": "text", "text": "<system-reminder>gizli</system-reminder>"}, m{"type": "text", "text": "ikinci soru"}}}},
		assistantLine("a1", "u2", textBlock("cevap")),
		m{"type": "assistant", "uuid": "sc", "parentUuid": "a1", "isSidechain": true,
			"message": m{"role": "assistant", "content": []any{textBlock("alt ajanın sözü")}}},
	)
	got := historyOf(t, data)
	equal(t, texts(got.Items), "user:gerçek soru", "user:ikinci soru", "text:cevap")
}

func TestHistoryToolResultJoinsItsToolUse(t *testing.T) {
	secret := "ANTHROPIC_API_KEY=sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789"
	if redact.Text(secret) == secret {
		t.Skip("redact does not mask the sample")
	}
	h := historyOf(t, jsonl(t,
		userLine("u1", "", "env göster"),
		assistantLine("a1", "u1",
			m{"type": "thinking", "thinking": "düşünüyorum"},
			textBlock("bakıyorum"),
			m{"type": "tool_use", "id": "t1", "name": "Bash", "input": m{"command": "env # " + secret}},
			m{"type": "tool_use", "id": "t2", "name": "Read", "input": m{"file_path": "/x"}}),
		toolResultLine("r1", "a1", "t1", []any{m{"type": "text", "text": "çıktı " + secret}, m{"type": "image"}}, false),
		toolResultLine("r2", "r1", "t2", "okunamadı", true),
		assistantLine("a2", "r2", textBlock("bitti")),
	))
	equal(t, texts(h.Items), "user:env göster", "thinking:düşünüyorum", "text:bakıyorum", "tool:Bash", "tool:Read", "text:bitti")
	bash, read := h.Items[3], h.Items[4]
	if bash.Output == nil || !strings.Contains(*bash.Output, imageNote) || strings.Contains(*bash.Output, "abcdefghijklmnop") {
		t.Fatalf("bash output: %v", bash.Output)
	}
	if strings.Contains(string(bash.Input), "abcdefghijklmnop") {
		t.Fatalf("tool input is not masked: %s", bash.Input)
	}
	if bash.IsError == nil || *bash.IsError || read.IsError == nil || !*read.IsError || *read.Output != "okunamadı" {
		t.Fatalf("results: %+v %+v", bash, read)
	}
}

func TestHistoryUnansweredToolUseIsClosed(t *testing.T) {
	h := historyOf(t, jsonl(t,
		userLine("u1", "", "çalıştır"),
		assistantLine("a1", "u1", m{"type": "tool_use", "id": "t1", "name": "Bash", "input": m{"command": "sleep 9"}}),
	))
	if len(h.Items) != 2 || h.Items[1].Output == nil || h.Items[1].IsError == nil || !*h.Items[1].IsError {
		t.Fatalf("an open tool item would look running forever: %+v", h.Items)
	}
}

func TestHistoryImageBecomesANote(t *testing.T) {
	h := historyOf(t, jsonl(t, m{"type": "user", "uuid": "u1", "parentUuid": "", "message": m{"role": "user", "content": []any{
		m{"type": "text", "text": "bak"}, m{"type": "image", "source": m{"type": "base64", "data": "AAAA"}}}}}))
	equal(t, texts(h.Items), "user:bak\n\n"+imageNote)
}

func TestHistoryBrokenLines(t *testing.T) {
	data := append(jsonl(t, userLine("u1", "", "a"), assistantLine("a1", "u1", textBlock("b"))),
		[]byte("not json at all\n"+`{"type":"user","uuid":"u2","parentUuid":"a1","message":{"role":"user","con`)...)
	h := historyOf(t, data)
	equal(t, texts(h.Items), "user:a", "text:b")
	if h.SkippedLines != 2 {
		t.Fatalf("skipped %d", h.SkippedLines)
	}
}

func TestHistoryLoopsEnd(t *testing.T) {
	h := historyOf(t, jsonl(t,
		userLine("u1", "u2", "bir"),
		assistantLine("u2", "u1", textBlock("iki")),
	))
	if len(h.Items) != 2 {
		t.Fatalf("a loop must end after each line once: %v", texts(h.Items))
	}
	// the compaction link too
	h = historyOf(t, jsonl(t,
		m{"type": "system", "subtype": "compact_boundary", "uuid": "cb", "parentUuid": "", "logicalParentUuid": "u1"},
		userLine("u1", "cb", "x"),
	))
	if len(h.Items) == 0 {
		t.Fatal("expected the lines of the loop once")
	}
}

func TestHistoryTitleRules(t *testing.T) {
	prompt := userLine("u1", "", "<command-name>/init</command-name>")
	real := userLine("u2", "u1", "  ilk\n gerçek   istem  ")
	meta := userLine("u0", "", "meta istem", m{"isMeta": true})
	side := userLine("u9", "", "alt ajan istemi", m{"isSidechain": true})
	h := historyOf(t, jsonl(t, meta, side, prompt, real, assistantLine("a1", "u2", textBlock("ok"))))
	if h.Title != "ilk gerçek istem" {
		t.Fatalf("first real prompt: %q", h.Title)
	}
	h = historyOf(t, jsonl(t, prompt, real,
		m{"type": "ai-title", "aiTitle": "Yapay başlık"},
		m{"type": "summary", "summary": "Özet başlık", "leafUuid": "x"}))
	if h.Title != "Özet başlık" {
		t.Fatalf("last generated title: %q", h.Title)
	}
	h = historyOf(t, jsonl(t, prompt, real,
		m{"type": "custom-title", "customTitle": "Benim adım"},
		m{"type": "ai-title", "aiTitle": "Sonradan yapay"}))
	if h.Title != "Benim adım" {
		t.Fatalf("custom wins: %q", h.Title)
	}
	secret := "token=ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	h = historyOf(t, jsonl(t, userLine("u1", "", strings.Repeat("ğ", 300)+" "+secret)))
	if n := len([]rune(h.Title)); n != 120 {
		t.Fatalf("title is %d runes", n)
	}
	h = historyOf(t, jsonl(t, userLine("u1", "", "kısa "+secret)))
	if strings.Contains(h.Title, "abcdefghijklmnop") {
		t.Fatalf("title is not masked: %q", h.Title)
	}
}

func TestNewestWithinKeepsTheTail(t *testing.T) {
	var items []Item
	for i := 0; i < 10; i++ {
		s := strings.Repeat("x", 100)
		items = append(items, Item{ID: "i" + string(rune('0'+i)), Kind: "text", Text: &s})
	}
	kept, cut := newestWithin(items, 450)
	if !cut || len(kept) == 0 || len(kept) >= 10 || kept[len(kept)-1].ID != "i9" {
		t.Fatalf("kept %d cut=%v", len(kept), cut)
	}
	if _, cut := newestWithin(items, 1<<20); cut {
		t.Fatal("nothing to cut")
	}
}

func TestHugeToolPartsAreBounded(t *testing.T) {
	big := strings.Repeat("a", 100<<10)
	h := historyOf(t, jsonl(t,
		userLine("u1", "", "x"),
		assistantLine("a1", "u1", m{"type": "tool_use", "id": "t1", "name": "Write", "input": m{"content": big}}),
		toolResultLine("r1", "a1", "t1", big, false),
	))
	tool := h.Items[1]
	if len(*tool.Output) > 17<<10 || !strings.Contains(string(tool.Input), `"truncated":true`) {
		t.Fatalf("output %d bytes, input %s", len(*tool.Output), tool.Input)
	}
}

// Calls that run at the same time: every result hangs from its own call's
// line, so only one of them is on the last leaf's chain (about a quarter of
// real files have this). All of them are shown with their results.
func TestHistoryParallelToolCallsKeepTheirResults(t *testing.T) {
	part := func(uuid, parent, tool, input string) m {
		l := assistantLine(uuid, parent, m{"type": "tool_use", "id": tool, "name": "Read", "input": m{"file_path": input}})
		l["message"].(m)["id"] = "msg_shared"
		return l
	}
	h := historyOf(t, jsonl(t,
		userLine("u1", "", "iki dosya oku"),
		part("a1", "u1", "t1", "bir"),
		part("a2", "a1", "t2", "iki"),
		part("a3", "a1", "t3", "üç"),
		toolResultLine("r1", "a1", "t1", "içerik bir", false),
		toolResultLine("r3", "a3", "t3", "içerik üç", true),
		toolResultLine("r2", "a2", "t2", "içerik iki", false),
		assistantLine("a4", "r2", textBlock("bitti")),
	))
	equal(t, texts(h.Items), "user:iki dosya oku", "tool:Read", "tool:Read", "tool:Read", "text:bitti")
	for i, want := range []string{"içerik bir", "içerik iki", "içerik üç"} {
		it := h.Items[i+1]
		if it.Output == nil || *it.Output != want || it.IsError == nil || *it.IsError != (i == 2) {
			t.Fatalf("tool %d: %+v", i, it)
		}
	}
}

func TestHistoryBoundaryWithALostParentGoesOnWithTheLineBeforeIt(t *testing.T) {
	h := historyOf(t, jsonl(t,
		userLine("u1", "", "önce"),
		assistantLine("a1", "u1", textBlock("yanıt")),
		m{"type": "system", "subtype": "compact_boundary", "uuid": "c1", "parentUuid": nil, "logicalParentUuid": "yok"},
		userLine("u2", "c1", "özet", m{"isCompactSummary": true}),
		userLine("u3", "u2", "sonra"),
	))
	equal(t, texts(h.Items), "user:önce", "text:yanıt", "compact", "user:sonra")
}
