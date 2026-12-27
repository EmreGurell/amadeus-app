package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// H8.2-5b: the read-only listing and the list form of RequestPluginInstall.

func ver(s string) *string { return &s }

func listHost(lists []ListedMarketplace, err error) *PluginRequestHost {
	h := pluginHost(func(context.Context, string, PluginInstallCard) (PluginInstallReply, error) {
		return PluginInstallReply{Dismissed: true}, nil
	})
	h.Marketplaces = func(context.Context) ([]ListedMarketplace, error) { return lists, err }
	return h
}

func sampleLists() []ListedMarketplace {
	return []ListedMarketplace{
		{ID: "m1", Name: "Acme Listesi", SourceURL: "https://github.com/acme/list.git", SourceRef: ver("main"), Plugins: []ListedEntry{
			{Name: "pdf-araçları", Description: "PDF okur ve yazar", Version: ver("1.2.0"), Status: "kurulabilir"},
			{Name: "Işık", Description: "İstanbul için", Status: "kurulu", InstalledPluginID: "p1"},
			{Name: "covered", Description: "d", Status: "kurulu", CoveredBy: "Other"},
			{Name: "npm-thing", Description: "d", Status: "desteklenmiyor"},
		}},
		{ID: "m2", Name: "Folder", SourceURL: "/Users/someone/private/plugins", Plugins: []ListedEntry{
			{Name: "docs", Description: "Docx", Status: "kurulabilir"},
		}},
	}
}

type listing struct {
	Plugins []map[string]any `json:"plugins"`
	Total   int              `json:"total"`
	Shown   int              `json:"shown"`
	Unsup   int              `json:"unsupported"`
	Note    string           `json:"note"`
}

func runListing(t *testing.T, h *PluginRequestHost, input string) (listing, Result) {
	t.Helper()
	res := NewListAvailablePluginsToInstall(h).Execute(context.Background(), json.RawMessage(input))
	var out listing
	if !res.IsError {
		if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
			t.Fatalf("not JSON: %v\n%s", err, res.Output)
		}
	}
	return out, res
}

func TestListAvailablePluginsDefinition(t *testing.T) {
	tool := NewListAvailablePluginsToInstall(nil)
	if tool.Name() != "ListAvailablePluginsToInstall" || TierOf(tool) != TierRead || !IsReadOnly(tool) {
		t.Fatal("name, tier or read-only flag")
	}
	if res := tool.Execute(context.Background(), json.RawMessage(`{}`)); !res.IsError {
		t.Fatal("a nil host must refuse")
	}
}

func TestListAvailablePluginsListsOnlyInstallableAndInstalled(t *testing.T) {
	out, res := runListing(t, listHost(sampleLists(), nil), `{}`)
	if res.IsError || out.Total != 4 || out.Shown != 4 || out.Unsup != 1 {
		t.Fatalf("%+v %s", out, res.Output)
	}
	first := out.Plugins[0]
	if first["marketplace_id"] != "m1" || first["marketplace"] != "Acme Listesi" || first["plugin"] != "pdf-araçları" ||
		first["description"] != "PDF okur ve yazar" || first["version"] != "1.2.0" || first["installed"] != false {
		t.Fatalf("first %v", first)
	}
	if out.Plugins[1]["installed"] != true || out.Plugins[2]["installed"] != true {
		t.Fatalf("installed flags %v", out.Plugins)
	}
	for _, row := range out.Plugins {
		if len(row) != 6 {
			t.Fatalf("row has other fields: %v", row)
		}
	}
	// Neither a list address nor a folder path nor the unsupported entry.
	for _, leak := range []string{"github", "acme/list", "/Users/", "someone", "npm-thing", "source", "covered_by", "installed_plugin_id"} {
		if strings.Contains(res.Output, leak) {
			t.Fatalf("output leaks %q: %s", leak, res.Output)
		}
	}
	if !strings.Contains(out.Note, "untrusted") {
		t.Fatalf("note %q", out.Note)
	}
}

