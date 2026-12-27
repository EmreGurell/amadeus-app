//go:build unix

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// H7.3d-1: Artifact - its input, the read gate its path goes through
// (SendFileToUser's), the card for a private key, the versions, the bounds,
// what is shown of a call, and that nothing is left of one that did not go.

// artifactFixture is an Artifact tool on an in-memory store beside a
// sendFixture, whose folders, clock, cards and snapshots it uses.
type artifactFixture struct {
	*sendFixture
	host      *ArtifactHost
	versions  map[string]int
	titles    []string
	shown     []Artifact
	failStore error
}

func newArtifactFixture(t *testing.T) *artifactFixture {
	t.Helper()
	f := &artifactFixture{sendFixture: newSendFixture(t), versions: map[string]int{}}
	check := func(id string) error {
		if id != "" && f.versions[id] == 0 {
			return ErrArtifactUnknown
		}
		return nil
	}
	f.host = &ArtifactHost{
		SessionID: "s1", Limiter: &ArtifactLimiter{}, Now: f.sendFixture.host.Now,
		Snapshot: f.sendFixture.host.Snapshot, Classify: f.sendFixture.host.Classify, Confirm: f.sendFixture.host.Confirm,
		Check: check,
		Store: func(id, title string, body io.Reader) (StoredArtifact, error) {
			if f.failStore != nil {
				return StoredArtifact{}, f.failStore
			}
			if err := check(id); err != nil {
				return StoredArtifact{}, err
			}
			data, err := io.ReadAll(body)
			if err != nil {
				return StoredArtifact{}, err
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if id == "" {
				id = fmt.Sprintf("art_%016d", len(f.versions)+1)
			}
			f.versions[id]++
			f.storeN++
			att := fmt.Sprintf("att%d", f.storeN)
			f.stored[att] = string(data)
			f.titles = append(f.titles, title)
			return StoredArtifact{ArtifactID: id, Version: f.versions[id], AttachmentID: att, Size: int64(len(data))}, nil
		},
		Release: func(id string) { f.sendFixture.host.Release([]string{id}) },
		Publish: func(_ context.Context, a Artifact) error {
			if f.publish != nil {
				return f.publish
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			f.shown = append(f.shown, a)
			return nil
		},
	}
	return f
}

func (f *artifactFixture) tool() *artifactTool { return NewArtifact(f.wd, f.host).(*artifactTool) }

func artifactInput(fields map[string]any) json.RawMessage {
	in := map[string]any{"action": "publish", "title": "Rapor"}
	for k, v := range fields {
		if v == nil {
			delete(in, k)
			continue
		}
		in[k] = v
	}
	data, _ := json.Marshal(in)
	return data
}

func (f *artifactFixture) call(fields map[string]any) Result {
	return f.tool().Execute(context.Background(), artifactInput(fields))
}

// none checks that a refused call left nothing behind.
func (f *artifactFixture) none(t *testing.T, res Result) {
	t.Helper()
	if !res.IsError {
		t.Fatalf("went: %+v", res)
	}
	if len(f.shown) != 0 || len(f.stored) != 0 || f.snapshots != f.closed() {
		t.Fatalf("refused (%s) but published %d, stored %d, snapshots %d of %d closed", res.Output, len(f.shown), len(f.stored), f.closed(), f.snapshots)
	}
}

type artifactResult struct {
	Published  bool   `json:"published"`
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
}

func artifactOK(t *testing.T, res Result) artifactResult {
	t.Helper()
	var out artifactResult
	if res.IsError || json.Unmarshal([]byte(res.Output), &out) != nil || !out.Published {
		t.Fatalf("result %+v", res)
	}
	return out
}

func TestArtifactPublishThenUpdate(t *testing.T) {
	f := newArtifactFixture(t)
	// The content goes as the model wrote it: not masked, not trimmed.
	page := "<!doctype html>\n<p>password=hunter2x</p>\n"
	first := artifactOK(t, f.call(map[string]any{"html": page, "title": " Haftalık\nrapor token=SAHTE0000SAHTE0000 "}))
	if first.Version != 1 || first.ArtifactID == "" {
		t.Fatalf("%+v", first)
	}
	second := artifactOK(t, f.call(map[string]any{"action": "update", "artifact_id": first.ArtifactID, "html": "<p>iki</p>", "title": "İkinci"}))
	if second.Version != 2 || second.ArtifactID != first.ArtifactID {
		t.Fatalf("%+v", second)
	}
	if len(f.cards) != 0 || len(f.shown) != 2 {
		t.Fatalf("cards %v, published %d", f.cards, len(f.shown))
	}
	a := f.shown[0]
	if !strings.HasPrefix(a.ID, "uar_") || a.ID == f.shown[1].ID || a.Title != "Haftalık rapor token=[gizlendi]" || !a.At.Equal(f.now) ||
		a.Version != 1 || a.Size != int64(len(page)) || f.stored[a.AttachmentID] != page || f.titles[0] != a.Title {
		t.Fatalf("published %+v, stored %q", a, f.stored[a.AttachmentID])
	}
	if res := f.call(map[string]any{"html": "<p>x</p>"}); strings.Contains(res.Output, "att") {
		t.Fatalf("the model got an attachment id: %s", res.Output)
	}
}

func TestArtifactInput(t *testing.T) {
	ok := "<p>a</p>"
	for _, tc := range []struct {
		name, input, want string
	}{
		{"html and path", string(artifactInput(map[string]any{"html": ok, "path": "a.html"})), "tam olarak biri"},
		{"neither", string(artifactInput(nil)), "tam olarak biri"},
		{"empty html", string(artifactInput(map[string]any{"html": ""})), "boş"},
		{"blank html", string(artifactInput(map[string]any{"html": " \n\t"})), "boş"},
		{"nul in html", string(artifactInput(map[string]any{"html": "a\x00b"})), "NUL"},
		{"html too large", string(artifactInput(map[string]any{"html": strings.Repeat("a", ArtifactMaxBytes+1)})), "2 MB"},
		{"not utf-8", `{"action":"publish","title":"a","html":"` + "a\xffb" + `"}`, "UTF-8"},
		{"raw input too large", `{"action":"publish","title":"a","html":"` + strings.Repeat("a", ArtifactInputMaxBytes) + `"}`, "girdi en çok"},
		{"no action", string(artifactInput(map[string]any{"action": nil, "html": ok})), "action"},
		{"other action", string(artifactInput(map[string]any{"action": "delete", "html": ok})), "action"},
		{"no title", string(artifactInput(map[string]any{"title": nil, "html": ok})), "title"},
		{"blank title", string(artifactInput(map[string]any{"title": " ​\n", "html": ok})), "title"},
		{"long title", string(artifactInput(map[string]any{"title": strings.Repeat("ş", ArtifactTitleMaxChars+1), "html": ok})), "80"},
		{"update without an id", string(artifactInput(map[string]any{"action": "update", "html": ok})), "artifact_id"},
		{"publish with an id", string(artifactInput(map[string]any{"artifact_id": "art_1", "html": ok})), "artifact_id"},
		{"unknown field", string(artifactInput(map[string]any{"html": ok, "public": true})), "public"},
		{"not an object", `[]`, "invalid_input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newArtifactFixture(t)
			res := f.tool().Execute(context.Background(), json.RawMessage(tc.input))
			f.none(t, res)
			if !strings.Contains(res.Output, tc.want) || !strings.Contains(res.Output, ClassInvalidInput) || len(f.cards) != 0 {
				t.Fatalf("output %.300q, want %q; cards %v", res.Output, tc.want, f.cards)
			}
		})
	}
	// The bounds themselves go, every byte of the page escaped in the call.
	f := newArtifactFixture(t)
	artifactOK(t, f.call(map[string]any{"title": strings.Repeat("ş", ArtifactTitleMaxChars), "html": strings.Repeat("\"", ArtifactMaxBytes-100)}))
	artifactOK(t, f.call(map[string]any{"html": strings.Repeat("ş", ArtifactMaxBytes/2)}))
}

// An artifact of another chat and one that is not at all read the same, with
// no card and before the file is looked at.
func TestArtifactUpdateOfAnUnknownOne(t *testing.T) {
	f := newArtifactFixture(t)
	outside := f.write(t, filepath.Join(f.outside, "a.html"), "<p>a</p>")
	for _, fields := range []map[string]any{{"html": "<p>a</p>"}, {"html": privateKeyPage}, {"path": outside}, {"path": "yok.html"}} {
		fields["action"], fields["artifact_id"] = "update", "art_ffffffffffffffff"
		res := f.call(fields)
		f.none(t, res)
		if !strings.Contains(res.Output, ErrArtifactUnknown.Error()) || strings.Contains(res.Output, "art_") || len(f.cards) != 0 {
			t.Fatalf("%v: %s, cards %v", fields, res.Output, f.cards)
		}
	}
}

// The path goes through SendFileToUser's gate: what it never sends, nothing
// left behind, no card.
func TestArtifactPathNever(t *testing.T) {
	for _, tc := range []struct {
		name string
		path func(t *testing.T, f *artifactFixture) string
		want string
	}{
		{"txt", func(t *testing.T, f *artifactFixture) string { f.write(t, "a.txt", "<p>a</p>"); return "a.txt" }, ".html"},
		{"html then txt", func(t *testing.T, f *artifactFixture) string { f.write(t, "a.html.txt", "a"); return "a.html.txt" }, ".html"},
		{"txt outside: no card", func(t *testing.T, f *artifactFixture) string {
			return f.write(t, filepath.Join(f.outside, "a.txt"), "a")
		}, ".html"},
		{"env", func(t *testing.T, f *artifactFixture) string { f.write(t, ".env", "A=1"); return ".env" }, ""},
		{"env variant", func(t *testing.T, f *artifactFixture) string { f.write(t, ".env.html", "A=1"); return ".env.html" }, "ortam dosyası"},
		{"secret directory", func(t *testing.T, f *artifactFixture) string { f.write(t, ".ssh/a.html", "x"); return ".ssh/a.html" }, "gizli dosya"},
		{"symlink", func(t *testing.T, f *artifactFixture) string {
			target := f.write(t, "a.html", "<p>a</p>")
			if err := os.Symlink(target, filepath.Join(f.root, "b.html")); err != nil {
				t.Fatal(err)
			}
			return "b.html"
		}, "sembolik bağlantı"},
		{"symlink to txt", func(t *testing.T, f *artifactFixture) string {
			target := f.write(t, "a.txt", "a")
			if err := os.Symlink(target, filepath.Join(f.root, "b.html")); err != nil {
				t.Fatal(err)
			}
			return "b.html"
		}, "sembolik bağlantı"},
		{"directory", func(t *testing.T, f *artifactFixture) string { f.write(t, "d.html/a", "a"); return "d.html" }, "dizin"},
		{"missing", func(*testing.T, *artifactFixture) string { return "yok.html" }, "bulunamadı"},
		{"empty", func(t *testing.T, f *artifactFixture) string { f.write(t, "a.html", ""); return "a.html" }, "boş"},
		{"blank", func(t *testing.T, f *artifactFixture) string { f.write(t, "a.html", " \n"); return "a.html" }, "boş"},
		{"not utf-8", func(t *testing.T, f *artifactFixture) string { f.write(t, "a.html", "a\xffb"); return "a.html" }, "UTF-8"},
		{"too large", func(t *testing.T, f *artifactFixture) string {
			f.write(t, "a.html", strings.Repeat("a", ArtifactMaxBytes+1))
			return "a.html"
		}, "2 MB"},
		{"blank path", func(*testing.T, *artifactFixture) string { return " " }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newArtifactFixture(t)
			res := f.call(map[string]any{"path": tc.path(t, f)})
			f.none(t, res)
			if !strings.Contains(res.Output, tc.want) || len(f.cards) != 0 {
				t.Fatalf("output %q, want %q; cards %v", res.Output, tc.want, f.cards)
			}
		})
	}
	// Read's rules of the person hold.
	f := newArtifactFixture(t)
	f.write(t, "a.html", "<p>a</p>")
	refused := Fail(ClassDenied, "izin kuralı reddediyor")
	f.host.CheckRead = func(Call, string, bool) ReadVerdict { return ReadVerdict{Denied: &refused} }
	if res := f.call(map[string]any{"path": "a.html"}); res.Output != refused.Output || len(f.stored) != 0 {
		t.Fatalf("%+v", res)
	}
}

