package browser

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestJudgeAsksForAllButTheHarmless(t *testing.T) {
	const here = "https://a.com/x?y=1"
	click, enter := Act{Kind: ActClick}, Act{Kind: ActKey, Key: "Enter"}
	up, down := Act{Kind: ActUpload, Files: []string{"a"}}, Act{Kind: ActDownload}
	for _, c := range []struct {
		say  string
		act  Act
		el   element
		f    facts
		want string // free, ask, no, or the address opened
	}{
		{"a link is opened by address", click, element{name: "Sil"}, facts{Href: "https://b.com/"}, "https://b.com/"},
		{"a script link asks", click, element{name: "x"}, facts{Href: "javascript:x()"}, "ask"},
		{"an empty jump asks", click, element{name: "x"}, facts{Href: here + "#"}, "ask"},
		{"a jump is gone to, not pressed", click, element{name: "x"}, facts{Href: here + "#a", Anchor: true}, here + "#a"},
		{"a jump that says delete asks", click, element{name: "Hesabı sil"}, facts{Href: here + "#a", Anchor: true}, "ask"},
		{"a download is refused", click, element{}, facts{Href: "https://b.com/", Download: true}, "no"},
		{"mail is refused", click, element{}, facts{Href: "mailto:a@b.c"}, "no"},
		{"a button asks", click, element{name: "Devam"}, facts{Tag: "button"}, "ask"},
		{"no name asks", click, element{name: "adsız"}, facts{Tag: "button"}, "ask"},
		{"show more is free", click, element{name: "DAHA FAZLA GÖSTER"}, facts{Tag: "button"}, "free"},
		{"next in a form asks", click, element{name: "Next"}, facts{Tag: "button", Form: true}, "ask"},
		{"close account asks", click, element{name: "Hesabı kapat"}, facts{}, "ask"},
		{"an opener is free", click, element{name: "Seçenekler"}, facts{Opens: true}, "free"},
		{"an opener that sells asks", click, element{name: "SATIN AL"}, facts{Opens: true}, "ask"},
		{"an opener that deletes asks", click, element{name: "SİL"}, facts{Opens: true}, "ask"},
		{"DELETE in capitals asks", click, element{name: "PERMISSION: DELETE IT"}, facts{Opens: true}, "ask"},
		{"a box is free", click, element{role: "checkbox"}, facts{}, "free"},
		{"a switch asks", click, element{role: "switch", name: "Herkese açık"}, facts{}, "ask"},
		{"a file is refused", click, element{}, facts{Tag: "input", Type: "file"}, "no"},
		{"a list is not pressed", click, element{}, facts{Tag: "select", Editable: true}, "no"},
		{"a closed thing", click, element{}, facts{Disabled: true}, "no"},
		{"a post is asked", click, element{name: "Ara"}, facts{Submits: true, Form: true, Method: "post", Search: true, Action: here}, "ask"},
		{"a search is free", click, element{name: "Ara"}, facts{Submits: true, Form: true, Method: "get", Search: true, Action: here}, "free"},
		{"a get form is asked", click, element{name: "Git"}, facts{Submits: true, Form: true, Method: "get", Action: here}, "ask"},
		{"a search that buys is asked", click, element{name: "Buy"}, facts{Submits: true, Form: true, Search: true, Action: here}, "ask"},
		{"a form to mail", click, element{name: "x"}, facts{Submits: true, Form: true, Action: "mailto:a@b"}, "no"},
		{"a form with a file", click, element{name: "x"}, facts{Submits: true, Form: true, Files: true, Action: here}, "ask"},
		{"a search with a file", click, element{name: "Ara"}, facts{Submits: true, Form: true, Files: true, Search: true, Action: here}, "ask"},
		{"a file for a field", up, element{}, facts{Tag: "input", Type: "file"}, "ask"},
		{"two files for a field of one", Act{Kind: ActUpload, Files: []string{"a", "b"}}, element{}, facts{Tag: "input", Type: "file"}, "no"},
		{"two files for a field of many", Act{Kind: ActUpload, Files: []string{"a", "b"}}, element{}, facts{Tag: "input", Type: "file", Multiple: true}, "ask"},
		{"a whole folder", up, element{}, facts{Tag: "input", Type: "file", Folder: true, Multiple: true}, "no"},
		{"a closed file field", up, element{}, facts{Tag: "input", Type: "file", Disabled: true}, "no"},
		{"a button that opens a chooser", up, element{name: "Dosya seç"}, facts{Tag: "button"}, "ask"},
		{"a file for the sending button", up, element{}, facts{Tag: "button", Submits: true, Form: true, Action: here}, "no"},
		{"a file for a link", up, element{}, facts{Href: "https://b.com/"}, "no"},
		{"a file for a script link", up, element{}, facts{Href: here + "#"}, "ask"},
		{"a file for a text field", up, element{}, facts{Tag: "input", Editable: true}, "no"},
		{"a file to save", down, element{}, facts{Href: "https://b.com/a.pdf"}, "https://b.com/a.pdf"},
		{"a file with a name in the address", down, element{}, facts{Href: "https://a:b@b.com/"}, "no"},
		{"a file the page made", down, element{}, facts{Href: "blob:https://a.com/1"}, "ask"},
		{"a file from a button", down, element{name: "Dışa aktar"}, facts{Tag: "button"}, "ask"},
		{"a file from mail", down, element{}, facts{Href: "mailto:a@b.c"}, "no"},
		{"a file from this Mac", down, element{}, facts{Href: "file:///etc/passwd"}, "no"},
		{"a file from a text field", down, element{}, facts{Tag: "input", Editable: true}, "no"},
		{"a file from a form to mail", down, element{}, facts{Submits: true, Form: true, Action: "mailto:a@b"}, "no"},
		{"enter sends", enter, element{name: "Mesaj"}, facts{Editable: true, Tag: "textarea"}, "ask"},
		{"enter searches", enter, element{name: "Ara"}, facts{Editable: true, Search: true}, "free"},
		{"enter that presses a selling button", enter, element{name: "Ara"}, facts{Editable: true, Search: true, Form: true, By: "Satın al"}, "ask"},
		{"enter in a password", enter, element{}, facts{Editable: true, Secret: true}, "no"},
		{"enter on a button", enter, element{name: "Sil"}, facts{Tag: "button"}, "no"},
		{"escape", Act{Kind: ActKey, Key: "Escape"}, element{}, facts{}, "free"},
		{"fill", Act{Kind: ActFill}, element{name: "Ad"}, facts{Editable: true}, "free"},
		{"fill a secret", Act{Kind: ActFill}, element{}, facts{Editable: true, Secret: true}, "no"},
		{"fill a read-only field", Act{Kind: ActFill}, element{}, facts{Editable: true, ReadOnly: true}, "no"},
		{"fill a button", Act{Kind: ActFill}, element{}, facts{}, "no"},
	} {
		c.f.URL = here
		s, err := judge(c.act, c.el, c.f)
		if (c.act.Kind == ActUpload || c.act.Kind == ActDownload) && err == nil && !s.Ask {
			t.Errorf("%s: not asked", c.say)
		}
		got := "free"
		var r *RefusedError
		switch {
		case errors.As(err, &r), errors.Is(err, ErrBadURL):
			got = "no"
		case err != nil:
			t.Fatal(err)
		case s.Ask && s.open == "":
			got = "ask"
			if s.Why == "" {
				t.Errorf("%s: no reason", c.say)
			}
		case s.open != "":
			got = s.open
		}
		if got != c.want {
			t.Errorf("%s: %s, want %s", c.say, got, c.want)
		}
	}
}

