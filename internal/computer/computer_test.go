package computer

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakeApps struct {
	pid    map[string]int
	opened []string
	shown  []string
	// Who is in front, and how long the person has been still.
	person func() (string, time.Duration)
}

var notes, mail = App{"com.apple.Notes", "Notlar", "/System/Applications/Notes.app"}, App{"com.apple.mail", "Mail", "/System/Applications/Mail.app"}

func (f *fakeApps) Installed(context.Context) ([]App, error) {
	return []App{notes, mail, {"net.whatsapp.WhatsApp", "WhatsApp", "/Applications/WhatsApp.app"}, {"com.example.notlarim", "Notlarım", "/Applications/Notlarim.app"},
		{"com.apple.Safari.WebApp.1", "Banka", "/Users/x/Applications/Banka.app"}, {"com.apple.calculator", "Hesap Makinesi", "/System/Applications/Calculator.app"}}, nil
}
func (f *fakeApps) PID(_ context.Context, b string) (int, error) { return f.pid[b], nil }
func (f *fakeApps) Show(_ context.Context, a App) error {
	f.shown = append(f.shown, a.Bundle)
	return nil
}
func (f *fakeApps) Person(context.Context) (string, time.Duration, error) {
	if f.person == nil {
		return "", 0, nil
	}
	front, idle := f.person()
	return front, idle, nil
}
func (f *fakeApps) Open(_ context.Context, a App) error {
	f.opened = append(f.opened, a.Bundle)
	f.pid[a.Bundle] = 7
	return nil
}

// fakeDriver has one window whose tree the test writes.
type fakeDriver struct {
	apps     []string
	calls    []string
	tree     string
	els      string
	refuse   map[string]string
	pid      int
	closed   bool
	during   func(tool string)
	n        int
	hang     chan struct{}
	degraded string
	pic      []byte
	wide     int // of the picture; 500 unless the window is kept small
}

func (d *fakeDriver) Close() { d.closed = true }
func (d *fakeDriver) Call(ctx context.Context, tool string, args map[string]any) (Reply, error) {
	if d.hang != nil {
		close(d.hang)
		<-ctx.Done()
		return Reply{}, ctx.Err()
	}
	raw, _ := json.Marshal(args)
	d.calls = append(d.calls, tool+string(raw))
	if d.during != nil {
		d.during(tool)
	}
	if code := d.refuse[tool]; code != "" {
		return Reply{Refused: code}, nil
	}
	switch tool {
	case "list_windows":
		return Reply{Data: json.RawMessage(fmt.Sprintf(`{"windows":[{"window_id":4,"pid":%d,"title":"Not","is_on_screen":true,"z_index":3,"bounds":{"width":500,"height":400}},{"window_id":5,"pid":%d,"title":"Öteki","is_on_screen":true,"z_index":1,"bounds":{"width":500,"height":400}}]}`, d.pid, d.pid))}, nil
	case "get_window_state":
		d.n++
		out, _ := json.Marshal(map[string]any{"pid": args["pid"], "window_id": args["window_id"], "degraded_reason": d.degraded, "tree_markdown": d.tree,
			"capture_id": fmt.Sprintf("cap%d", d.n), "coordinate_space": map[string]any{"width": cmp.Or(d.wide, 500), "height": 400}, "elements": json.RawMessage(strings.ReplaceAll(d.els, "TOK", fmt.Sprintf("s%d", d.n)))})
		return Reply{Data: out, Image: d.pic, Mime: "image/png"}, nil
	case "invoke_menu":
		if p := args["path"].([]string); strings.HasPrefix(p[len(p)-1], noItem) {
			return Reply{Refused: "menu_path_unavailable", Text: "invoke_menu: path segment 1 \"x\" was not found under \"Dosya\". Items there: \"Yeni\", \"Sil\"\nNext: Read"}, nil
		}
	}
	return Reply{}, nil
}

func (d *fakeDriver) did(tool string) (out []string) {
	for _, c := range d.calls {
		if strings.HasPrefix(c, tool+"{") {
			out = append(out, c)
		}
	}
	return out
}