func TestArtifactPath(t *testing.T) {
	f := newArtifactFixture(t)
	f.write(t, "out/Rapor.HTM", "<p>dosya</p>")
	artifactOK(t, f.call(map[string]any{"path": "out/Rapor.HTM"}))
	if len(f.cards) != 0 || len(f.shown) != 1 || f.stored[f.shown[0].AttachmentID] != "<p>dosya</p>" || f.snapshots != 1 || f.closed() != 1 {
		t.Fatalf("cards %v, published %+v, snapshots %d of %d closed", f.cards, f.shown, f.closed(), f.snapshots)
	}

	// Outside, and a name that looks like a secret's: a card every time, with
	// the title and the real path; none to ask, refused whatever is there.
	outside := f.write(t, filepath.Join(f.outside, "a.html"), "<p>dış</p>")
	secret := f.write(t, "secrets.html", "<p>gizli</p>")
	for i, path := range []string{outside, outside, secret} {
		artifactOK(t, f.call(map[string]any{"path": path, "title": "Dış token=SAHTE0000SAHTE0000"}))
		if len(f.cards) != i+1 || !strings.Contains(f.cards[i], path+" (boyut bilinmiyor)") || !strings.Contains(f.cards[i], "Artifact") ||
			!strings.Contains(f.cards[i], "Dış token=[gizlendi]") {
			t.Fatalf("cards %v", f.cards)
		}
	}
	f.host.Confirm = nil
	for _, dir := range []string{f.outside, filepath.Join(f.root, "credentials")} {
		f.write(t, filepath.Join(dir, "a.html"), "<p>a</p>")
		there, missing := f.call(map[string]any{"path": filepath.Join(dir, "a.html")}), f.call(map[string]any{"path": filepath.Join(dir, "yok.html")})
		if !there.IsError || strings.ReplaceAll(there.Output, "a.html", "yok.html") != missing.Output {
			t.Fatalf("existence shows: %q / %q", there.Output, missing.Output)
		}
	}
	if len(f.shown) != 4 {
		t.Fatalf("published %d", len(f.shown))
	}

	// Said no: nothing goes.
	f = newArtifactFixture(t)
	outside = f.write(t, filepath.Join(f.outside, "a.html"), "<p>dış</p>")
	f.answer = false
	res := f.call(map[string]any{"path": outside})
	f.none(t, res)
	if !strings.Contains(res.Output, "reddetti") || len(f.cards) != 1 {
		t.Fatalf("%s, cards %v", res.Output, f.cards)
	}
}

