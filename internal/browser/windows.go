package browser

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Windows a page opens while the person has it (H9.1d-3): "sign in with ..."
// opens one, talks to the page through it and closes it. The one opened last is
// what the person sees and acts on, until it closes itself, they close it or
// they give the page back. The bot gets none: what its pages open is closed,
// and their address told (Page.windowOpen).

const maxWindows = 3

var errWindowStays = errors.New("açık pencere kapanmadı; yeniden dene")

// closeWait is how long a window may take to be gone after it was told to.
const closeWait = 5 * time.Second

type window struct {
	id       int64
	turn     string // the person's turn it was opened in
	targetID string
	session  string          // "" while it is being attached
	frames   map[string]bool // sessions of its out-of-process frames
}

// aim is a target that is asked and acted on: the page itself, or a window.
type aim struct {
	session, targetID string
	w                 *window // nil: the page
}

func (p *page) main() aim { return aim{session: p.session, targetID: p.targetID} }

// front is what the person sees.
func (p *page) front() aim {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.frontLocked()
}

func (p *page) frontLocked() aim {
	if len(p.windows) == 0 {
		return p.main()
	}
	w := p.windows[len(p.windows)-1]
	return aim{session: w.session, targetID: w.targetID, w: w}
}

// windowMark changes with every window; any is true while there is one.
func (p *page) windowMark() (seq int64, any bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.windowSeq, len(p.windows)+len(p.opening) > 0
}

// has reports whether w is not known to be gone.
func (p *page) has(w *window) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Contains(p.windows, w) || slices.Contains(p.opening, w)
}

// waitGone waits a little for the browser to say that w is gone.
func (p *page) waitGone(ctx context.Context, w *window, atMost time.Duration) bool {
	for end := time.Now().Add(atMost); p.has(w); {
		if time.Now().After(end) || sleep(ctx, 10*time.Millisecond) != nil {
			return false
		}
	}
	return true
}

// turnName is the person's turn as an input has to carry it: with the window it
// was meant for. Under p.mu.
func (p *page) turnName() string {
	if p.handed == "" || len(p.windows) == 0 {
		return p.handed
	}
	return p.handed + "." + strconv.FormatInt(p.windows[len(p.windows)-1].id, 10)
}

// meant reports whether turn is the person's turn on p, and whether the window
// it was meant for is still the one in front: at.
func (p *page) meant(turn string) (at aim, mine, inFront bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	handed, _, _ := strings.Cut(turn, ".")
	return p.frontLocked(), p.handed != "" && handed == p.handed, turn == p.turnName()
}

// windowOf is the window a session is of, its own or a frame's. Under p.mu.
func (p *page) windowOf(session string) *window {
	for _, w := range p.windows {
		if w.session == session || w.frames[session] {
			return w
		}
	}
	return nil
}

func (s *Service) pageOfContext(br *browserProc, id string) *page {
	if id == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.pages {
		if p.br == br && p.contextID == id {
			return p
		}
	}
	return nil
}

// opened notes a window the person's page opened, in the order they were
// opened; nil when it is not to be kept. On the read loop.
func (p *page) opened(targetID string) *window {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.handed == "" || len(p.windows)+len(p.opening) >= maxWindows {
		return nil
	}
	p.windowSeq++
	w := &window{id: p.windowSeq, turn: p.handed, targetID: targetID, frames: map[string]bool{}}
	p.opening = append(p.opening, w)
	p.keptAt, p.wanted = time.Now(), ""
	return w
}

// keepWindow shows w to the person once it is attached, unless it went, or
// their turn ended, meanwhile. Not on the read loop.
func (s *Service) keepWindow(p *page, w *window) {
	ctx, cancel := context.WithTimeout(context.Background(), closeWait)
	defer cancel()
	c := p.br.c
	var at struct {
		Session string `json:"sessionId"`
	}
	if err := c.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": w.targetID, "flatten": true}, &at); err != nil {
		_ = s.shut(p, w)
		return
	}
	p.mu.Lock()
	i := slices.Index(p.opening, w)
	ok := i >= 0 && p.handed == w.turn
	if ok {
		p.opening = slices.Delete(p.opening, i, i+1)
		w.session = at.Session
		p.windows = append(p.windows, w)
		slices.SortFunc(p.windows, func(a, b *window) int { return cmp.Compare(a.id, b.id) })
	}
	p.mu.Unlock()
	if !ok {
		_ = s.shut(p, w)
		return
	}
	for _, step := range []struct {
		method string
		params any
	}{
		{"Page.enable", nil},
		{"Page.setInterceptFileChooserDialog", map[string]any{"enabled": true}},
		{"Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": false, "flatten": true}},
	} {
		if err := c.call(ctx, w.session, step.method, step.params, nil); err != nil {
			_ = s.shut(p, w) // gone already, or of no use
			return
		}
	}
	if p.fit(ctx, w) != nil {
		_ = s.shut(p, w)
	}
}

// fit makes w as high as the page, also when that changes meanwhile.
func (p *page) fit(ctx context.Context, w *window) error {
	for {
		height := p.tall()
		if err := p.br.c.call(ctx, w.session, "Emulation.setDeviceMetricsOverride", metrics(height), nil); err != nil {
			return err
		}
		if p.tall() == height {
			return nil
		}
	}
}

// windowGone forgets a window that closed; its message box goes with it.
func (s *Service) windowGone(br *browserProc, targetID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.pages {
		if p.br == br {
			p.windowGone(targetID)
		}
	}
}

func (p *page) windowGone(targetID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	is := func(w *window) bool { return w.targetID == targetID }
	if i := slices.IndexFunc(p.windows, is); i >= 0 {
		w := p.windows[i]
		if p.dialog != nil && (p.dialog.session == w.session || w.frames[p.dialog.session]) {
			p.dialog = nil
		}
	}
	p.windows = slices.DeleteFunc(p.windows, is)
	p.opening = slices.DeleteFunc(p.opening, is)
}

// shut closes w and waits until the browser says it is gone. Its own time, not
// the caller's: a request that is broken off must not leave a window behind.
func (s *Service) shut(p *page, w *window) error {
	ctx, cancel := context.WithTimeout(context.Background(), closeWait)
	defer cancel()
	err := p.br.c.call(ctx, "", "Target.closeTarget", map[string]any{"targetId": w.targetID}, nil)
	var refused *cdpError
	if errors.As(err, &refused) && strings.Contains(refused.Message, "No target") {
		p.windowGone(w.targetID)
		return nil
	}
	if p.waitGone(ctx, w, closeWait) {
		return nil
	}
	if err == nil {
		err = errWindowStays
	}
	return err
}

// shutAll closes every window of p, those still being attached too.
func (s *Service) shutAll(p *page) error {
	for {
		p.mu.Lock()
		all := slices.Concat(p.opening, p.windows)
		p.mu.Unlock()
		if len(all) == 0 {
			return nil
		}
		if err := s.shut(p, all[len(all)-1]); err != nil {
			return err
		}
	}
}
