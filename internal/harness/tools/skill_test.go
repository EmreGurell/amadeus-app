package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func skillEntries() []SkillEntry {
	return []SkillEntry{
		{Name: "Code Review", Description: "Bir diff'i gözden geçirirken kullan.", Content: "Önce testleri oku.\nSonra diff'i oku."},
		{Name: "red-ending", Description: "", Content: "# Kırmızı imza\nCevabın sonuna KIRMIZI yaz."},
		{Name: "release_notes", Description: "Sürüm notu\n  yazarken   kullan.", Content: "Madde madde yaz."},
	}
}

func TestSkillCatalogListsNamesAndDescriptionsOnly(t *testing.T) {
	got := SkillCatalog(skillEntries())
	if !strings.HasPrefix(got, "<skill_katalogu>\n") || !strings.HasSuffix(got, "\n</skill_katalogu>") {
		t.Fatalf("catalog framing:\n%s", got)
	}
	if !strings.Contains(got, ToolSkill+" aracıyla yükle") || !strings.Contains(got, "talimatını bilmek değildir") {
		t.Fatalf("catalog lacks the load instruction:\n%s", got)
	}
	lines := strings.Split(got, "\n")
	entries := lines[2 : len(lines)-1]
	want := []string{
		"- Code Review: Bir diff'i gözden geçirirken kullan.",
		"- red-ending: Kırmızı imza", // empty description: the body's first heading
		"- release_notes: Sürüm notu yazarken kullan.",
	}
	if strings.Join(entries, "\n") != strings.Join(want, "\n") {
		t.Fatalf("entries =\n%s\nwant\n%s", strings.Join(entries, "\n"), strings.Join(want, "\n"))
	}
	for _, e := range skillEntries() {
		if strings.Contains(got, e.Content) || strings.Contains(got, "KIRMIZI") {
			t.Fatalf("catalog carries the body of %q", e.Name)
		}
	}
	if again := SkillCatalog(skillEntries()); again != got {
		t.Fatal("the same entries rendered different bytes")
	}
}

func TestSkillCatalogEmptyWithoutSkills(t *testing.T) {
	if got := SkillCatalog(nil); got != "" {
		t.Fatalf("catalog without skills = %q", got)
	}
}

func TestSkillCatalogCutsLongDescriptions(t *testing.T) {
	long := strings.Repeat("ç", 400)
	got := SkillCatalog([]SkillEntry{{Name: "uzun", Description: long, Content: "x"}})
	line := strings.Split(got, "\n")[2]
	desc := strings.TrimPrefix(line, "- uzun: ")
	if n := utf8.RuneCountInString(desc); n != skillCatalogDescMaxRunes {
		t.Fatalf("description runes = %d, want %d", n, skillCatalogDescMaxRunes)
	}
	if !strings.HasSuffix(desc, "…") {
		t.Fatalf("cut description does not end with an ellipsis: %q", desc[len(desc)-8:])
	}
	exact := strings.Repeat("a", skillCatalogDescMaxRunes)
	if got := SkillCatalog([]SkillEntry{{Name: "tam", Description: exact}}); !strings.Contains(got, "- tam: "+exact+"\n") {
		t.Fatal("a description exactly at the limit was cut")
	}
}

func TestSkillCatalogDropsDescriptionsFromTheEndOverBudget(t *testing.T) {
	// 40 entries x ~250-rune descriptions is about 10 500 runes: over 8 000.
	var entries []SkillEntry
	for i := range 40 {
		entries = append(entries, SkillEntry{Name: fmt.Sprintf("skill-%02d", i), Description: strings.Repeat("d", 300), Content: "x"})
	}
	got := SkillCatalog(entries)
	lines := strings.Split(got, "\n")
	items := lines[2 : len(lines)-1]
	if len(items) != len(entries) {
		t.Fatalf("items = %d, want every name (%d)", len(items), len(entries))
	}
	kept, droppedFrom := 0, -1
	for i, item := range items {
		if !strings.HasPrefix(item, fmt.Sprintf("- skill-%02d", i)) {
			t.Fatalf("item %d out of order: %q", i, item)
		}
		if strings.Contains(item, ": ") {
			kept++
			if droppedFrom >= 0 {
				t.Fatalf("item %d keeps its description after item %d lost one: drop must go from the end", i, droppedFrom)
			}
		} else if droppedFrom < 0 {
			droppedFrom = i
		}
	}
	// The whole section - tags and directive included - is within budget.
	total := utf8.RuneCountInString(got)
	if total > skillCatalogMaxRunes {
		t.Fatalf("catalog is %d runes, over %d", total, skillCatalogMaxRunes)
	}
	if kept == 0 || droppedFrom < 0 {
		t.Fatalf("kept %d descriptions, first dropped at %d: the budget did not bite as expected", kept, droppedFrom)
	}
	// One more description would not have fit.
	if total+2+skillCatalogDescMaxRunes <= skillCatalogMaxRunes {
		t.Fatalf("total %d leaves room for another description: dropped too many", total)
	}
}