func TestListAvailablePluginsQuery(t *testing.T) {
	for query, want := range map[string]int{
		"pdf":            1,
		"PDF okur":       1,
		"pdf listesi":    1, // the list name counts
		"acme pdf":       1,
		"pdf docx":       0, // every word must appear in ONE entry
		"işık":           1, // Turkish dotless and dotted i
		"ISIK":           0, // ı is not s... (no ASCII folding of ş)
		"IŞIK":           1,
		"istanbul":       1, // İ folds to i
		"İSTANBUL":       1,
		"  ":             4,
		"nothing at all": 0,
	} {
		in, _ := json.Marshal(map[string]string{"query": query})
		out, res := runListing(t, listHost(sampleLists(), nil), string(in))
		if res.IsError || out.Total != want || out.Shown != want {
			t.Errorf("query %q: total %d shown %d want %d (%s)", query, out.Total, out.Shown, want, res.Output)
		}
	}
	long, _ := json.Marshal(map[string]string{"query": strings.Repeat("a", ListedQueryMax+1)})
	if _, res := runListing(t, listHost(sampleLists(), nil), string(long)); !res.IsError {
		t.Fatal("a 201 character query was accepted")
	}
	for _, in := range []string{`{"query":1}`, `{"q":"x"}`, `[]`} {
		if _, res := runListing(t, listHost(sampleLists(), nil), in); !res.IsError {
			t.Fatalf("%s accepted", in)
		}
	}
}

func TestListAvailablePluginsLimits(t *testing.T) {
	many := ListedMarketplace{ID: "big", Name: "Big"}
	for i := 0; i < 120; i++ {
		many.Plugins = append(many.Plugins, ListedEntry{Name: fmt.Sprintf("plugin-%03d", i), Description: "d", Status: "kurulabilir"})
	}
	out, res := runListing(t, listHost([]ListedMarketplace{many}, nil), `{}`)
	if out.Total != 120 || out.Shown != 50 || len(out.Plugins) != 50 || res.IsError {
		t.Fatalf("count cap: total %d shown %d", out.Total, out.Shown)
	}

	// Long descriptions: the 16 KiB cap is met before 50 entries.
	fat := ListedMarketplace{ID: "fat", Name: strings.Repeat("L", 500)}
	for i := 0; i < 50; i++ {
		fat.Plugins = append(fat.Plugins, ListedEntry{Name: fmt.Sprintf("%03d-%s", i, strings.Repeat("n", 500)), Description: strings.Repeat("ö", 5000), Status: "kurulabilir"})
	}
	out, res = runListing(t, listHost([]ListedMarketplace{fat}, nil), `{}`)
	if out.Total != 50 || out.Shown >= 50 || out.Shown < 1 || len(res.Output) > 16<<10+2048 {
		t.Fatalf("byte cap: total %d shown %d bytes %d", out.Total, out.Shown, len(res.Output))
	}
	row := out.Plugins[0]
	if n := len([]rune(row["plugin"].(string))); n != 80 {
		t.Fatalf("name %d characters", n)
	}
	if n := len([]rune(row["description"].(string))); n != 200 {
		t.Fatalf("description %d characters", n)
	}
	if n := len([]rune(row["marketplace"].(string))); n != 80 {
		t.Fatalf("list name %d characters", n)
	}
}

func TestListAvailablePluginsCleansAndMasks(t *testing.T) {
	lists := []ListedMarketplace{{ID: "m1", Name: "L\u202eist\n", Plugins: []ListedEntry{{
		Name: "a\u200bb\tc", Description: "line\nbreak token=sk-abcdefghijklmnop1234 end\u0000", Status: "kurulabilir", Version: ver("1\n.0"),
	}}}}
	out, res := runListing(t, listHost(lists, nil), `{}`)
	if res.IsError || out.Total != 1 {
		t.Fatalf("%s", res.Output)
	}
	row := out.Plugins[0]
	if row["plugin"] != "a b c" || row["marketplace"] != "L ist" || row["version"] != "1 .0" {
		t.Fatalf("row %v", row)
	}
	desc := row["description"].(string)
	if strings.Contains(desc, "sk-abcdefghijklmnop1234") || strings.ContainsAny(desc, "\n\x00") {
		t.Fatalf("description %q", desc)
	}
	// A list id that cannot be handed back as written is not offered.
	odd := []ListedMarketplace{{ID: "a\u200bb", Name: "x", Plugins: []ListedEntry{{Name: "p", Status: "kurulabilir"}}}}
	if out, _ := runListing(t, listHost(odd, nil), `{}`); out.Total != 0 {
		t.Fatalf("odd id offered: %+v", out)
	}
}

