package vaulttasks

import (
	"strings"
	"testing"
)

// realKanbanFixture mirrors the actual shape of the vault's
// Boards/Engineering.md - multiple projects mixed, a done item that must be
// excluded, and the trailing kanban-plugin settings block that must stop
// parsing entirely.
const realKanbanFixture = `---

kanban-plugin: board

---

## 📥 Backlog

- [ ] 🟡 **Servis ` + "`" + `/health` + "`" + ` ucu** · [[Örnek Servis]]
	Bağımlılık durumu (db, redis), uygulama versiyonu, uptime.
- [ ] 🔴 **Servis ` + "`" + `/metrics` + "`" + ` ucu, tenant etiketli** · [[Örnek Servis]]
	Prometheus formatı.

## 🏃 Sprint

- [ ] 🟡 **Ödeme sayfası** · [[Örnek Mobil]]
	Adres yönetimi bitti.

## 🔨 In Progress

- [ ] 🔴 **Faz 2 auth çekirdeği** · [[Örnek Servis]]
	Kayıt ekranı bitti.
- [ ] 🔴 **Tasks paneli** · [[Projects/Amadeus]]
	VPS kuyruğu + vault to-do.

## ✅ Done

- [x] **Amadeus#9 bitti** · [[Projects/Amadeus]] · @{2026-08-22}
	Home shell + Agent yönetimi UI.

%% kanban:settings
` + "```" + `
{"kanban-plugin":"board"}
` + "```" + `
%%
`

func TestParseKanbanExtractsOpenItemsWithSectionAndPriority(t *testing.T) {
	items := ParseKanban(realKanbanFixture, "")

	if got, want := len(items), 5; got != want {
		t.Fatalf("len(items) = %d, want %d (2 Backlog + 1 Sprint + 2 In Progress, done excluded)", got, want)
	}

	first := items[0]
	if first.Section != "📥 Backlog" {
		t.Fatalf("first.Section = %q, want '📥 Backlog'", first.Section)
	}
	if first.Priority != "🟡" {
		t.Fatalf("first.Priority = %q, want 🟡", first.Priority)
	}
	if first.Title == "" || strings.HasPrefix(first.Title, "🟡") {
		t.Fatalf("first.Title = %q, priority emoji should be stripped", first.Title)
	}
}

func TestParseKanbanExcludesDoneItems(t *testing.T) {
	items := ParseKanban(realKanbanFixture, "")
	for _, it := range items {
		if it.Title == "Amadeus#9 bitti" {
			t.Fatal("ParseKanban included a done ([x]) item")
		}
	}
}

func TestParseKanbanStopsAtSettingsBlock(t *testing.T) {
	// The settings block contains no checkbox lines itself, but this proves
	// parsing genuinely stops there rather than merely not matching -
	// append a fake open item after %% and confirm it's never seen.
	withTrailingJunk := realKanbanFixture + "\n- [ ] should never appear · [[Projects/Amadeus]]\n"
	items := ParseKanban(withTrailingJunk, "")
	for _, it := range items {
		if it.Title == "should never appear" {
			t.Fatal("ParseKanban did not stop at the %% kanban:settings block")
		}
	}
}

func TestParseKanbanProjectFilter(t *testing.T) {
	items := ParseKanban(realKanbanFixture, "[[Projects/Amadeus]]")

	if got, want := len(items), 1; got != want {
		t.Fatalf("len(items) with Amadeus filter = %d, want %d", got, want)
	}
	if items[0].Title != "Tasks paneli" {
		t.Fatalf("filtered item = %q, want Tasks paneli", items[0].Title)
	}
}

func TestParseKanbanTitleStripsMarkdownAndLink(t *testing.T) {
	items := ParseKanban(realKanbanFixture, "")
	for _, it := range items {
		if strings.Contains(it.Title, "*") {
			t.Fatalf("Title %q still contains markdown bold markers", it.Title)
		}
		if strings.Contains(it.Title, "[[") {
			t.Fatalf("Title %q still contains a wikilink", it.Title)
		}
	}
}

