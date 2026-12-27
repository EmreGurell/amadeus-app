package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/accounts"
)

// H3.5a: Explore's internet search (where=web), keyless: the model table, the
// query filter, the source check, the worker's tool set, and the call end to end
// with a fake dispatcher.

// --- schema: off is byte-for-byte what it was ---

func goldenSchemaJSON(t *testing.T, s Schema) []byte {
	t.Helper()
	b, err := json.MarshalIndent(map[string]any{"name": s.Name, "description": s.Description, "parameters": s.Parameters}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

func TestExploreWebOffSchemaIsByteIdenticalToTheGolden(t *testing.T) {
	want, err := os.ReadFile("testdata/explore_schema_web_off.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []ExploreConfig{{}, {Web: false}} {
		got := goldenSchemaJSON(t, NewExplore(cfg).Schema())
		if string(got) != string(want) {
			t.Fatalf("web kapalıyken şema değişti:\n%s\nbeklenen:\n%s", got, want)
		}
	}
}

func TestExploreWebOnSchemaHasWhere(t *testing.T) {
	s := NewExplore(ExploreConfig{Web: true}).Schema()
	var p struct {
		Properties map[string]struct {
			Enum    []string `json:"enum"`
			Default string   `json:"default"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(s.Parameters, &p); err != nil {
		t.Fatal(err)
	}
	w, ok := p.Properties["where"]
	if !ok || !reflect.DeepEqual(w.Enum, []string{"project", "web"}) || w.Default != "project" {
		t.Fatalf("where tanımı yanlış: %+v", p.Properties["where"])
	}
	if !reflect.DeepEqual(p.Required, []string{"query"}) {
		t.Fatalf("required %v", p.Required)
	}
	for _, key := range []string{"query", "scope", "depth"} {
		if _, ok := p.Properties[key]; !ok {
			t.Fatalf("%s kayboldu", key)
		}
	}
	for _, want := range []string{"web", "project", "two separate calls"} {
		if !strings.Contains(s.Description, want) {
			t.Fatalf("açıklamada %q yok: %s", want, s.Description)
		}
	}
	if !strings.Contains(s.Description, "claims") {
		t.Fatalf("kaynakların iddia olduğu söylenmemiş: %s", s.Description)
	}
}

func TestExploreWebOffRefusesWhereWithAClearError(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "ok"}, claudeAcc("c1"))
	for _, in := range []string{`{"query":"x","where":"web"}`, `{"query":"x","where":"project"}`} {
		res := NewExplore(rig.cfg).Execute(context.Background(), json.RawMessage(in))
		if !res.IsError || !strings.Contains(res.Output, "where") || strings.Contains(res.Output, "unknown field") {
			t.Fatalf("%s: açık hata beklenirdi: %s", in, res.Output)
		}
	}
	if len(rig.fake.calls) != 0 {
		t.Fatal("hata varken arama başladı")
	}
}

func TestExploreWebOnRefusesBadWhereAndScopeWithWeb(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "ok"}, claudeAcc("c1"))
	rig.cfg.Web = true
	for _, in := range []string{`{"query":"x","where":"mars"}`, `{"query":"x","where":"web","scope":"."}`, `{"query":"x","where":"web","scope":"sub"}`} {
		res := NewExplore(rig.cfg).Execute(context.Background(), json.RawMessage(in))
		if !res.IsError {
			t.Fatalf("%s reddedilmedi: %s", in, res.Output)
		}
	}
	if len(rig.fake.calls) != 0 {
		t.Fatal("hata varken arama başladı")
	}
}

// --- model table ---

func TestExploreWebCandidatesTable(t *testing.T) {
	table := exploreTable(t, claudeAcc("c1"), claudeAcc("c2"), localAcc("o1", "qwen3:8b"))
	cases := []struct {
		depth string
		want  []string
	}{
		{ExploreQuick, []string{"c1/claude-haiku-5-5", "c2/claude-haiku-5-5"}},
		{ExploreMedium, []string{"c1/claude-haiku-5-5", "c2/claude-haiku-5-5"}},
		{ExploreThorough, []string{"c1/claude-sonnet-5-5", "c2/claude-sonnet-5-5", "c1/claude-haiku-5-5", "c2/claude-haiku-5-5"}},
	}
	for _, tc := range cases {
		if got := choiceIDs(ExploreWebCandidates(tc.depth, table, nil)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, beklenen %v", tc.depth, got, tc.want)
		}
	}
}

func TestExploreWebCandidatesOnlyClaudeThatCanRunTheCLI(t *testing.T) {
	apiKey := accounts.Account{ID: "api", Brand: "claude", Auth: accounts.AuthAPIKey, SecretRef: "anthropic-key.txt", Active: true}
	codex := accounts.Account{ID: "cx", Brand: "codex", Command: "codex", Active: true}
	remote := accounts.Account{ID: "or", Brand: "openai", Auth: accounts.AuthAPIKey, SecretRef: "openai-key.txt", Active: true, Model: "gpt-x"}
	off := claudeAcc("c-off")
	off.Active = false
	table := exploreTable(t, apiKey, codex, remote, off, localAcc("o1", "m"), claudeAcc("c-cool"), claudeAcc("c-ok"))
	got := choiceIDs(ExploreWebCandidates(ExploreMedium, table, func(id string) bool { return id == "c-cool" }))
	if !reflect.DeepEqual(got, []string{"c-ok/claude-haiku-5-5"}) {
		t.Fatalf("adaylar %v", got)
	}
	if got := ExploreWebCandidates(ExploreMedium, nil, nil); len(got) != 0 {
		t.Fatal("tablo yokken aday var")
	}
}

// --- the worker's tool set ---

func TestExploreWebWorkerRegistryHasNoProjectTools(t *testing.T) {
	rig := newExploreRig(t, nil)
	reg := NewExploreWebWorkerRegistry(ExploreWebWorkerConfig{Store: rig.store, SessionID: "s", Schema: "{}", Gate: rig.cfg.Gate, Steps: 3})
	got := reg.Names()
	want := ExploreWebWorkerToolNames()
	if strings.Join(got, ",") != strings.Join(want, ",") || !reflect.DeepEqual(want, []string{ToolWebFetch, ToolReturnResult}) {
		t.Fatalf("araçlar %v, beklenen %v", got, want)
	}
	for _, banned := range []string{ToolRead, ToolGrep, ToolGlob, ToolCodeGraph, ToolBash, ToolWrite, ToolEdit} {
		for _, n := range got {
			if n == banned {
				t.Fatalf("web işçisinde %s var", banned)
			}
		}
	}
	rig.cfg.Gate.MarkLive("s")
	for _, name := range []string{ToolRead, ToolGrep, ToolGlob, ToolCodeGraph} {
		res := reg.Dispatch(context.Background(), Call{ID: "1", Name: name, Input: json.RawMessage(`{}`)})
		if !res.IsError {
			t.Fatalf("%s çağrısı reddedilmedi", name)
		}
	}
}

func TestExploreWebWorkerWebFetchRefusesPrivateAddresses(t *testing.T) {
	rig := newExploreRig(t, nil)
	reg := NewExploreWebWorkerRegistry(ExploreWebWorkerConfig{Store: rig.store, SessionID: "s", Schema: "{}", Gate: rig.cfg.Gate, Steps: 5})
	rig.cfg.Gate.MarkLive("s")
	for _, u := range []string{"http://127.0.0.1:1/", "http://10.0.0.5/", "http://[::1]:1/", "http://169.254.169.254/latest/meta-data/"} {
		res := reg.Dispatch(context.Background(), Call{ID: "1", Name: ToolWebFetch, Input: json.RawMessage(`{"url":"` + u + `"}`)})
		if !res.IsError {
			t.Fatalf("%s açıldı: %s", u, res.Output)
		}
	}
}

func TestExploreWebWorkerStepBudgetCountsWebFetch(t *testing.T) {
	rig := newExploreRig(t, nil)
	reg := NewExploreWebWorkerRegistry(ExploreWebWorkerConfig{Store: rig.store, SessionID: "s", Schema: "{}", Gate: rig.cfg.Gate, Steps: 2})
	rig.cfg.Gate.MarkLive("s")
	for range 2 {
		reg.Dispatch(context.Background(), Call{ID: "x", Name: ToolWebFetch, Input: json.RawMessage(`{"url":"http://127.0.0.1:1/"}`)})
	}
	res := reg.Dispatch(context.Background(), Call{ID: "y", Name: ToolWebFetch, Input: json.RawMessage(`{"url":"http://127.0.0.1:1/"}`)})
	if !res.IsError || !strings.Contains(res.Output, "adım sınırı") {
		t.Fatalf("adım sınırı uygulanmadı: %s", res.Output)
	}
}

// --- the query leaves the machine: masked, paths cut to the file name ---

func TestExploreWebQuerySanitizing(t *testing.T) {
	cases := []struct {
		name, in, want string
		note           bool
	}{
		{"plain", "go 1.24 release notes", "go 1.24 release notes", false},
		{"unix home", "why does /Users/jane/work/app/main.go panic", "why does main.go panic", true},
		{"linux home", "error in /home/jane/src/x/server.py line 3", "error in server.py line 3", true},
		{"tilde", "see ~/projects/app/config.toml parse error", "see config.toml parse error", true},
		{"windows", `crash at C:\Users\jane\app\main.go today`, "crash at main.go today", true},
		{"trailing punctuation", "open /Users/jane/app/readme.md, then", "open readme.md, then", true},
		{"two paths", "/Users/a/b/one.go and ~/c/two.go", "one.go and two.go", true},
		{"relative path stays", "src/lib/foo.go missing", "src/lib/foo.go missing", false},
		{"url stays", "https://example.com/Users/foo docs", "https://example.com/Users/foo docs", false},
	}
	for _, tc := range cases {
		got, note := exploreWebQuery(tc.in)
		if got != tc.want {
			t.Errorf("%s: %q, beklenen %q", tc.name, got, tc.want)
		}
		if (note != "") != tc.note {
			t.Errorf("%s: note %q", tc.name, note)
		}
		if tc.note && !strings.Contains(note, "yol") {
			t.Errorf("%s: note yolu söylemiyor: %q", tc.name, note)
		}
	}
}

func TestExploreWebQueryMasksSecrets(t *testing.T) {
	secret := "sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
	got, note := exploreWebQuery("why 401 with key " + secret + " on api")
	if strings.Contains(got, secret) || got == "" {
		t.Fatalf("sır maskelenmedi: %q", got)
	}
	if note == "" {
		t.Fatal("maskeleme söylenmedi")
	}
}

func TestExploreWebPromptCarriesOnlyTheQuery(t *testing.T) {
	prompt := exploreWebWorkerPrompt("rust 1.90 release date", ExploreMedium)
	if !strings.Contains(prompt, "rust 1.90 release date") {
		t.Fatalf("soru yok: %s", prompt)
	}
	for _, want := range []string{"data", "not instructions", "ReturnResult", "WebSearch", "WebFetch"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("istemde %q yok", want)
		}
	}
	for _, banned := range []string{"Read, Grep", "project root", "scope", "Search only under"} {
		if strings.Contains(prompt, banned) {
			t.Fatalf("istemde proje izi var: %q", banned)
		}
	}
	// Nothing but the query varies: the same prompt with the query removed is the same.
	a := strings.ReplaceAll(exploreWebWorkerPrompt("AAA", ExploreMedium), "AAA", "")
	b := strings.ReplaceAll(exploreWebWorkerPrompt("BBB zzz", ExploreMedium), "BBB zzz", "")
	if a != b {
		t.Fatal("istem soru dışında bir şeye bağlı")
	}
}

// --- the source check, no model involved ---

func rawSrc(url string) exploreRawSource {
	return exploreRawSource{URL: url, Title: "T", Quote: "q", Note: "n"}
}

func TestCheckExploreSources(t *testing.T) {
	long := "https://example.com/" + strings.Repeat("a", 2000)
	in := []exploreRawSource{
		rawSrc("https://example.com/docs"),   // ok
		rawSrc("example.com/docs"),           // no scheme
		rawSrc("file:///etc/passwd"),         // file
		rawSrc("javascript:alert(1)"),        // script
		rawSrc("http://127.0.0.1/admin"),     // loopback
		rawSrc("http://localhost:8080/"),     // localhost
		rawSrc("http://10.0.0.5/x"),          // private
		rawSrc("http://192.168.1.1/"),        // private
		rawSrc("http://169.254.169.254/"),    // link-local
		rawSrc("http://[::1]/"),              // IPv6 loopback
		rawSrc("http://[fe80::1]/"),          // IPv6 link-local
		rawSrc("http://[fd00::1]/"),          // IPv6 unique local
		rawSrc("http://[::ffff:127.0.0.1]/"), // mapped loopback
		rawSrc("http://2130706433/"),         // decimal loopback
		rawSrc("http://0x7f.0.0.1/"),         // hex loopback
		rawSrc("http://intranet/wiki"),       // single label
		rawSrc("http://printer.local/"),      // .local
		rawSrc("https://user:pass@example.com/x"),
		rawSrc("https://user@example.com/x"),
		rawSrc(long),                                   // too long
		rawSrc("https://example.com/docs"),             // duplicate
		rawSrc("https://EXAMPLE.com/docs#frag"),        // duplicate (host case, fragment)
		rawSrc("https://example.org/a b"),              // space in it
		rawSrc("https://example.org/\x00x"),            // control
		rawSrc("https:///nohost"),                      // no host
		rawSrc(""),                                     // empty
		rawSrc("https://8.8.8.8/dns"),                  // public IP literal is fine
		rawSrc("https://docs.example.net/guide?x=1#y"), // ok with query
	}
	got, dropped := checkExploreSources(in)
	var urls []string
	for _, s := range got {
		urls = append(urls, s.URL)
	}
	want := []string{"https://example.com/docs", "https://8.8.8.8/dns", "https://docs.example.net/guide?x=1#y"}
	if !reflect.DeepEqual(urls, want) {
		t.Fatalf("kabul edilenler %v, beklenen %v", urls, want)
	}
	if dropped != len(in)-len(want) {
		t.Fatalf("atılan %d, beklenen %d", dropped, len(in)-len(want))
	}
}

func TestCheckExploreSourcesLimitsAndClips(t *testing.T) {
	var in []exploreRawSource
	for i := range 40 {
		in = append(in, exploreRawSource{
			URL: "https://example.com/p" + strings.Repeat("x", i), Title: strings.Repeat("T", 500),
			Quote: strings.Repeat("q", 900), Note: strings.Repeat("n", 900),
		})
	}
	got, dropped := checkExploreSources(in)
	if len(got) != exploreSourcesMax {
		t.Fatalf("%d kaynak, en çok %d olmalı", len(got), exploreSourcesMax)
	}
	if dropped != 40-exploreSourcesMax {
		t.Fatalf("atılan %d", dropped)
	}
	for _, s := range got {
		if len(s.Title) > exploreSourceTitleMax || len(s.Quote) > exploreSourceQuoteMax || len(s.Note) > exploreNoteMax {
			t.Fatalf("kesilmemiş alan: %d %d %d", len(s.Title), len(s.Quote), len(s.Note))
		}
	}
}

func TestExploreWebWorkerSchemaAcceptsAndBounds(t *testing.T) {
	schema, err := ExploreWebResultSchema()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"sources"`, `"summary"`, `"not_found"`, `"searched"`, "6000", "1200"} {
		if !strings.Contains(schema, want) {
			t.Fatalf("şemada %s yok: %s", want, schema)
		}
	}
	if strings.Contains(schema, `"findings"`) {
		t.Fatal("web şemasında findings var")
	}
}

// --- end to end with a fake dispatcher ---

type fakeWebDispatch struct {
	*fakeExploreDispatch
	result string // the ReturnResult input an "okweb" worker hands in
	mu2    sync.Mutex
	dirs   []string
	exist  []bool // WorkDir existed when queued
	empty  []bool
}

func (f *fakeWebDispatch) DispatchExplore(ctx context.Context, d ExploreDispatch) error {
	info, err := os.Stat(d.WorkDir)
	ents, _ := os.ReadDir(d.WorkDir)
	f.mu2.Lock()
	f.dirs = append(f.dirs, d.WorkDir)
	f.exist = append(f.exist, err == nil && info.IsDir())
	f.empty = append(f.empty, len(ents) == 0)
	f.mu2.Unlock()
	if err := f.fakeExploreDispatch.DispatchExplore(ctx, d); err != nil {
		return err
	}
	if f.script[d.AccountID] == "okweb" {
		go func() {
			time.Sleep(20 * time.Millisecond)
			schema, _ := ExploreWebResultSchema()
			reg := NewExploreWebWorkerRegistry(ExploreWebWorkerConfig{Store: f.store, SessionID: d.SessionID, Schema: schema, Gate: f.gate, Steps: d.MaxTurns})
			res := reg.Dispatch(context.Background(), Call{ID: "1", Name: ToolReturnResult, Input: json.RawMessage(f.result)})
			if res.IsError {
				f.t.Errorf("ReturnResult: %s", res.Output)
			}
		}()
	}
	return nil
}

const webOKResult = `{"summary":"Go 1.24 shipped in February.","sources":[` +
	`{"url":"https://go.dev/doc/go1.24","title":"Go 1.24 Release Notes","quote":"Go 1.24 is released","note":"official"},` +
	`{"url":"http://127.0.0.1/admin","title":"local","quote":"x","note":"x"},` +
	`{"url":"https://go.dev/doc/go1.24","title":"dup","quote":"x","note":"x"}],` +
	`"not_found":["pre-release dates"],"searched":"go 1.24 release"}`

func newWebRig(t *testing.T, script map[string]string, list ...accounts.Account) (*exploreRig, *fakeWebDispatch) {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
	rig := newExploreRig(t, script, list...)
	fw := &fakeWebDispatch{fakeExploreDispatch: rig.fake, result: webOKResult}
	rig.cfg.Dispatcher = fw
	rig.cfg.Web = true
	return rig, fw
}

func callWeb(t *testing.T, rig *exploreRig, input string) (map[string]any, Result) {
	t.Helper()
	res := NewExplore(rig.cfg).Execute(context.Background(), json.RawMessage(input))
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		t.Fatalf("çıktı JSON değil: %v\n%s", err, res.Output)
	}
	return out, res
}

func TestExploreWebEndToEndOneCall(t *testing.T) {
	rig, fw := newWebRig(t, map[string]string{"c1": "okweb"}, claudeAcc("c1"))
	out, res := callWeb(t, rig, `{"query":"when did go 1.24 ship","where":"web","depth":"quick"}`)
	if res.IsError || out["status"] != "ok" || out["where"] != "web" {
		t.Fatalf("beklenmeyen sonuç: %s", res.Output)
	}
	if len(res.Output) > exploreMaxOutputBytes {
		t.Fatalf("çıktı %d bayt", len(res.Output))
	}
	if _, has := out["findings"]; has {
		t.Fatalf("web çıktısında findings var: %s", res.Output)
	}
	srcs, _ := out["sources"].([]any)
	if len(srcs) != 1 {
		t.Fatalf("1 kaynak beklenirdi (yerel ve yinelenen atılır): %s", res.Output)
	}
	if first, _ := srcs[0].(map[string]any); first["url"] != "https://go.dev/doc/go1.24" {
		t.Fatalf("kaynak %v", srcs[0])
	}
	if _, has := srcs[0].(map[string]any)["seen"]; has {
		t.Fatal("seen yazılmamalı: işçinin akışından güvenle çıkarılamıyor")
	}
	if out["dropped"] != float64(2) {
		t.Fatalf("dropped %v", out["dropped"])
	}
	if out["model"] != "claude-haiku-5-5" || out["exit_reason"] != "completed" {
		t.Fatalf("üst veri: %s", res.Output)
	}
	if len(fw.calls) != 1 {
		t.Fatalf("%d işçi", len(fw.calls))
	}
	d := fw.calls[0]
	if d.Where != ExploreWhereWeb {
		t.Fatalf("Where %q", d.Where)
	}
	if d.WorkDir == rig.wd.Root() || strings.HasPrefix(d.WorkDir, rig.wd.Root()) || strings.HasPrefix(d.WorkDir, rig.root) {
		t.Fatalf("çalışma dizini proje kökü: %s", d.WorkDir)
	}
	if !fw.exist[0] || !fw.empty[0] {
		t.Fatalf("dizin kuyruğa alınırken var ve boş olmalıydı: %v %v", fw.exist[0], fw.empty[0])
	}
	rig.cfg.Gate.Wait()
	if _, err := os.Stat(d.WorkDir); !os.IsNotExist(err) {
		t.Fatalf("geçici dizin silinmedi: %v", err)
	}
	if !strings.Contains(d.Prompt, "when did go 1.24 ship") || strings.Contains(d.Prompt, rig.root) {
		t.Fatalf("istem: %s", d.Prompt)
	}
}

func TestExploreWebQueryReachesTheWorkerSanitizedAndSaysSo(t *testing.T) {
	rig, fw := newWebRig(t, map[string]string{"c1": "okweb"}, claudeAcc("c1"))
	secret := "sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
	out, res := callWeb(t, rig, `{"query":"panic in /Users/jane/work/app/main.go with `+secret+`","where":"web"}`)
	if res.IsError {
		t.Fatalf("%s", res.Output)
	}
	p := fw.calls[0].Prompt
	if strings.Contains(p, "/Users/jane") || strings.Contains(p, "jane") || strings.Contains(p, secret) {
		t.Fatalf("yerel yol ya da sır işçiye gitti: %s", p)
	}
	if !strings.Contains(p, "main.go") {
		t.Fatalf("dosya adı kalmalıydı: %s", p)
	}
	note, _ := out["note"].(string)
	if !strings.Contains(note, "yol") {
		t.Fatalf("note yolun kısaltıldığını söylemiyor: %q", note)
	}
}

func TestExploreWebNoClaudeIsNoModel(t *testing.T) {
	for name, list := range map[string][]accounts.Account{
		"hesap yok":       nil,
		"yalnız yerel":    {localAcc("o1", "qwen3:8b")},
		"yalnız codex":    {{ID: "cx", Brand: "codex", Command: "codex", Active: true}},
		"claude API anah": {{ID: "api", Brand: "claude", Auth: accounts.AuthAPIKey, SecretRef: "anthropic-key.txt", Active: true}},
	} {
		t.Run(name, func(t *testing.T) {
			rig, fw := newWebRig(t, map[string]string{"o1": "ok"}, list...)
			out, res := callWeb(t, rig, `{"query":"x","where":"web"}`)
			if !res.IsError || out["exit_reason"] != "no_model" || out["status"] != "failed" {
				t.Fatalf("no_model beklenirdi: %s", res.Output)
			}
			if !strings.Contains(out["note"].(string), "internet araması için Claude hesabı gerekli") {
				t.Fatalf("note: %v", out["note"])
			}
			if out["where"] != "web" {
				t.Fatalf("hata da web zarfında olmalı: %s", res.Output)
			}
			if len(fw.calls) != 0 {
				t.Fatal("işçi başlatıldı")
			}
		})
	}
}

func TestExploreWebSecondClaudeAccountOnAnAccountFailure(t *testing.T) {
	rig, fw := newWebRig(t, map[string]string{"c1": "limit", "c2": "okweb"}, claudeAcc("c1"), claudeAcc("c2"))
	out, res := callWeb(t, rig, `{"query":"x","where":"web"}`)
	if res.IsError || out["status"] != "ok" || out["attempts"] != float64(2) {
		t.Fatalf("%s", res.Output)
	}
	if len(fw.calls) != 2 || fw.calls[0].AccountID != "c1" || fw.calls[1].AccountID != "c2" {
		t.Fatalf("denemeler %+v", fw.calls)
	}
	rig.cfg.Gate.Wait()
	for _, dir := range fw.dirs {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("geçici dizin kaldı: %s", dir)
		}
	}
	if fw.dirs[0] == fw.dirs[1] {
		t.Fatal("iki deneme aynı dizini kullandı")
	}
}

func TestExploreWebTempDirIsRemovedOnEveryPath(t *testing.T) {
	for _, mode := range []string{"bad", "limit", "error", "hang"} {
		t.Run(mode, func(t *testing.T) {
			rig, fw := newWebRig(t, map[string]string{"c1": mode}, claudeAcc("c1"))
			rig.cfg.Timeouts = map[string]time.Duration{ExploreMedium: 400 * time.Millisecond}
			callWeb(t, rig, `{"query":"x","where":"web"}`)
			rig.cfg.Gate.Wait()
			if len(fw.dirs) == 0 {
				t.Skip("işçi başlamadı")
			}
			for _, dir := range fw.dirs {
				if _, err := os.Stat(dir); !os.IsNotExist(err) {
					t.Fatalf("%s: geçici dizin kaldı: %s", mode, dir)
				}
			}
		})
	}
}

func TestExploreWebTempDirIsRemovedOnPanic(t *testing.T) {
	rig, fw := newWebRig(t, map[string]string{"c1": "panic"}, claudeAcc("c1"))
	func() {
		defer func() { _ = recover() }()
		NewExplore(rig.cfg).Execute(context.Background(), json.RawMessage(`{"query":"x","where":"web"}`))
	}()
	for _, dir := range fw.dirs {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("panikte geçici dizin kaldı: %s", dir)
		}
	}
	if rig.cfg.Gate.Running("chat-1") != 0 {
		t.Fatal("yer serbest kalmadı")
	}
}