const privateKeyPage = "<pre>-----BEGIN RSA PRIVATE " + "KEY-----\nuydurma</pre>"

// A private key in the page, wherever in it and however it came: one once-only
// card; nobody to ask, refused.
func TestArtifactPrivateKeyAsks(t *testing.T) {
	deep := "<p>" + strings.Repeat("a", 100<<10) + "</p>" + privateKeyPage
	for name, page := range map[string]string{"at the top": privateKeyPage, "deep": deep} {
		for _, by := range []string{"html", "path"} {
			t.Run(name+" "+by, func(t *testing.T) {
				f := newArtifactFixture(t)
				fields := map[string]any{"html": page}
				if by == "path" {
					f.write(t, "a.html", page)
					fields = map[string]any{"path": "a.html"}
				}
				confirm := f.host.Confirm
				f.host.Confirm = nil
				res := f.call(fields)
				f.none(t, res)
				if res.Code != CodeApprovalDenied || !strings.Contains(res.Output, "soracak kimse yok") {
					t.Fatalf("nobody to ask: %+v", res)
				}
				f.host.Confirm = confirm
				f.answer = false
				res = f.call(fields)
				f.none(t, res)
				if len(f.cards) != 1 || !strings.Contains(f.cards[0], "özel anahtar") || !strings.Contains(f.cards[0], "Rapor") {
					t.Fatalf("cards %v", f.cards)
				}
				f.answer = true
				artifactOK(t, f.call(fields))
				if len(f.cards) != 2 || f.stored[f.shown[0].AttachmentID] != page {
					t.Fatalf("cards %d", len(f.cards))
				}
			})
		}
	}
}