const (
	tree = `- [0] AXWindow "Not" [actions=[raise]]
  - [1] AXTextField = "eski {9}" [actions=[confirm]]
  - [2] AXTextField = "" [actions=[confirm]]
  - [3] AXButton "Ara" [actions=[press]]
  - AXGroup
    - AXStaticText = "Ayşe
ikinci satır"
    - [4] AXButton "Aç/kapat düğmesi" [actions=[press]]
  - [5] AXButton "" [actions=[press]]
  - [6] AXTextArea = "uzun not" [actions=[press]]
- [7] AXMenuBar
  - [8] AXMenuBarItem "Apple"
    - [9] AXMenuItem "gizli-belge.pdf"
`
	els = `[{"element_index":0,"element_token":"TOK:0","role":"AXWindow","label":"Not","frame":{"x":100,"y":100},"screenshot_frame":{"x":0,"y":0,"w":500,"h":400}},
{"element_index":1,"element_token":"TOK:1","role":"AXTextField","label":"eski","value":"eski","frame":{"x":110,"y":120}},
{"element_index":2,"element_token":"TOK:2","role":"AXTextField","label":"","value":"","frame":{"x":110,"y":140}},
{"element_index":3,"element_token":"TOK:3","role":"AXButton","label":"Göster","frame":{"x":110,"y":160}},
{"element_index":4,"element_token":"TOK:4","role":"AXButton","label":"Sil","frame":{"x":110,"y":180},"screenshot_frame":{"x":10,"y":80,"w":50,"h":20}},
{"element_index":5,"element_token":"TOK:5","role":"AXButton","label":"","frame":{"x":110,"y":200}},
{"element_index":6,"element_token":"TOK:6","role":"AXTextArea","label":"uzun not","value":"uzun not","frame":{"x":110,"y":220}},
{"element_index":8,"element_token":"TOK:8","role":"AXMenuBarItem","label":"Apple","frame":{"x":0,"y":0}},
{"element_index":10,"element_token":"TOK:10","role":"AXMenuBarItem","label":"Dosya","frame":{"x":0,"y":0}},
{"element_index":9,"element_token":"TOK:9","role":"AXMenuItem","label":"gizli-belge.pdf","frame":{"x":0,"y":0}}]`
)

func newTest(t *testing.T) (*Service, *fakeDriver, *fakeApps) {
	t.Helper()
	d, a := &fakeDriver{tree: tree, els: els, refuse: map[string]string{}, pid: 7, pic: picture(500, nil)}, &fakeApps{pid: map[string]int{notes.Bundle: 7}}
	s := New(Config{Dir: t.TempDir(), Apps: a, Start: func(_ context.Context, _ string, bundles []string) (Driver, error) {
		d.apps, d.closed = bundles, false
		return d, nil
	}})
	t.Cleanup(s.Close)
	if err := s.AllowAgent("hera", true); err != nil {
		t.Fatal(err)
	}
	s.Bind("c", "hera")
	return s, d, a
}

var ctx = context.Background()