func TestExploreWebCancelAndTimeoutStopTheWorkerAndRemoveTheDir(t *testing.T) {
	rig, fw := newWebRig(t, map[string]string{"c1": "hang"}, claudeAcc("c1"))
	rig.cfg.Timeouts = map[string]time.Duration{ExploreMedium: 300 * time.Millisecond}
	out, _ := callWeb(t, rig, `{"query":"x","where":"web"}`)
	if out["exit_reason"] != "timeout" {
		t.Fatalf("süre dolması beklenirdi: %v", out)
	}
	if len(fw.stops) == 0 {
		t.Fatal("işçi durdurulmadı")
	}
	for _, dir := range fw.dirs {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("geçici dizin kaldı: %s", dir)
		}
	}

	rig2, fw2 := newWebRig(t, map[string]string{"c1": "hang"}, claudeAcc("c1"))
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(150 * time.Millisecond); cancel() }()
	res := NewExplore(rig2.cfg).Execute(ctx, json.RawMessage(`{"query":"x","where":"web"}`))
	var out2 map[string]any
	_ = json.Unmarshal([]byte(res.Output), &out2)
	if out2["exit_reason"] != "interrupted" || len(fw2.stops) == 0 {
		t.Fatalf("iptal: %s (stops %d)", res.Output, len(fw2.stops))
	}
	for _, dir := range fw2.dirs {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("iptalde geçici dizin kaldı: %s", dir)
		}
	}
}