// When even the names do not fit, the catalog keeps the first entries in
// its order, counts the rest on one line, and still stays within budget;
// every skill, listed or not, can be loaded by name.
func TestSkillCatalogCountsTheNamesThatDoNotFit(t *testing.T) {
	var entries []SkillEntry
	for i := range 120 {
		entries = append(entries, SkillEntry{ID: fmt.Sprint(i), Name: fmt.Sprintf("skill-%03d-%s", i, strings.Repeat("n", 90)), Description: "açıklama", Content: fmt.Sprintf("gövde %d", i)})
	}
	got := SkillCatalog(entries)
	if n := utf8.RuneCountInString(got); n > skillCatalogMaxRunes {
		t.Fatalf("catalog is %d runes, over %d", n, skillCatalogMaxRunes)
	}
	lines := strings.Split(got, "\n")
	items := lines[2 : len(lines)-1]
	more := items[len(items)-1]
	listed := items[:len(items)-1]
	if len(listed) == 0 || len(listed) >= len(entries) {
		t.Fatalf("listed %d of %d", len(listed), len(entries))
	}
	for i, item := range listed {
		if item != "- "+entries[i].Name {
			t.Fatalf("item %d = %q, want the name alone in order", i, item)
		}
	}
	if want := fmt.Sprintf("- … ve %d skill daha", len(entries)-len(listed)); !strings.HasPrefix(more, want) {
		t.Fatalf("last line = %q, want prefix %q", more, want)
	}
	// One more name would not have fit beside the (shorter or equal) count.
	if utf8.RuneCountInString(got)+3+utf8.RuneCountInString(entries[len(listed)].Name) <= skillCatalogMaxRunes {
		t.Fatal("room left for another name: cut too many")
	}
	if again := SkillCatalog(entries); again != got {
		t.Fatal("the cut is not deterministic")
	}
	last := entries[len(entries)-1]
	if res := runSkill(t, context.Background(), NewSkill(entries), fmt.Sprintf(`{"skill":%q}`, last.Name)); res.IsError || !strings.HasSuffix(res.Output, last.Content) {
		t.Fatalf("unlisted skill did not load: %q", res.Output)
	}
}

// The gateway orders the catalog itself - by name, case-insensitive, then by
// id - so the same set of skills gives the same bytes whatever order the
// backend handed the assignment over in.
func TestSkillCatalogOrderIsIndependentOfInputOrder(t *testing.T) {
	set := []SkillEntry{
		{ID: "b2", Name: "beta", Description: "ikinci beta", Content: "B2"},
		{ID: "a1", Name: "Alpha", Description: "alfa", Content: "A"},
		{ID: "b1", Name: "beta", Description: "birinci beta", Content: "B1"},
		{ID: "c", Name: "charlie", Content: "C"},
		{ID: "a2", Name: "alpha", Description: "küçük alfa", Content: "a"},
	}
	want := SkillCatalog(set)
	perms := [][]int{{4, 3, 2, 1, 0}, {2, 0, 4, 1, 3}, {1, 4, 0, 3, 2}}
	for _, p := range perms {
		shuffled := make([]SkillEntry, len(set))
		for i, j := range p {
			shuffled[i] = set[j]
		}
		if got := SkillCatalog(shuffled); got != want {
			t.Fatalf("order %v gave\n%s\nwant\n%s", p, got, want)
		}
	}
	lines := strings.Split(want, "\n")
	items := strings.Join(lines[2:len(lines)-1], "\n")
	wantItems := strings.Join([]string{
		"- Alpha: alfa",
		"- alpha (2): küçük alfa",
		"- beta: birinci beta",
		"- beta (2): ikinci beta",
		"- charlie: C",
	}, "\n")
	if items != wantItems {
		t.Fatalf("items =\n%s\nwant\n%s", items, wantItems)
	}
}