// What is shown of a call, and the card's input: never the page.
func TestArtifactShownInput(t *testing.T) {
	f := newArtifactFixture(t)
	tool := f.tool()
	for _, tc := range []struct{ in, want string }{
		{string(artifactInput(map[string]any{"html": "<p>şey</p>", "title": "a\npassword=hunter2x"})),
			`{"action":"publish","title":"a password=[gizlendi]","bytes":11}`},
		{string(artifactInput(map[string]any{"action": "update", "artifact_id": "art_1", "path": "out/a.html"})),
			`{"action":"update","title":"Rapor","artifact_id":"art_1","path":"out/a.html"}`},
		{string(artifactInput(map[string]any{"title": 5, "html": []int{1}, "extra": "gizli"})), `{"action":"publish"}`},
		{`{"html":"` + strings.Repeat("a", ArtifactInputMaxBytes) + `"}`, `{}`},
		{`[]`, `{}`},
		{``, `{}`},
	} {
		if got := string(ShownInput(tool, json.RawMessage(tc.in))); got != tc.want {
			t.Errorf("shown %.200s, want %s", got, tc.want)
		}
	}
	var input string
	f.host.Confirm = func(_ context.Context, call Call, _ string) (bool, string) {
		input = string(call.Input)
		return true, ""
	}
	artifactOK(t, f.call(map[string]any{"html": privateKeyPage}))
	if input == "" || strings.Contains(input, "uydurma") {
		t.Fatalf("card input %q", input)
	}
}