func TestParseKanbanProjectFilterExcludesOtherProjects(t *testing.T) {
	items := ParseKanban(realKanbanFixture, "[[Projects/Amadeus]]")
	for _, it := range items {
		if it.Title == "Ödeme sayfası" {
			t.Fatal("project filter leaked an item of another project")
		}
	}
}

func TestParseKanbanIDIsStableAcrossCalls(t *testing.T) {
	a := ParseKanban(realKanbanFixture, "")
	b := ParseKanban(realKanbanFixture, "")
	if a[0].ID != b[0].ID {
		t.Fatalf("ID not stable: %q vs %q", a[0].ID, b[0].ID)
	}
	if a[0].ID == a[1].ID {
		t.Fatal("two different items got the same ID")
	}
}

func TestParseKanbanEmptyBody(t *testing.T) {
	items := ParseKanban("", "")
	if len(items) != 0 {
		t.Fatalf("len(items) = %d, want 0 for empty body", len(items))
	}
}

// realDailyFixture mirrors an actual "## Sıradaki" section observed in the
// vault - two items wrap across a continuation line.
const realDailyFixture = `---
type: daily
---

## Sıradaki

- [ ] Yedekleme komutunu gözden geçir - geçen hafta iki kez durdu, kök
      sebep muhtemelen disk alanı.
- [ ] Web servisinin derleme ayarını Dockerfile'a çevir.
- [ ] Yeni sürümün hatayı gerçekten giderdiğini doğrula.

## İlgili

- [[Projects/Amadeus]]
`

func TestParseDailyTasksJoinsWrappedContinuation(t *testing.T) {
	tasks := ParseDailyTasks(realDailyFixture)

	if got, want := len(tasks), 3; got != want {
		t.Fatalf("len(tasks) = %d, want %d", got, want)
	}
	if tasks[0].Text != "Yedekleme komutunu gözden geçir - geçen hafta iki kez durdu, kök sebep muhtemelen disk alanı." {
		t.Fatalf("tasks[0].Text = %q, continuation not joined correctly", tasks[0].Text)
	}
}

func TestParseDailyTasksStopsAtNextHeading(t *testing.T) {
	tasks := ParseDailyTasks(realDailyFixture)
	for _, tsk := range tasks {
		if tsk.Text == "Projects/Amadeus" {
			t.Fatal("ParseDailyTasks leaked content from the İlgili section")
		}
	}
}

func TestParseDailyTasksNoSiradakiHeading(t *testing.T) {
	body := "---\ntype: daily\n---\n\n## Yapılanlar\n\n- did some stuff\n"
	tasks := ParseDailyTasks(body)
	if tasks != nil {
		t.Fatalf("tasks = %v, want nil for a note with no Sıradaki section", tasks)
	}
}

func TestParseDailyTasksExcludesDoneItems(t *testing.T) {
	body := "## Sıradaki\n\n- [x] already done\n- [ ] still open\n"
	tasks := ParseDailyTasks(body)
	if len(tasks) != 1 || tasks[0].Text != "still open" {
		t.Fatalf("tasks = %+v, want exactly one open item", tasks)
	}
}

func TestParseDailyTasksBlankLineEndsContinuation(t *testing.T) {
	body := "## Sıradaki\n\n- [ ] task one\n      continued\n\nsome unrelated paragraph\n\n- [ ] task two\n"
	tasks := ParseDailyTasks(body)
	if len(tasks) != 2 {
		t.Fatalf("len(tasks) = %d, want 2", len(tasks))
	}
	if tasks[0].Text != "task one continued" {
		t.Fatalf("tasks[0].Text = %q", tasks[0].Text)
	}
	if tasks[1].Text != "task two" {
		t.Fatalf("tasks[1].Text = %q, want 'task two' (unrelated paragraph must not have leaked in)", tasks[1].Text)
	}
}

func TestStableIDCollidesOnByteIdenticalLines(t *testing.T) {
	line := "- [ ] duplicate text"
	if StableID(line) != StableID(line) {
		t.Fatal("StableID not deterministic")
	}
	if StableID(line) != StableID(" "+line+" ") {
		t.Fatal("StableID should be insensitive to surrounding whitespace (TrimSpace)")
	}
}