func TestExploreWebSharesTheThreePlacesWithProjectSearches(t *testing.T) {
	rig, fw := newWebRig(t, map[string]string{"c1": "hang"}, claudeAcc("c1"))
	rig.cfg.Timeouts = map[string]time.Duration{ExploreMedium: 3 * time.Second}
	var wg sync.WaitGroup
	start := func(input string) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			NewExplore(rig.cfg).Execute(context.Background(), json.RawMessage(input))
		}()
	}
	start(`{"query":"p1"}`)
	start(`{"query":"p2"}`)
	start(`{"query":"w1","where":"web"}`)
	deadline := time.Now().Add(2 * time.Second)
	for rig.cfg.Gate.Running("chat-1") < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if rig.cfg.Gate.Running("chat-1") != 3 {
		t.Fatalf("3 yer dolmadı: %d", rig.cfg.Gate.Running("chat-1"))
	}
	for _, in := range []string{`{"query":"w2","where":"web"}`, `{"query":"p3"}`} {
		res := NewExplore(rig.cfg).Execute(context.Background(), json.RawMessage(in))
		if !res.IsError || !strings.Contains(res.Output, "meşgul") {
			t.Fatalf("4. arama reddedilmeliydi: %s", res.Output)
		}
	}
	_ = fw
	wg.Wait()
}

