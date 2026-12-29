package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"time"
)

// The live picture of a page while the person watches it: the browser sends a
// new one whenever the page changes (a screencast) and Watch hands on the
// newest. Asking for single pictures, as Live does, costs the page 50-90 ms each
// and shows nothing of what happens in between.

const (
	castLease = 3 * time.Second // it ends this long after the last look
	castLook  = 100 * time.Millisecond
	castFirst = 600 * time.Millisecond // a look may wait for the first picture
	castInfo  = 400 * time.Millisecond // how often the address and the title are read
	castBare  = time.Second            // without a first picture: one is asked for
	watchWait = 2 * time.Second        // for something new
)

// cast is a page's running screencast. Under page.mu.
type cast struct {
	session string // whose pictures are taken; "" when none is
	seq     int64  // of image; never one used before, also not by an earlier cast
	image   string // base64, as the browser sends it
	until   time.Time
	asking  bool          // the address is being read
	told    bool          // and was, at least once
	login   Live          // Site, Saved and SignedIn
	news    chan struct{} // closed and replaced when something changed
}

func (c *cast) tell() {
	close(c.news)
	c.news = make(chan struct{})
}

// Watch is Live with the newest picture, for one look after the other: it waits
// a little until there is something the look named by after (its Mark) did not
// have, and leaves the picture out when that is unchanged.
func (s *Service) Watch(ctx context.Context, chat, after string) Live {
	wait := time.NewTimer(watchWait)
	defer wait.Stop()
	began := time.Now()
	for last := false; ; {
		s.mu.Lock()
		p := s.pages[chat]
		if p == nil || p.session == "" {
			s.mu.Unlock()
			return Live{}
		}
		out := Live{Open: true, Width: viewWidth, Height: viewHeight, Busy: p.users > 0 && !p.human}
		s.mu.Unlock()

		p.mu.Lock()
		at := p.lookLocked(&out)
		c := p.cast
		if c == nil {
			c = &cast{seq: time.Now().UnixMicro(), news: make(chan struct{})}
			p.cast = c
			go s.runCast(chat, p, c)
		}
		c.until = time.Now().Add(castLease)
		if !out.Window {
			out.Site, out.Saved, out.SignedIn = c.login.Site, c.login.Saved, c.login.SignedIn
		}
		image, seq := "", int64(0)
		if c.session == at.session { // else what it has is of the window before
			image, seq = c.image, c.seq
		}
		ready := image != "" && c.told || time.Since(began) > castFirst
		news := c.news
		p.mu.Unlock()

		state := fnv.New64a()
		_ = json.NewEncoder(state).Encode(out)
		picture := fmt.Sprintf("%d.", seq)
		out.Mark = fmt.Sprintf("%s%x", picture, state.Sum64())
		if (out.Mark != after && ready) || last {
			if image != "" && (len(after) < len(picture) || after[:len(picture)] != picture) {
				out.Image, _ = base64.StdEncoding.DecodeString(image)
			}
			return out
		}
		look := time.NewTimer(castLook) // not everything that changes is told
		select {
		case <-news:
		case <-look.C:
		case <-wait.C:
			last = true
		case <-ctx.Done():
			last = true
		}
		look.Stop()
	}
}

// runCast keeps the screencast on what is in front until nobody looks any more.
func (s *Service) runCast(chat string, p *page, c *cast) {
	call := func(session, method string, params any) error {
		ctx, cancel := context.WithTimeout(context.Background(), frameTimeout)
		defer cancel()
		return p.br.c.call(ctx, session, method, params, nil)
	}
	tick := time.NewTicker(castLook)
	defer tick.Stop()
	var asked, bare time.Time
	for {
		p.mu.Lock()
		at, on := p.frontLocked(), c.session
		over := time.Now().After(c.until)
		if over && on == "" {
			p.cast = nil
			p.mu.Unlock()
			return
		}
		ask := !over && !c.asking && p.dialog == nil && time.Since(asked) >= castInfo
		if ask {
			c.asking, asked = true, time.Now()
		}
		shoot := !over && on != "" && on == at.session && c.image == "" && p.dialog == nil && time.Now().After(bare)
		seq := c.seq
		p.mu.Unlock()
		if ask { // apart: a page that is busy answers late
			go s.askCast(chat, p, c, at)
		}
		if shoot {
			bare = time.Now().Add(frameTimeout)
			go p.shootCast(c, on, seq)
		}
		if on != "" && (over || on != at.session) {
			_ = call(on, "Page.stopScreencast", nil) // the window may be gone
			on = ""
			p.mu.Lock()
			c.session = ""
			p.mu.Unlock()
		}
		if !over && on == "" && at.session != "" {
			p.mu.Lock()
			c.session, c.image = at.session, "" // first: its picture may come before the answer
			c.seq++
			p.mu.Unlock()
			bare, asked = time.Now().Add(castBare), time.Time{}
			if call(at.session, "Page.startScreencast", map[string]any{"format": "jpeg", "quality": frameQuality, "maxWidth": viewWidth, "maxHeight": maxHeight}) != nil {
				p.mu.Lock()
				c.session = ""
				p.mu.Unlock()
			}
		}
		select {
		case <-p.br.c.done:
			return
		case <-tick.C:
		}
	}
}

// askCast reads where the page is.
func (s *Service) askCast(chat string, p *page, c *cast, at aim) {
	ctx, cancel := context.WithTimeout(context.Background(), frameTimeout)
	defer cancel()
	ok := p.where(ctx, at) == nil
	look := Live{Window: at.w != nil}
	p.mu.Lock()
	if p.liveOf == at.session {
		look.URL = p.liveURL
	}
	p.mu.Unlock()
	if ok {
		s.liveLogin(chat, p, &look)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	c.asking = false
	if ok {
		c.told = true
		c.login = look
		c.tell()
	}
}

// castFrame takes a picture the browser sent. On the read loop.
func (p *page) castFrame(session, image string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c := p.cast; c != nil && c.session == session {
		c.image = image
		c.seq++
		c.tell()
	}
}

// shootCast takes a single picture for a cast that got none: a page that does
// not change may never send its first. seq is the cast's when it was missing.
func (p *page) shootCast(c *cast, session string, seq int64) {
	ctx, cancel := context.WithTimeout(context.Background(), frameTimeout)
	defer cancel()
	var shot struct {
		Data string `json:"data"`
	}
	if p.br.c.call(ctx, session, "Page.captureScreenshot", map[string]any{"format": "jpeg", "quality": frameQuality}, &shot) != nil || shot.Data == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if c.session == session && c.seq == seq { // else a newer one came
		c.image = shot.Data
		c.seq++
		c.tell()
	}
}