func TestArtifactBounds(t *testing.T) {
	// A turn's count is the tool's own.
	f := newArtifactFixture(t)
	tool := f.tool()
	small := artifactInput(map[string]any{"html": "<p>a</p>"})
	for range ArtifactTurnMax {
		artifactOK(t, tool.Execute(context.Background(), small))
	}
	if res := tool.Execute(context.Background(), small); !res.IsError || !strings.Contains(res.Output, "bu turda en çok 10") {
		t.Fatalf("%+v", res)
	}
	// The hour's number, across turns and updates alike, and it comes back.
	id := artifactOK(t, f.call(map[string]any{"html": "<p>a</p>"})).ArtifactID
	for len(f.shown) < ArtifactHourMax {
		artifactOK(t, f.call(map[string]any{"action": "update", "artifact_id": id, "html": "<p>a</p>"}))
	}
	// Past a bound nothing is asked.
	if res := f.call(map[string]any{"html": privateKeyPage}); !res.IsError || !strings.Contains(res.Output, "tavan 30") || len(f.cards) != 0 {
		t.Fatalf("%+v, cards %v", res, f.cards)
	}
	other := newArtifactFixture(t)
	other.host.Limiter, other.host.SessionID = f.host.Limiter, "s2"
	artifactOK(t, other.call(map[string]any{"html": "<p>a</p>"}))
	f.now = f.now.Add(time.Hour)
	artifactOK(t, f.call(map[string]any{"html": "<p>a</p>"}))

	// The hour's bytes.
	f = newArtifactFixture(t)
	big := map[string]any{"html": strings.Repeat("a", ArtifactMaxBytes)}
	for range ArtifactHourBytes / ArtifactMaxBytes {
		artifactOK(t, f.call(big))
	}
	if res := f.call(map[string]any{"html": "a"}); !res.IsError || !strings.Contains(res.Output, "20 MB") {
		t.Fatalf("%+v", res)
	}

	// As many live sessions as are kept: a new one is refused.
	f = newArtifactFixture(t)
	for i := range SendFileSessionsMax {
		if _, why := f.host.Limiter.take(fmt.Sprint("dolu", i), 1, f.now); why != "" {
			t.Fatal(why)
		}
	}
	res := f.call(map[string]any{"html": "a"})
	f.none(t, res)
	if !strings.Contains(res.Output, "şu an") {
		t.Fatal(res.Output)
	}
	// Two calls at once cannot pass the turn's bound together.
	f = newArtifactFixture(t)
	tool = f.tool()
	var wg sync.WaitGroup
	for range 3 * ArtifactTurnMax {
		wg.Go(func() { tool.Execute(context.Background(), small) })
	}
	wg.Wait()
	if len(f.shown) != ArtifactTurnMax {
		t.Fatalf("published %d", len(f.shown))
	}
}