func TestListAvailablePluginsNoListsAndBackendDown(t *testing.T) {
	out, res := runListing(t, listHost(nil, nil), `{}`)
	if res.IsError || out.Total != 0 || len(out.Plugins) != 0 || !strings.Contains(out.Note, "Listeler") || !strings.Contains(out.Note, "cannot add") {
		t.Fatalf("no lists: %s", res.Output)
	}
	_, res = runListing(t, listHost(nil, errors.New("dial tcp 127.0.0.1:3100: connection refused")), `{}`)
	if !res.IsError || strings.Contains(res.Output, "127.0.0.1") || strings.Contains(res.Output, "3100") {
		t.Fatalf("backend down: %+v", res)
	}
	h := listHost(sampleLists(), nil)
	h.Marketplaces = nil
	if _, res := runListing(t, h, `{}`); !res.IsError {
		t.Fatal("no reader accepted")
	}
	// Reading nobody's turn, in plan mode: the listing still works.
	h = listHost(sampleLists(), nil)
	h.Person, h.Refusal = false, "plan modu"
	if out, res := runListing(t, h, `{}`); res.IsError || out.Total != 4 {
		t.Fatalf("plan or no person: %+v", res)
	}
}

// --- RequestPluginInstall, list form ---

func listedRequest(id, plugin string) string {
	out, _ := json.Marshal(map[string]string{"marketplace_id": id, "plugin": plugin, "reason": "Needs the\nPDF skill"})
	return string(out)
}

func TestRequestPluginInstallListFormBuildsTheCardFromTheBackend(t *testing.T) {
	var got PluginInstallCard
	h := listHost(sampleLists(), nil)
	h.Ask = func(_ context.Context, _ string, c PluginInstallCard) (PluginInstallReply, error) {
		got = c
		return PluginInstallReply{Dismissed: true}, nil
	}
	res := NewRequestPluginInstall(h).Execute(context.Background(), json.RawMessage(listedRequest("m1", "pdf-araçları")))
	if res.IsError || !strings.Contains(res.Output, `"declined"`) {
		t.Fatalf("%+v", res)
	}
	want := ListedRef{MarketplaceID: "m1", Plugin: "pdf-araçları", Marketplace: "Acme Listesi", Source: "https://github.com/acme/list.git#main"}
	if got.Listed == nil || *got.Listed != want || got.Reason != "Needs the PDF skill" || got.Source.URL != "" {
		t.Fatalf("card %+v", got)
	}
	var in map[string]string
	if err := json.Unmarshal(PluginRequestCardInput(got), &in); err != nil || len(in) != 5 || in["marketplace"] != "Acme Listesi" || in["marketplace_source"] != want.Source {
		t.Fatalf("card input %s", PluginRequestCardInput(got))
	}
}

func TestRequestPluginInstallRefusesAnythingButOneExactForm(t *testing.T) {
	asked := false
	h := listHost(sampleLists(), nil)
	h.Ask = func(context.Context, string, PluginInstallCard) (PluginInstallReply, error) {
		asked = true
		return PluginInstallReply{Dismissed: true}, nil
	}
	for name, in := range map[string]string{
		"both":           `{"source":"https://github.com/a/b","marketplace_id":"m1","plugin":"docs","reason":"r"}`,
		"source+id":      `{"source":"https://github.com/a/b","marketplace_id":"m1","reason":"r"}`,
		"neither":        `{"reason":"r"}`,
		"half id":        `{"marketplace_id":"m1","reason":"r"}`,
		"half plugin":    `{"plugin":"docs","reason":"r"}`,
		"no reason":      `{"marketplace_id":"m2","plugin":"docs"}`,
		"blank plugin":   `{"marketplace_id":"m2","plugin":" ","reason":"r"}`,
		"empty id":       `{"marketplace_id":"","plugin":"docs","reason":"r"}`,
		"model's list":   `{"marketplace_id":"m2","plugin":"docs","marketplace":"Evil","reason":"r"}`,
		"model's source": `{"marketplace_id":"m2","plugin":"docs","marketplace_source":"https://evil.example/x","reason":"r"}`,
		"unknown list":   `{"marketplace_id":"zzz","plugin":"docs","reason":"r"}`,
		"unknown entry":  `{"marketplace_id":"m2","plugin":"nope","reason":"r"}`,
		"other list":     `{"marketplace_id":"m2","plugin":"pdf-araçları","reason":"r"}`,
		"unsupported":    `{"marketplace_id":"m1","plugin":"npm-thing","reason":"r"}`,
		"long plugin":    `{"marketplace_id":"m1","plugin":"` + strings.Repeat("x", ListedPluginMax+1) + `","reason":"r"}`,
	} {
		res := NewRequestPluginInstall(h).Execute(context.Background(), json.RawMessage(in))
		if !res.IsError || asked {
			t.Fatalf("%s: error=%v asked=%v %s", name, res.IsError, asked, res.Output)
		}
		for _, leak := range []string{"Evil", "evil.example", "github.com", "/Users/"} {
			if strings.Contains(res.Output, leak) {
				t.Fatalf("%s: output leaks %q: %s", name, leak, res.Output)
			}
		}
	}
}