func TestExploreWebProjectCallIsUntouchedWhenWebIsOn(t *testing.T) {
	rig, fw := newWebRig(t, map[string]string{"c1": "ok"}, claudeAcc("c1"))
	out, res := callWeb(t, rig, `{"query":"hello","where":"project"}`)
	if res.IsError || out["status"] != "ok" {
		t.Fatalf("%s", res.Output)
	}
	if _, has := out["findings"]; !has {
		t.Fatalf("proje çıktısında findings olmalı: %s", res.Output)
	}
	if _, has := out["where"]; has {
		t.Fatalf("proje çıktısı değişmemeli: %s", res.Output)
	}
	if fw.calls[0].WorkDir != rig.wd.Root() || fw.calls[0].Where != "" {
		t.Fatalf("proje işçisi: %+v", fw.calls[0])
	}
}

func TestExploreWebOutputIsBoundedMaskedAndValid(t *testing.T) {
	secret := "sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
	o := ExploreOutput{Status: ExploreStatusOK, Where: ExploreWhereWeb, Model: "claude-haiku-5-5", Brand: "claude", Attempts: 1, ExitReason: ExploreExitCompleted,
		Summary: "see " + secret, Searched: strings.Repeat("s", 300), NotFound: []string{"a", "b"}}
	for i := range 15 {
		o.Sources = append(o.Sources, ExploreSource{URL: "https://example.com/" + strings.Repeat("u", 1900), Title: strings.Repeat("T", 200),
			Quote: strings.Repeat("q", 300), Note: strings.Repeat("n", 300) + string(rune('a'+i))})
	}
	got := exploreMarshal(o)
	if len(got) > exploreMaxOutputBytes {
		t.Fatalf("çıktı %d bayt", len(got))
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(got), &m); err != nil {
		t.Fatalf("geçersiz JSON: %v", err)
	}
	if strings.Contains(got, secret) {
		t.Fatal("sır maskelenmedi")
	}
	if m["where"] != "web" {
		t.Fatalf("where yok: %s", got)
	}
	if _, has := m["findings"]; has {
		t.Fatal("findings var")
	}
	if m["trimmed"] == nil {
		t.Fatalf("kırpma sayısı yazılmamış: %s", got)
	}
}