// However a call ends without its page published - the store refusing it, the
// turn closed, cancelled, a panic - the copy is taken back and so are the
// bounds.
func TestArtifactTakesBackWhatDidNotGo(t *testing.T) {
	for _, when := range []string{"store", "publish", "cancelled before", "cancelled in the store", "panic"} {
		t.Run(when, func(t *testing.T) {
			f := newArtifactFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			store := f.host.Store
			switch when {
			case "store":
				f.failStore = errors.New("disk dolu")
			case "publish":
				f.publish = errors.New("tur bitti")
			case "cancelled before":
				cancel()
			case "cancelled in the store":
				f.host.Store = func(id, title string, body io.Reader) (StoredArtifact, error) {
					s, err := store(id, title, body)
					cancel()
					return s, err
				}
			case "panic":
				f.host.Publish = func(context.Context, Artifact) error { panic("uydurma") }
			}
			tool := f.tool()
			reg := NewRegistry()
			reg.Register(tool)
			res := reg.Dispatch(ctx, Call{ID: "c", Name: ToolArtifact, Input: artifactInput(map[string]any{"html": "<p>a</p>"})})
			f.none(t, res)
			if tool.sent != 0 {
				t.Errorf("the turn counts %d", tool.sent)
			}
			if why := f.host.Limiter.check("s1", 0, f.now); why != "" {
				t.Error(why)
			}
			for range ArtifactHourMax - 1 {
				if _, why := f.host.Limiter.take("s1", 1, f.now); why != "" {
					t.Fatalf("the hour counts it: %s", why)
				}
			}
		})
	}
}

// A context that ends as the chat's order is given (both ready at once): the
// store is not asked, the order is let go and the bounds are given back.
func TestArtifactCancelledAsItsTurnComes(t *testing.T) {
	f := newArtifactFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	letGo, asked := 0, 0
	f.host.Order = func(context.Context) (func(), error) {
		cancel()
		return func() { letGo++ }, nil
	}
	store := f.host.Store
	f.host.Store = func(id, title string, body io.Reader) (StoredArtifact, error) {
		asked++
		return store(id, title, body)
	}
	tool := f.tool()
	res := tool.Execute(ctx, artifactInput(map[string]any{"html": "<p>a</p>"}))
	f.none(t, res)
	if asked != 0 || letGo != 1 || tool.sent != 0 {
		t.Fatalf("the store was asked %d times, the order let go %d, the turn counts %d", asked, letGo, tool.sent)
	}
	for range ArtifactHourMax {
		if _, why := f.host.Limiter.take("s1", 1, f.now); why != "" {
			t.Fatalf("the hour counts it: %s", why)
		}
	}
}

func TestArtifactWithoutAHost(t *testing.T) {
	f := newArtifactFixture(t)
	for _, host := range []*ArtifactHost{nil, {}} {
		if res := NewArtifact(f.wd, host).Execute(context.Background(), artifactInput(map[string]any{"html": "a"})); !res.IsError || !strings.Contains(res.Output, ClassDenied) {
			t.Fatalf("%+v", res)
		}
	}
}

func TestArtifactFileName(t *testing.T) {
	for title, want := range map[string]string{
		"Haftalık rapor": "Haftalık rapor.html", "a/b\\c": "a_b_c.html", "Sürüm 1.": "Sürüm 1.html", "...": "artifact.html",
		"..": "artifact.html", "a..b": "a_b.html", ".env": "env.html", "": "artifact.html", "x.html": "x.html",
	} {
		if got := ArtifactFileName(title); got != want {
			t.Errorf("%q: %q, want %q", title, got, want)
		}
	}
}

// The model is told what the page cannot do and where it is seen.
func TestArtifactDescription(t *testing.T) {
	s := NewArtifact(nil, nil).Schema()
	for _, want := range []string{"self-contained", "CDN", "data:", "no network", "secret", "2 MB", "update"} {
		if !strings.Contains(s.Description, want) {
			t.Errorf("the description lacks %q", want)
		}
	}
	var p struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if err := json.Unmarshal(s.Parameters, &p); err != nil || len(p.Properties) != 5 || strings.Join(p.Required, ",") != "action,title" {
		t.Fatalf("parameters %s (%v)", s.Parameters, err)
	}
}
