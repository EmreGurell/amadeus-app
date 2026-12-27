package browser

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sync"
	"testing"
	"time"
)

type sentCall struct {
	ID      int64          `json:"id"`
	Method  string         `json:"method"`
	Session string         `json:"sessionId"`
	Params  map[string]any `json:"params"`
}

// fakeBrowser answers every call with an empty result, but what on takes.
type fakeBrowser struct {
	w  io.Writer
	on func(f *fakeBrowser, m sentCall) bool // true: answered, or not to be

	out  sync.Mutex
	mu   sync.Mutex
	seen []sentCall
}

func (f *fakeBrowser) write(format string, args ...any) {
	f.out.Lock()
	defer f.out.Unlock()
	fmt.Fprintf(f.w, format+"\x00", args...)
}

func (f *fakeBrowser) opens(target string) {
	f.write(`{"method":"Target.targetCreated","params":{"targetInfo":{"targetId":%q,"type":"page","openerId":"ana","canAccessOpener":true,"browserContextId":"baglam"}}}`, target)
}

func (f *fakeBrowser) gone(target string) {
	f.write(`{"method":"Target.targetDestroyed","params":{"targetId":%q}}`, target)
}

// closes answers a closeTarget as the browser does.
func (f *fakeBrowser) closes(m sentCall) {
	f.write(`{"id":%d,"result":{"success":true}}`, m.ID)
	f.gone(m.Params["targetId"].(string))
}

func (f *fakeBrowser) calls(method string) (out []sentCall) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.seen {
		if m.Method == method {
			out = append(out, m)
		}
	}
	return out
}

func fakePage(t *testing.T, on func(*fakeBrowser, sentCall) bool) (*Service, *page, *fakeBrowser) {
	t.Helper()
	fromR, fromW := io.Pipe()
	toR, toW := io.Pipe()
	f := &fakeBrowser{w: fromW, on: on}
	s := New(Config{Dir: t.TempDir()})
	br := &browserProc{}
	br.c = newConn(fromR, toW, func(m cdpMessage) { s.event(br, m) })
	t.Cleanup(func() { br.c.close(); fromW.Close(); toR.Close() })
	go func() {
		r := bufio.NewReader(toR)
		for {
			raw, err := readMessage(r, 1<<20)
			if err != nil {
				return
			}
			var m sentCall
			_ = json.Unmarshal(raw, &m)
			f.mu.Lock()
			f.seen = append(f.seen, m)
			f.mu.Unlock()
			go func() {
				if f.on != nil && f.on(f, m) {
					return
				}
				switch m.Method {
				case "Target.closeTarget":
					f.closes(m)
				case "Target.attachToTarget":
					f.write(`{"id":%d,"result":{"sessionId":"s-%s"}}`, m.ID, m.Params["targetId"])
				default:
					f.write(`{"id":%d,"result":{}}`, m.ID)
				}
			}()
		}
	}()
	p := &page{br: br, lock: make(chan struct{}, 1), reached: map[string]time.Time{}, passed: map[string]bool{}, frames: map[string]string{},
		contextID: "baglam", targetID: "ana", session: "s-ana"}
	s.pages["sohbet"] = p
	if err := s.Take(context.Background(), "sohbet"); err != nil {
		t.Fatal(err)
	}
	return s, p, f
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 300 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(what)
}

func (p *page) shownTargets() (out []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, w := range p.windows {
		out = append(out, w.targetID)
	}
	return out
}