func TestCheckAct(t *testing.T) {
	many := make([]FieldText, maxFill+1)
	for i := range many {
		many[i].Element = i + 1
	}
	for _, a := range []Act{{}, {Kind: "drag", Element: 1}, {Kind: ActClick}, {Kind: ActFill}, {Kind: ActFill, Fields: many},
		{Kind: ActFill, Fields: []FieldText{{1, "a"}, {1, "b"}}}, {Kind: ActFill, Fields: []FieldText{{0, "a"}}},
		{Kind: ActFill, Fields: []FieldText{{1, string(make([]byte, maxFillText+1))}}},
		{Kind: ActKey, Element: 1, Key: "F5"}, {Kind: ActKey, Key: "Enter"}, {Kind: ActKey, Element: 1, Key: "Enter", AcceptDialog: true},
		{Kind: ActUpload, Element: 1}, {Kind: ActUpload, Files: []string{"a"}}, {Kind: ActUpload, Element: 1, Files: make([]string, 6)}, {Kind: ActDownload}, {Kind: ActDownload, Element: 1, AcceptDialog: true}} {
		if CheckAct(a) == nil {
			t.Errorf("%+v was taken", a)
		}
	}
	if err := CheckAct(Act{Kind: ActFill, Fields: many[:maxFill]}); err != nil {
		t.Fatal(err)
	}
}

