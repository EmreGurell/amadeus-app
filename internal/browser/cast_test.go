package browser

import (
	"context"
	"testing"
	"time"
)

// A page that does not change may never send the first picture of a stream: a
// single one is taken for it, and what the stream sends later replaces that.
func TestAStreamWithoutAFirstPictureTakesOne(t *testing.T) {
	s, p, f := fakePage(t, func(f *fakeBrowser, m sentCall) bool {
		if m.Method != "Page.captureScreenshot" {
			return false
		}
		f.write(`{"id":%d,"result":{"data":"dGVr"}}`, m.ID)
		return true
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	mark := ""
	next := func() string {
		t.Helper()
		for ctx.Err() == nil {
			v := s.Watch(ctx, "sohbet", mark)
			mark = v.Mark
			if len(v.Image) > 0 {
				return string(v.Image)
			}
		}
		t.Fatal("no picture")
		return ""
	}
	if got := next(); got != "tek" {
		t.Fatal(got)
	}
	p.castFrame("s-ana", "YWtpcw==")
	if got := next(); got != "akis" {
		t.Fatal(got)
	}
	if n := len(f.calls("Page.captureScreenshot")); n != 1 {
		t.Fatal("pictures taken:", n)
	}
}

// The address belongs to what is shown: one read before a window opened, or
// answered after, is not the window's.
func TestTheAddressIsOfWhatIsInFront(t *testing.T) {
	ctx := context.Background()
	answer := make(chan struct{})
	s, p, f := fakePage(t, func(f *fakeBrowser, m sentCall) bool {
		if m.Method != "Runtime.evaluate" || m.Session != "s-ana" {
			return false
		}
		<-answer
		f.write(`{"id":%d,"result":{"result":{"value":{"url":"https://a.com/","title":"A"}}}}`, m.ID)
		return true
	})
	page := p.main()
	late := make(chan error, 1)
	go func() { late <- p.where(ctx, page) }()
	eventually(t, "asked", func() bool { return len(f.calls("Runtime.evaluate")) > 0 })
	f.opens("p1")
	eventually(t, "window", func() bool { return len(p.shownTargets()) == 1 })
	close(answer)
	if err := <-late; err == nil {
		t.Fatal("the page's address was taken for the window's")
	}
	p.mu.Lock()
	p.liveOf, p.liveURL, p.liveTitle = "s-ana", "https://a.com/", "A"
	p.mu.Unlock()
	if v := s.Live(ctx, "sohbet", false); !v.Window || v.URL != "" || v.Title != "" {
		t.Fatalf("%+v", v)
	}
	f.gone("p1")
	eventually(t, "the page again", func() bool { return s.Live(ctx, "sohbet", false).URL == "https://a.com/" })
}

// Scrolling does not wait, but what the page wanted meanwhile is not left for a later click.
func TestScrollingLeavesNothingWanted(t *testing.T) {
	s, p, f := fakePage(t, nil)
	p.mu.Lock()
	p.wanted = "https://b.com/"
	p.mu.Unlock()
	turn := s.Live(context.Background(), "sohbet", false).Turn
	if err := s.Act(context.Background(), "sohbet", turn, []Input{{Type: "scroll", X: 5, Y: 5, DY: 10}}); err != nil {
		t.Fatal(err)
	}
	if n := len(f.calls("Page.navigate")); n != 1 {
		t.Fatal("navigations:", n)
	}
}