func TestWindowOfAnEarlierTurnIsClosed(t *testing.T) {
	hold := make(chan struct{})
	s, p, f := fakePage(t, func(f *fakeBrowser, m sentCall) bool {
		if m.Method == "Target.attachToTarget" {
			<-hold
		}
		return false
	})
	ctx := context.Background()
	f.opens("p1")
	eventually(t, "not attached", func() bool { return len(f.calls("Target.attachToTarget")) == 1 })
	if err := s.Release(ctx, "sohbet"); err != nil {
		t.Fatal(err)
	}
	if got := f.calls("Target.closeTarget"); len(got) != 1 || got[0].Params["targetId"] != "p1" {
		t.Fatal("given back with a window on its way:", got)
	}
	if err := s.Take(ctx, "sohbet"); err != nil {
		t.Fatal(err)
	}
	close(hold)
	eventually(t, "the late one is not closed", func() bool { return len(f.calls("Target.closeTarget")) == 2 })
	if got := p.shownTargets(); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestWindowsStandInTheOrderTheyWereOpened(t *testing.T) {
	_, p, f := fakePage(t, func(f *fakeBrowser, m sentCall) bool {
		if m.Method == "Target.attachToTarget" && m.Params["targetId"] == "p1" {
			time.Sleep(100 * time.Millisecond)
		}
		return false
	})
	f.opens("p1")
	f.opens("p2")
	eventually(t, "windows", func() bool { return len(p.shownTargets()) == 2 })
	if got := p.shownTargets(); !slices.Equal(got, []string{"p1", "p2"}) {
		t.Fatal(got)
	}
}

func TestWindowGoneBeforeItWasAttached(t *testing.T) {
	_, p, f := fakePage(t, func(f *fakeBrowser, m sentCall) bool {
		if m.Method != "Target.attachToTarget" {
			return false
		}
		f.gone("p1")
		f.write(`{"id":%d,"result":{"sessionId":"s-p1"}}`, m.ID)
		return true
	})
	f.opens("p1")
	eventually(t, "not told to close", func() bool { return len(f.calls("Target.closeTarget")) == 1 })
	if _, any := p.windowMark(); any || p.front().w != nil {
		t.Fatal("a dead window is kept")
	}
}

func TestReleaseKeepsTheTurnWhileAWindowStays(t *testing.T) {
	var mu sync.Mutex
	stays := true
	s, p, f := fakePage(t, func(f *fakeBrowser, m sentCall) bool {
		mu.Lock()
		defer mu.Unlock()
		if m.Method == "Target.closeTarget" && stays {
			f.write(`{"id":%d,"error":{"code":-32000,"message":"olmadı"}}`, m.ID)
			return true
		}
		return false
	})
	f.opens("p1")
	eventually(t, "window", func() bool { return len(p.shownTargets()) == 1 })
	turn := s.Live(context.Background(), "sohbet", false).Turn
	if err := s.Release(context.Background(), "sohbet"); err == nil {
		t.Fatal("given back with a window open")
	}
	if v := s.Live(context.Background(), "sohbet", false); !v.Control || !v.Window || v.Turn != turn {
		t.Fatalf("%+v", v)
	}
	if _, _, err := s.acquire(context.Background(), "sohbet", false); err != ErrHuman {
		t.Fatal(err)
	}
	mu.Lock()
	stays = false
	mu.Unlock()
	gone, cancel := context.WithCancel(context.Background())
	time.AfterFunc(5*time.Millisecond, cancel) // a request broken off leaves none behind
	_ = s.Release(gone, "sohbet")
	eventually(t, "still open", func() bool { return len(p.shownTargets()) == 0 })
}

func TestAClickStaysInTheTargetItBeganIn(t *testing.T) {
	s, p, f := fakePage(t, func(f *fakeBrowser, m sentCall) bool {
		if m.Params["type"] == "mousePressed" { // opens another, shown before the button is let go
			f.opens("p2")
			for range 200 {
				if len(f.calls("Emulation.setDeviceMetricsOverride")) == 2 {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		return false
	})
	f.opens("p1")
	eventually(t, "window", func() bool { return len(p.shownTargets()) == 1 })
	turn := s.Live(context.Background(), "sohbet", false).Turn
	if err := s.Act(context.Background(), "sohbet", turn, []Input{{Type: "click", X: 5, Y: 5}, {Type: "text", Text: "parola"}}); err != nil {
		t.Fatal(err)
	}
	got := f.calls("Input.dispatchMouseEvent")
	if len(got) != 3 {
		t.Fatal(got)
	}
	for _, m := range got {
		if m.Session != "s-p1" {
			t.Fatal("part of the click went to", m.Session)
		}
	}
	if len(f.calls("Input.insertText")) != 0 {
		t.Fatal("typed into a window it was not meant for")
	}
}

func TestInputEndsWithItsWindow(t *testing.T) {
	s, p, f := fakePage(t, func(f *fakeBrowser, m sentCall) bool {
		if m.Params["type"] == "mouseReleased" { // closes itself, no answer comes
			f.gone("p1")
			return true
		}
		return false
	})
	f.opens("p1")
	eventually(t, "window", func() bool { return len(p.shownTargets()) == 1 })
	began := time.Now()
	if err := s.Act(context.Background(), "sohbet", s.Live(context.Background(), "sohbet", false).Turn, []Input{{Type: "click", X: 5, Y: 5}}); err != nil {
		t.Fatal(err)
	}
	if time.Since(began) > 2*time.Second {
		t.Fatal("waited for a window that is gone")
	}
}