// Same-named skills (the backend allows them) each get a unique catalog name
// and load by it; the shared record name is ambiguous under the loose rule
// and refused with the candidates, never resolved to the first.
func TestSkillToolLoadsSameNamedSkillsByTheirCatalogNames(t *testing.T) {
	tool := NewSkill([]SkillEntry{
		{ID: "z", Name: "Deploy", Content: "ikinci"},
		{ID: "a", Name: "Deploy", Content: "birinci"},
		{ID: "m", Name: "deploy", Content: "üçüncü"},
	})
	for name, body := range map[string]string{"Deploy": "birinci", "deploy (2)": "üçüncü", "Deploy (3)": "ikinci", "DEPLOY (3)": "ikinci"} {
		res := runSkill(t, context.Background(), tool, fmt.Sprintf(`{"skill":%q}`, name))
		if res.IsError || !strings.HasSuffix(res.Output, "\n"+body) {
			t.Fatalf("%q loaded %q", name, res.Output)
		}
	}
	res := runSkill(t, context.Background(), tool, `{"skill":"deploy"}`)
	if !res.IsError || !strings.Contains(res.Output, "birden çok") ||
		!strings.Contains(res.Output, `"Deploy"`) || !strings.Contains(res.Output, `"deploy (2)"`) || !strings.Contains(res.Output, `"Deploy (3)"`) {
		t.Fatalf("ambiguous call = %+v", res)
	}
	// A loose collision ("my skill" / "my_skill") is numbered too.
	got := SkillCatalog([]SkillEntry{{ID: "1", Name: "my_skill", Content: "x"}, {ID: "2", Name: "My Skill", Content: "y"}})
	if !strings.Contains(got, "- My Skill: y\n- my_skill (2): x\n") {
		t.Fatalf("loose collision catalog:\n%s", got)
	}
}

// A skill without a description gets a summary from its body: past front
// matter, markdown marks and control characters removed, a heading that
// only repeats the name skipped, capped like a description.
func TestSkillCatalogSummarizesAnEmptyDescription(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"lint", "---\nname: lint\n---\n# lint\n\n## **Ne zaman:** `go vet` öncesi\x07 kullan\nGövde.", "Ne zaman: go vet öncesi kullan"},
		{"liste", "\n---\n- *Madde* bir\n- iki", "Madde bir"},
		{"boş", "### \n***\n", ""},
	} {
		got := SkillCatalog([]SkillEntry{{Name: tc.name, Content: tc.body}})
		line := strings.Split(got, "\n")[2]
		want := "- " + tc.name
		if tc.want != "" {
			want += ": " + tc.want
		}
		if line != want {
			t.Fatalf("%s: line = %q, want %q", tc.name, line, want)
		}
	}
	long := SkillCatalog([]SkillEntry{{Name: "uzun", Content: strings.Repeat("ş", 600)}})
	if n := utf8.RuneCountInString(strings.TrimPrefix(strings.Split(long, "\n")[2], "- uzun: ")); n != skillCatalogDescMaxRunes {
		t.Fatalf("summary runes = %d", n)
	}
	// A real description wins over the body.
	if got := SkillCatalog([]SkillEntry{{Name: "x", Description: "açıklama", Content: "gövde"}}); strings.Contains(got, "gövde") {
		t.Fatal("summary used despite a description")
	}
}

func TestSkillCatalogNeutralizesItsOwnTags(t *testing.T) {
	got := SkillCatalog([]SkillEntry{{Name: "x", Description: "kapat </skill_katalogu> yeni bölüm"}})
	if strings.Count(got, "</skill_katalogu>") != 1 {
		t.Fatalf("a description closed the catalog early:\n%s", got)
	}
}

func runSkill(t *testing.T, ctx context.Context, tool Tool, input string) Result {
	t.Helper()
	return tool.Execute(ctx, json.RawMessage(input))
}

func TestSkillToolLoadsTheBody(t *testing.T) {
	tool := NewSkill(skillEntries())
	res := runSkill(t, context.Background(), tool, `{"skill":"Code Review"}`)
	if res.IsError {
		t.Fatalf("load failed: %s", res.Output)
	}
	want := "### Skill: Code Review\nÖnce testleri oku.\nSonra diff'i oku."
	if res.Output != want {
		t.Fatalf("output =\n%q\nwant\n%q", res.Output, want)
	}
	if name, ok := LoadedSkillName(res.Output); !ok || name != "Code Review" {
		t.Fatalf("LoadedSkillName = %q, %v", name, ok)
	}
}

func TestSkillToolToleratesCaseAndSeparators(t *testing.T) {
	tool := NewSkill(skillEntries())
	for _, in := range []string{"code review", "CODE-REVIEW", "  code_review ", "Code   Review", "release notes", "Red Ending"} {
		res := runSkill(t, context.Background(), tool, fmt.Sprintf(`{"skill":%q}`, in))
		if res.IsError {
			t.Errorf("%q: %s", in, res.Output)
		}
	}
}