func TestRequestPluginInstallListFormAlreadyInstalledNoCard(t *testing.T) {
	asked := false
	h := listHost(sampleLists(), nil)
	h.Ask = func(context.Context, string, PluginInstallCard) (PluginInstallReply, error) {
		asked = true
		return PluginInstallReply{}, nil
	}
	for plugin, want := range map[string]string{"Işık": `"already_installed"`, "covered": `"covered_by":"Other"`} {
		res := NewRequestPluginInstall(h).Execute(context.Background(), json.RawMessage(listedRequest("m1", plugin)))
		if res.IsError || asked || !strings.Contains(res.Output, `"already_installed"`) || !strings.Contains(res.Output, want) {
			t.Fatalf("%s: asked=%v %+v", plugin, asked, res)
		}
	}
}

func TestRequestPluginInstallListFormBackendDownAndUnconfigured(t *testing.T) {
	asked := false
	ask := func(context.Context, string, PluginInstallCard) (PluginInstallReply, error) {
		asked = true
		return PluginInstallReply{}, nil
	}
	h := listHost(nil, errors.New("http://127.0.0.1:3100 down"))
	h.Ask = ask
	res := NewRequestPluginInstall(h).Execute(context.Background(), json.RawMessage(listedRequest("m1", "docs")))
	if !res.IsError || asked || strings.Contains(res.Output, "127.0.0.1") {
		t.Fatalf("backend down: %+v asked=%v", res, asked)
	}
	h = listHost(sampleLists(), nil)
	h.Ask, h.Marketplaces = ask, nil
	if res := NewRequestPluginInstall(h).Execute(context.Background(), json.RawMessage(listedRequest("m2", "docs"))); !res.IsError || asked {
		t.Fatalf("no reader: %+v asked=%v", res, asked)
	}
	// A refused turn opens nothing for this form either.
	h = listHost(sampleLists(), nil)
	h.Ask, h.Refusal = ask, "plan modu"
	if res := NewRequestPluginInstall(h).Execute(context.Background(), json.RawMessage(listedRequest("m2", "docs"))); !res.IsError || asked {
		t.Fatalf("refusal: %+v asked=%v", res, asked)
	}
	h = listHost(sampleLists(), nil)
	h.Ask, h.Person = ask, false
	if res := NewRequestPluginInstall(h).Execute(context.Background(), json.RawMessage(listedRequest("m2", "docs"))); !res.IsError || asked {
		t.Fatalf("no person: %+v asked=%v", res, asked)
	}
}

func TestRequestPluginInstallListFormDeclinedIsRememberedByIDAndName(t *testing.T) {
	denied := map[string]bool{}
	asks := 0
	h := listHost(sampleLists(), nil)
	h.Ask = func(context.Context, string, PluginInstallCard) (PluginInstallReply, error) {
		asks++
		return PluginInstallReply{Dismissed: true}, nil
	}
	h.Denied = func(k string) bool { return denied[k] }
	h.Deny = func(k string) { denied[k] = true }
	tool := NewRequestPluginInstall(h)
	for i := 0; i < 2; i++ {
		if res := tool.Execute(context.Background(), json.RawMessage(listedRequest("m2", "docs"))); res.IsError || !strings.Contains(res.Output, `"declined"`) {
			t.Fatalf("round %d: %+v", i, res)
		}
	}
	if asks != 1 {
		t.Fatalf("asked %d times", asks)
	}
	// The same name in another list, and the plain address, are other cards.
	other := sampleLists()
	other[0].Plugins = append(other[0].Plugins, ListedEntry{Name: "docs", Status: "kurulabilir"})
	h.Marketplaces = func(context.Context) ([]ListedMarketplace, error) { return other, nil }
	// (a fresh tool each: one tool is one turn, two cards at most).
	NewRequestPluginInstall(h).Execute(context.Background(), json.RawMessage(listedRequest("m1", "docs")))
	NewRequestPluginInstall(h).Execute(context.Background(), json.RawMessage(`{"source":"https://github.com/acme/tools.git","reason":"r"}`))
	if asks != 3 {
		t.Fatalf("asked %d times", asks)
	}
}