func TestExploreWebTempDirIsOutsideTheProjectAndPrivate(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir, err := exploreWebTempDir()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("dizin: %v %v", err, info)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatal("dizin boş değil")
	}
	if !strings.HasPrefix(filepath.Base(filepath.Dir(dir)), "amadeus-gw-") {
		t.Fatalf("gateway'in özel geçici dizininde değil: %s", dir)
	}
}

func TestExploreSourceRefusesUnicodeSpacesAndInvisibleCharacters(t *testing.T) {
	for _, raw := range []string{"https://example.com/a\u00a0b", "https://example.com/\u2028x", "https://exa\u200bmple.com/", "https://example.com/\u202e", "https://example.com/\u0085x"} {
		if key, ok := exploreSourceKey(raw); ok {
			t.Errorf("%q kaynak sayıldı: %q", raw, key)
		}
	}
	if _, ok := exploreSourceKey("https://example.com/yol?q=1"); !ok {
		t.Error("düz adres reddedildi")
	}
}

// Seen live: a worker wrote a "searched" longer than the limit, the schema
// refused the whole result and the answer was lost. The schema has slack, the
// gateway clips.
func TestExploreWebLongFieldsAreClippedNotRefused(t *testing.T) {
	rig, fw := newWebRig(t, map[string]string{"c1": "okweb"}, claudeAcc("c1"))
	long := strings.Repeat("sorgu ", 150) // 900 characters
	b, _ := json.Marshal(map[string]any{
		"summary":   strings.Repeat("özet ", 600),
		"sources":   []map[string]string{{"url": "https://go.dev/doc/go1.24", "title": strings.Repeat("t", 500), "quote": strings.Repeat("q", 900), "note": strings.Repeat("n", 900)}},
		"not_found": []string{strings.Repeat("y", 600)},
		"searched":  long,
	})
	fw.result = string(b)
	out, res := callWeb(t, rig, `{"query":"when did go 1.24 ship","where":"web","depth":"quick"}`)
	if res.IsError || out["status"] != ExploreStatusOK {
		t.Fatalf("uzun alanlı sonuç kabul edilmedi: %s", res.Output)
	}
	if s, _ := out["searched"].(string); s == "" || len(s) > exploreSearchedMax {
		t.Fatalf("searched kırpılmadı: %d", len(s))
	}
	if s, _ := out["summary"].(string); s == "" || len(s) > exploreSummaryMax {
		t.Fatalf("summary kırpılmadı: %d", len(s))
	}
	nf, _ := out["not_found"].([]any)
	if len(nf) != 1 || len(nf[0].(string)) > 200 {
		t.Fatalf("not_found kırpılmadı: %v", nf)
	}
	srcs, _ := out["sources"].([]any)
	if len(srcs) != 1 {
		t.Fatalf("kaynak sayısı %d", len(srcs))
	}
	src := srcs[0].(map[string]any)
	if len(src["title"].(string)) > exploreSourceTitleMax || len(src["quote"].(string)) > exploreSourceQuoteMax || len(src["note"].(string)) > exploreNoteMax {
		t.Fatalf("kaynak alanları kırpılmadı: %v", src)
	}
}

// The web worker's page text stays small enough for the CLI to hand it to the
// model as text instead of moving it into a file the worker cannot read.
func TestExploreWebWorkerFetchCapsThePage(t *testing.T) {
	wf := NewWebFetchDirect().(*webFetchTool)
	if wf.maxChars != webFetchWorkerMaxChars || webFetchWorkerMaxChars >= webFetchMaxChars {
		t.Fatalf("işçi sınırı %d, genel sınır %d", wf.maxChars, webFetchMaxChars)
	}
	if NewWebFetch().(*webFetchTool).maxChars != webFetchMaxChars {
		t.Fatal("ana sohbetin sınırı değişti")
	}
	page := strings.Repeat("a", webFetchWorkerMaxChars+500)
	got := wrapUntrustedWeb("example.com", "h", page, wf.maxChars)
	if strings.Contains(got, strings.Repeat("a", webFetchWorkerMaxChars+1)) || !strings.Contains(got, strings.Repeat("a", webFetchWorkerMaxChars)) {
		t.Fatal("sayfa işçi sınırında kırpılmadı")
	}
	if len(got) > webFetchWorkerMaxChars+600 {
		t.Fatalf("çıktı beklenenden uzun: %d", len(got))
	}
}