func TestFindNamesAndClosedApps(t *testing.T) {
	s, _, _ := newTest(t)
	for name, want := range map[string]string{"notlar": notes.Bundle, "Notes": notes.Bundle, "NOTES.app": notes.Bundle, "com.apple.mail": mail.Bundle, "hesap": "com.apple.calculator", "HESAP MAKİNESİ": "com.apple.calculator"} {
		if a, err := s.Find(ctx, name); err != nil || a.Bundle != want {
			t.Errorf("%s: %v %v", name, a, err)
		}
	}
	for name, want := range map[string]error{"whatsapp": ErrClosedApp, "Banka": ErrClosedApp, "yok böyle": ErrNoApp, "n": ErrNoApp, "": ErrNoApp} {
		if _, err := s.Find(ctx, name); !errors.Is(err, want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	var many *AmbiguousError
	if _, err := s.Find(ctx, "notl"); !errors.As(err, &many) || len(many.Names) != 2 {
		t.Error(err)
	}
	open, _ := s.Installed(ctx)
	if slices.ContainsFunc(open, func(a App) bool { return Closed(a.Bundle) }) || len(open) != 4 {
		t.Error(open)
	}
	for _, b := range []string{"app.amadeus.dev", "com.trycua.driver", "com.brave.Browser.app.x", "com.apple.Terminal", "com.apple.systempreferences", ""} {
		if !Closed(b) {
			t.Error("open:", b)
		}
	}
}

func TestAccess(t *testing.T) {
	s, d, _ := newTest(t)
	if err := s.Access("c", notes, View); !errors.Is(err, ErrNeedsAsk) {
		t.Fatal(err)
	}
	if _, err := s.Look(ctx, "c", notes, 0, false); !errors.Is(err, ErrNeedsAsk) || len(d.calls) != 0 {
		t.Fatal("looked without an answer:", err, d.calls)
	}
	s.Grant("c", notes, View)
	if s.Access("c", notes, View) != nil || !errors.Is(s.Access("c", notes, Control), ErrNeedsAsk) {
		t.Fatal("a look is not a press")
	}
	s.Bind("d", "hera")
	if !errors.Is(s.Access("d", notes, View), ErrNeedsAsk) {
		t.Fatal("one chat's yes is another's")
	}
	s.Bind("c", "zeus") // the chat's bot changed
	if !errors.Is(s.Access("c", notes, View), ErrBotOff) {
		t.Fatal("a bot nobody chose")
	}
	_ = s.AllowAgent("zeus", true)
	if !errors.Is(s.Access("c", notes, View), ErrNeedsAsk) {
		t.Fatal("it kept the other bot's yes")
	}
	if err := s.SetApp(ctx, "COM.apple.notes", Control); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Rules(); len(r.Apps) != 1 || r.Apps[0] != (AppRule{notes.Bundle, "Notlar", Control}) {
		t.Fatal(r)
	}
	if s.Access("d", notes, Control) != nil || s.Access("d", notes, View) != nil {
		t.Fatal("a standing yes")
	}
	s.Grant("d", notes, Control)
	if _, err := s.Look(ctx, "d", notes, 0, false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetApp(ctx, notes.Bundle, Blocked); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Look(ctx, "d", notes, 0, false); !errors.Is(err, ErrBlockedApp) {
		t.Fatal("blocked:", err)
	}
	_ = s.SetApp(ctx, notes.Bundle, Ask)
	if !errors.Is(s.Access("d", notes, View), ErrNeedsAsk) {
		t.Fatal("the chat's old yes outlived the change")
	}
	if !errors.Is(s.SetApp(ctx, "net.whatsapp.WhatsApp", View), ErrClosedApp) || !errors.Is(s.SetApp(ctx, "x.y", View), ErrNoApp) {
		t.Fatal("SetApp")
	}
	if err := os.WriteFile(filepath.Join(s.conf.Dir, rulesFile), []byte(`{"apps":[{"bundle":"a","level":"all"}],"agents":["hera"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if s.AgentAllowed("hera") || !errors.Is(s.Access("d", notes, View), ErrRules) {
		t.Fatal("unreadable rules open nothing")
	}
}

func TestLook(t *testing.T) {
	s, d, a := newTest(t)
	s.Grant("c", notes, View)
	v, err := s.Look(ctx, "c", notes, 0, false)
	if err != nil || v.Window.ID != 4 || len(v.Windows) != 1 || v.Windows[0].ID != 5 {
		t.Fatal(v, err)
	}
	if strings.Contains(v.Text, "gizli") || strings.Contains(v.Text, "{9}") || !strings.Contains(v.Text, `{2} TextField = ""`) || !strings.Contains(v.Text, "{3} Button") || !strings.Contains(v.Text, "ikinci satır") || strings.Contains(v.Text, "actions") {
		t.Fatal(v.Text)
	}
	if !slices.Equal(d.apps, []string{notes.Bundle}) {
		t.Fatal("the driver may touch", d.apps)
	}
	if _, err := s.Look(ctx, "c", notes, 99, false); !errors.Is(err, ErrWindowGone) {
		t.Fatal(err)
	}
	// Taken back while the window is being read: what was read is not told.
	d.during = func(tool string) {
		if tool == "get_window_state" {
			_ = s.AllowAgent("hera", false)
		}
	}
	if v, err := s.Look(ctx, "c", notes, 0, false); !errors.Is(err, ErrBotOff) || v.Text != "" {
		t.Fatal(v, err)
	}
	d.during = nil
	_ = s.AllowAgent("hera", true)
	d.pid = 8 // a list of another process
	if _, err := s.Look(ctx, "c", notes, 0, false); err == nil {
		t.Fatal("another app's windows")
	}
	d.pid = 7
	s.Grant("c", mail, View)
	if _, err := s.Look(ctx, "c", mail, 0, false); !errors.Is(err, ErrNotRunning) {
		t.Fatal(err)
	}
	if _, err := s.Open(ctx, "c", mail); err != nil || !slices.Equal(a.opened, []string{mail.Bundle}) || !slices.Contains(d.apps, mail.Bundle) {
		t.Fatal(err, a.opened, d.apps)
	}
}

func press(n int) Act { return Act{Kind: Press, Element: n} }

func TestJudge(t *testing.T) {
	s, _, _ := newTest(t)
	s.Grant("c", notes, Control)
	if _, err := s.Plan(ctx, "c", press(3)); !errors.Is(err, ErrNothingRead) {
		t.Fatal(err)
	}
	if _, err := s.Look(ctx, "c", notes, 0, false); err != nil {
		t.Fatal(err)
	}
	fill := func(n int) Act { return Act{Kind: Fill, Fields: []Field{{n, "yeni"}}} }
	for name, c := range map[string]struct {
		a   Act
		ask bool
	}{
		"show": {press(3), false}, "delete": {press(4), true}, "no name": {press(5), true}, "field": {fill(1), false}, "whole note": {fill(6), true},
		"enter": {Act{Kind: Key, Key: "Enter", Element: 1}, true}, "escape": {Act{Kind: Key, Key: "Escape", Element: -1}, false},
		"scroll": {Act{Kind: Scroll, Element: -1, Screens: 1}, false},
	} {
		if step, err := s.Plan(ctx, "c", c.a); err != nil || step.Ask != c.ask {
			t.Errorf("%s: %+v %v", name, step, err)
		}
	}
	var no *RefusedError
	for name, a := range map[string]Act{"password": fill(2), "send password": {Kind: Key, Key: "Enter", Element: 2}, "write on a button": fill(3),
		"enter nowhere": {Kind: Key, Key: "Enter", Element: -1}, "key": {Kind: Key, Key: "cmd+q"}, "window": press(0)} {
		if _, err := s.Plan(ctx, "c", a); !errors.As(err, &no) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, n := range []int{9, 77} { // 9 is in the menu bar, which was not told
		if _, err := s.Plan(ctx, "c", press(n)); !errors.Is(err, ErrNoElement) {
			t.Errorf("%d: %v", n, err)
		}
	}
	for _, name := range []string{"Tamam", "OK", "Evet", "Devam…", "Çöp Sepetini Boşalt", "Aramayı Başlat", "Arşivle", "Quit", "SIL", "Yanıtla", "Kes", "Submit"} {
		if !matters(name) {
			t.Error("free:", name)
		}
	}
	for _, name := range []string{"7", "Eşittir", "Notlar", "Keşfet", "Sonraki", "Kapalı", "Oku"} {
		if matters(name) {
			t.Error("asked:", name)
		}
	}
}

func TestDo(t *testing.T) {
	s, d, _ := newTest(t)
	s.Grant("c", notes, View)
	if _, err := s.Look(ctx, "c", notes, 0, false); err != nil {
		t.Fatal(err)
	}
	if step, err := s.Plan(ctx, "c", press(4)); !errors.Is(err, ErrNeedsAsk) || step.App != notes {
		t.Fatal(step, err)
	}
	s.Grant("c", notes, Control)
	step, err := s.Plan(ctx, "c", press(4))
	if err != nil || !step.Ask || step.Name != "Sil" || !strings.Contains(step.Near, "Ayşe") {
		t.Fatal(step, err)
	}
	// The row beside the button became another while the card was open.
	was := d.tree
	d.tree = strings.Replace(tree, "Ayşe", "Mehmet", 1)
	if _, err := s.Do(ctx, "c", press(4), step); !errors.Is(err, ErrStale) || len(d.did("click")) != 0 {
		t.Fatal("pressed another row's button:", err)
	}
	d.tree = was
	v, err := s.Do(ctx, "c", press(4), step)
	if err != nil || v.Window.ID != 4 || len(d.did("click")) != 1 {
		t.Fatal(err)
	}
	if got := d.did("click")[0]; !strings.Contains(got, `"element_token":"s`) || strings.Contains(got, `"s1:4"`) {
		t.Fatal("not the token of the last look:", got)
	}
	// Numbers the bot has not read are not used: the plan's look is not its own.
	if _, err := s.Look(ctx, "c", notes, 0, false); err != nil {
		t.Fatal(err)
	}
	d.els = strings.Replace(els, `"label":"Göster"`, `"label":"Paylaş"`, 1)
	for range 2 {
		if _, err := s.Plan(ctx, "c", press(3)); !errors.Is(err, ErrStale) {
			t.Fatal(err)
		}
	}
	d.els = els
	a := Act{Kind: Fill, Fields: []Field{{1, "bir"}, {6, "iki"}}}
	if step, err = s.Plan(ctx, "c", a); err != nil || !step.Ask {
		t.Fatal(step, err)
	}
	d.els = strings.Replace(els, `"value":"uzun not"`, `"value":"başka not"`, 1) // what would be lost is no longer what was asked about
	if _, err := s.Do(ctx, "c", a, step); err == nil || len(d.did("set_value")) != 0 {
		t.Fatal(err)
	}
	d.els = els
	if _, err := s.Do(ctx, "c", a, step); err != nil || len(d.did("set_value")) != 2 {
		t.Fatal(err, d.did("set_value"))
	}
	// A step that may have been done is not done again.
	step, _ = s.Plan(ctx, "c", press(3))
	d.refuse["click"] = "authorization_suspended"
	n := len(d.did("click"))
	var unsure *UnsureError
	if _, err := s.Do(ctx, "c", press(3), step); !errors.As(err, &unsure) || len(d.did("click")) != n+1 || !d.closed {
		t.Fatal(err)
	}
}

func TestOneChatAtATime(t *testing.T) {
	s, _, _ := newTest(t)
	s.Bind("d", "hera")
	for _, c := range []string{"c", "d"} {
		s.Grant(c, notes, View)
	}
	if _, err := s.Look(ctx, "c", notes, 0, false); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 300_000_000)
	defer cancel()
	if _, err := s.Look(short, "d", notes, 0, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("two chats at once:", err)
	}
	s.mu.Lock()
	s.until = s.until.Add(-holdFor)
	s.mu.Unlock()
	if _, err := s.Look(ctx, "d", notes, 0, false); err != nil {
		t.Fatal(err)
	}
}

func TestCloseEndsAStep(t *testing.T) {
	s, d, _ := newTest(t)
	s.Grant("c", notes, View)
	began := make(chan struct{})
	d.hang = began
	done := make(chan error, 1)
	go func() { _, err := s.Look(ctx, "c", notes, 0, false); done <- err }()
	<-began
	s.Close()
	if err := <-done; err == nil || !d.closed {
		t.Fatal(err, d.closed)
	}
	if _, err := s.Look(ctx, "c", notes, 0, false); err == nil {
		t.Fatal("a look after the end")
	}
}

func TestAWindowThatTellsNothing(t *testing.T) {
	s, d, _ := newTest(t)
	s.Grant("c", notes, View)
	d.degraded = "ax_window_unresolved: x"
	if v, err := s.Look(ctx, "c", notes, 0, true); !errors.Is(err, ErrNotReady) || v.Image != nil {
		t.Fatal(err)
	}
}

func TestPIDIn(t *testing.T) {
	const list = ` 1) "Notlar" ASN:0x0-0x1: 
    bundleID="com.apple.Notes"
    pid = 12 token=[x] type="UIElement" flavor=3
 2) "Notlar" ASN:0x0-0x2: 
    bundleID="com.apple.Notes"
    pid = 34 token=[x] type="Foreground" flavor=3
 3) "X" ASN:0x0-0x3: 
    bundleID=[ NULL ] 
    pid = 56 token=[x] type="Foreground" flavor=3
`
	if pidIn(list, "com.apple.notes") != 34 || pidIn(list, "com.apple.mail") != 0 {
		t.Fatal(pidIn(list, "com.apple.notes"))
	}
}