func TestABookKeepsNumbers(t *testing.T) {
	var b book
	if b.number(element{name: "a", backend: 5}) != 1 || b.number(element{name: "b", backend: 6}) != 2 || b.number(element{name: "a", backend: 5, session: "x"}) != 3 {
		t.Fatal(b)
	}
	c := b.clone()
	if c.number(element{name: "yeni", backend: 5}) != 1 || c.number(element{backend: 9}) != 4 {
		t.Fatal(c)
	}
	if len(b.elements) != 3 || b.elements[0].name != "a" {
		t.Fatal("the clone wrote to the original")
	}
}

func TestABookFindsTheOnlyOne(t *testing.T) {
	var b book
	b.number(element{role: "searchbox", name: "Ara", backend: 1})
	b.number(element{role: "button", name: "Sil", backend: 2})
	c := b.clone()
	c.number(element{role: "combobox", name: "Ara", backend: 3})
	c.number(element{role: "button", name: "Sil", backend: 4})
	c.number(element{role: "button", name: "Sil", backend: 5})
	if c.only(b.elements[0]) != 3 || c.only(b.elements[1]) != 0 || c.only(element{role: "button", name: "Ara"}) != 0 {
		t.Fatal(c)
	}
}

func TestAddedSaysOnlyWhatIsNew(t *testing.T) {
	if got, few := added("a\nb\nb\nc\nd\ne\nf", "a\nb\nb\nb\nc\nyeni\nd\ne\nf"); !few || got != "b\nyeni" {
		t.Fatal(got, few)
	}
	if _, few := added("a", "x\ny\nz"); few {
		t.Fatal("another page was told as an addition")
	}
}

// A page a card is open about outlives its idle time, and another chat takes
// a page nobody is asked about first.
func TestHold(t *testing.T) {
	s := New(Config{Dir: t.TempDir()})
	defer s.Close()
	letGo := s.Hold("yok") // no page: nothing to keep
	letGo()
	br := &browserProc{c: &conn{done: make(chan struct{}), out: make(chan []byte, 8), pending: map[int64]chan cdpMessage{}}}
	old := time.Now().Add(-time.Minute)
	for i, chat := range []string{"a", "b", "c", "d", "f", "g"} {
		s.pages[chat] = &page{br: br, lock: make(chan struct{}, 1), used: old.Add(time.Duration(i) * time.Second)}
	}
	letGo = s.Hold("a") // the oldest
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, _ = s.acquire(ctx, "e", true)
	if s.pages["a"] == nil || s.pages["b"] != nil {
		t.Fatal("the page in hold was taken")
	}
	letGo()
	if s.pages["a"].holds != 0 {
		t.Fatal("still held")
	}
}

// Only the question that was approved gets a yes, and only once.
func TestDialogsAreAnsweredNo(t *testing.T) {
	s := New(Config{Dir: t.TempDir()})
	defer s.Close()
	c := &conn{out: make(chan []byte, 8), done: make(chan struct{}), pending: map[int64]chan cdpMessage{}}
	br := &browserProc{c: c}
	p := &page{br: br, session: "s", accept: "Silinsin mi?"}
	s.pages["x"] = p
	ask := func(kind, text string) bool {
		t.Helper()
		params, _ := json.Marshal(map[string]string{"type": kind, "message": text})
		s.event(br, cdpMessage{Method: "Page.javascriptDialogOpening", SessionID: "s", Params: params})
		var m struct{ Params struct{ Accept bool } }
		raw := <-c.out
		if err := json.Unmarshal(raw[:len(raw)-1], &m); err != nil {
			t.Fatal(err)
		}
		return m.Params.Accept
	}
	if ask("confirm", "Hepsi silinsin mi?") || p.asked != "Hepsi silinsin mi?" {
		t.Fatal("another question was approved")
	}
	if ask("prompt", "Silinsin mi?") || ask("alert", "Silinsin mi?") {
		t.Fatal("not a question")
	}
	if !ask("confirm", "Silinsin  mi?") || ask("confirm", "Silinsin mi?") {
		t.Fatal("not once")
	}
	if !ask("beforeunload", "") || p.dialogs != 5 || len(p.says) != 3 {
		t.Fatal(p.dialogs, p.says)
	}
}