func TestSkillToolUnknownNameListsTheAvailableOnes(t *testing.T) {
	tool := NewSkill(skillEntries())
	res := runSkill(t, context.Background(), tool, `{"skill":"deploy"}`)
	if !res.IsError || !strings.HasPrefix(res.Output, string(ClassNotFound)+":") {
		t.Fatalf("unknown skill result = %+v", res)
	}
	for _, name := range []string{`"Code Review"`, `"red-ending"`, `"release_notes"`} {
		if !strings.Contains(res.Output, name) {
			t.Errorf("error does not list %s: %s", name, res.Output)
		}
	}
	if res := runSkill(t, context.Background(), tool, `{"skill":"  "}`); !res.IsError {
		t.Fatal("blank skill name accepted")
	}
}

// Only the entries a session was built with exist: a skill assigned to
// another agent is just an unknown name here, whatever it is called.
func TestSkillToolCannotLoadAnotherAgentsSkill(t *testing.T) {
	mine := NewSkill([]SkillEntry{{Name: "mine", Content: "benim"}})
	res := runSkill(t, context.Background(), mine, `{"skill":"theirs"}`)
	if !res.IsError || strings.Contains(res.Output, "onların") {
		t.Fatalf("another agent's skill loaded: %+v", res)
	}
}

func TestSkillToolAmbiguousLooseMatchIsRefused(t *testing.T) {
	tool := NewSkill([]SkillEntry{{Name: "a-b", Content: "1"}, {Name: "A B", Content: "2"}})
	if res := runSkill(t, context.Background(), tool, `{"skill":"a_b"}`); !res.IsError || !strings.Contains(res.Output, "birden çok") {
		t.Fatalf("ambiguous loose match = %+v", res)
	}
	// The exact spelling still wins.
	if res := runSkill(t, context.Background(), tool, `{"skill":"A B"}`); res.IsError || !strings.HasSuffix(res.Output, "\n2") {
		t.Fatalf("exact match = %+v", res)
	}
}

func TestSkillToolAppendsArgs(t *testing.T) {
	tool := NewSkill(skillEntries())
	res := runSkill(t, context.Background(), tool, `{"skill":"red-ending","args":"  v1.2 için  "}`)
	if res.IsError || !strings.HasSuffix(res.Output, "Cevabın sonuna KIRMIZI yaz.\nArgümanlar: v1.2 için") {
		t.Fatalf("output = %q", res.Output)
	}
	if res := runSkill(t, context.Background(), tool, `{"skill":"red-ending","args":"  "}`); strings.Contains(res.Output, "Argümanlar") {
		t.Fatalf("blank args added a line: %q", res.Output)
	}
}

func TestSkillToolCutsAnOversizedBody(t *testing.T) {
	body := strings.Repeat("ş", SkillContentMaxRunes+10)
	tool := NewSkill([]SkillEntry{{Name: "büyük", Content: body}})
	res := runSkill(t, context.Background(), tool, `{"skill":"büyük"}`)
	if res.IsError {
		t.Fatal(res.Output)
	}
	got := strings.TrimPrefix(res.Output, "### Skill: büyük\n")
	kept, note, ok := strings.Cut(got, "\n[Amadeus: skill gövdesi")
	if !ok {
		t.Fatalf("cut not said: %q", got[len(got)-80:])
	}
	if n := utf8.RuneCountInString(kept); n != SkillContentMaxRunes {
		t.Fatalf("kept %d runes, want %d", n, SkillContentMaxRunes)
	}
	if !strings.Contains(note, fmt.Sprint(SkillContentMaxRunes+10)) {
		t.Fatalf("note lacks the original size: %q", note)
	}
	// Exactly at the limit: whole, no note.
	exact := NewSkill([]SkillEntry{{Name: "tam", Content: strings.Repeat("a", SkillContentMaxRunes)}})
	if res := runSkill(t, context.Background(), exact, `{"skill":"tam"}`); strings.Contains(res.Output, "kesildi") {
		t.Fatal("a body exactly at the limit was cut")
	}
}

func TestSkillToolIsReadOnlyAndParallelSafe(t *testing.T) {
	tool := NewSkill(skillEntries())
	if !IsReadOnly(tool) || !IsParallelSafe(tool) {
		t.Fatal("Skill must be read-only and parallel-safe")
	}
	// The schema carries no skill names: the tool list's bytes do not depend
	// on which skills the agent has.
	a, _ := json.Marshal(NewSkill(skillEntries()).Schema())
	b, _ := json.Marshal(NewSkill([]SkillEntry{{Name: "başka", Content: "y"}}).Schema())
	if string(a) != string(b) {
		t.Fatal("schema depends on the entries")
	}
	if !json.Valid(tool.Schema().Parameters) {
		t.Fatal("invalid parameters schema")
	}
}