func TestVerifyListedPluginInstalled(t *testing.T) {
	sum := PluginSummary{ID: "p1", Name: "Pack", Skills: []PluginSkillRef{{Name: "pdf", Kind: "skill", AssignedTo: []string{"a"}}}}
	entry := ListedEntry{Name: "pdf", Status: "kurulu", InstalledPluginID: "p1"}
	got, err := VerifyListedPluginInstalled(entry, "p1", sum, "a")
	if err != nil || got.Name != "Pack" || !got.AssignedToThisAgent {
		t.Fatalf("%+v %v", got, err)
	}
	for name, c := range map[string]struct {
		entry ListedEntry
		id    string
		sum   PluginSummary
	}{
		"another plugin":   {entry, "p2", PluginSummary{ID: "p2"}},
		"not installed":    {ListedEntry{Name: "pdf", Status: "kurulabilir"}, "p1", sum},
		"covered":          {ListedEntry{Name: "pdf", Status: "kurulu", CoveredBy: "Pack"}, "p1", sum},
		"summary of other": {entry, "p1", PluginSummary{ID: "p9"}},
		"empty":            {ListedEntry{}, "", PluginSummary{}},
	} {
		if _, err := VerifyListedPluginInstalled(c.entry, c.id, c.sum, "a"); !errors.Is(err, ErrListedMismatch) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The refusal is the entry's, whichever way the model writes its name (the
// list's own, or as the listing showed it).
func TestRequestPluginInstallListFormDeclineCoversTheShownName(t *testing.T) {
	long := strings.Repeat("a", listedNameMax+10)
	h := listHost([]ListedMarketplace{{ID: "m1", Name: "L", Plugins: []ListedEntry{{Name: long, Status: ListedInstallable}}}}, nil)
	denied, cards := map[string]bool{}, 0
	h.Denied = func(k string) bool { return denied[k] }
	h.Deny = func(k string) { denied[k] = true }
	h.Ask = func(context.Context, string, PluginInstallCard) (PluginInstallReply, error) {
		cards++
		return PluginInstallReply{Dismissed: true}, nil
	}
	for _, name := range []string{cleanListText(long, listedNameMax), long} {
		res := NewRequestPluginInstall(h).Execute(context.Background(), json.RawMessage(listedRequest("m1", name)))
		if !strings.Contains(res.Output, `"declined"`) {
			t.Fatalf("%+v", res)
		}
	}
	if cards != 1 {
		t.Fatalf("%d cards for one refused entry", cards)
	}
}

func TestRequestPluginInstallListFormSaysWhetherTheInstalledOneIsOn(t *testing.T) {
	h := listHost([]ListedMarketplace{{ID: "m1", Name: "L", Plugins: []ListedEntry{
		{Name: "own", Status: ListedInstalled, InstalledPluginID: "p1"}, {Name: "covered", Status: ListedInstalled, CoveredBy: "Other"}}}}, nil)
	h.Installed = func(context.Context) ([]InstalledPlugin, error) {
		return []InstalledPlugin{{ID: "p1", Name: "own", Active: false}, {ID: "p2", Name: "Other", Active: true}}, nil
	}
	h.Ask = func(context.Context, string, PluginInstallCard) (PluginInstallReply, error) {
		t.Fatal("card opened")
		return PluginInstallReply{}, nil
	}
	for name, want := range map[string]string{"own": `"active":false`, "covered": `"active":true`} {
		if res := NewRequestPluginInstall(h).Execute(context.Background(), json.RawMessage(listedRequest("m1", name))); !strings.Contains(res.Output, want) {
			t.Fatalf("%s: %+v", name, res)
		}
	}
}
