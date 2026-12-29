package browser

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"time"
)

// The person's side of a chat's page (H9.1c): they may look at it while the
// bot works, and take it over. While they have it no step of the bot is taken.

const (
	frameTimeout  = 5 * time.Second
	frameQuality  = 60
	maxInputs     = 50
	maxInputText  = 10_000
	humanSettle   = 50 * time.Millisecond
	maxScrollStep = 5 * viewHeight
	minHeight     = 400
	maxHeight     = 2400
)

var (
	ErrHuman    = errors.New("kullanıcı tarayıcının kontrolünü aldı, bir şey yapılmadı; yeniden deneme: bunu söyleyip turu bitir, kullanıcı bitirdiğini yazınca action=read ile sayfayı yeniden oku")
	ErrNotHuman = errors.New("tarayıcının kontrolü sende değil")
	ErrInput    = errors.New("geçersiz tarayıcı girdisi")
)

// Dialog is a message box a page has open while the person has it.
type Dialog struct {
	ID      int64  `json:"id"`
	Kind    string `json:"kind"` // alert, confirm, prompt, beforeunload
	Message string `json:"message"`
}

// Live is a chat's page as the person sees it.
type Live struct {
	Open     bool
	Control  bool   // the person has it
	Turn     string // names their turn and the window in front; every input of theirs carries it
	Window   bool   // what is shown is a window the page opened
	Busy     bool   // a step of the bot is under way
	URL      string
	Title    string
	Dialog   *Dialog
	Width    int
	Height   int
	Site     string // of the page, as logins are remembered by
	Saved    bool   // its login is remembered, for this chat's bot too
	SignedIn bool   // and is in this page
	Image    []byte // a JPEG of that size; nil when none could be taken
	Mark     string // names what Watch showed, for the next look
}

// tall is how high the page's window is.
func (p *page) tall() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.height == 0 {
		return viewHeight
	}
	return p.height
}

// Resize makes the page's window as high as the place it is watched in; 0 is
// the size it starts with. The width stays, so the page keeps its layout. A
// step under way is waited for: what it looked at must not move.
func (s *Service) Resize(ctx context.Context, chat string, height int) error {
	if height == 0 {
		height = viewHeight
	}
	if height < 0 {
		return ErrInput
	}
	height = min(max(height, minHeight), maxHeight)
	p, release, err := s.enter(ctx, chat, false, true)
	if err != nil {
		return err
	}
	defer release()
	if p.tall() == height || s.dialogOpen(p) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, frameTimeout)
	defer cancel()
	was := p.tall()
	set := func(height int) { p.mu.Lock(); p.height = height; p.mu.Unlock() }
	set(height) // first: a window that opens now takes it
	if err := p.br.c.call(ctx, p.session, "Emulation.setDeviceMetricsOverride", metrics(height), nil); err != nil {
		set(was)
		return s.stepError(ctx, chat, p, err)
	}
	p.mu.Lock()
	windows := slices.Clone(p.windows)
	p.mu.Unlock()
	for _, w := range windows {
		_ = p.fit(ctx, w)
	}
	return nil
}

func metrics(height int) map[string]any {
	return map[string]any{"width": viewWidth, "height": height, "deviceScaleFactor": 1, "mobile": false}
}

// HasPage reports whether chat has a page open.
func (s *Service) HasPage(chat string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pages[chat]
	return p != nil && p.session != ""
}

// Drop closes chat's page without waiting for a step on it: its bot is gone.
func (s *Service) Drop(chat string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.pages[chat]; p != nil {
		s.drop(chat, p)
	}
}

// Live looks at chat's page without waiting for the bot's step and without
// keeping the page alive.
func (s *Service) Live(ctx context.Context, chat string, picture bool) Live {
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
	p.mu.Unlock()
	s.liveLogin(chat, p, &out)
	if !picture || out.Dialog != nil { // an open box stops the page: nothing answers
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, frameTimeout)
	defer cancel()
	if p.where(ctx, at) == nil {
		p.mu.Lock()
		out.URL, out.Title = p.liveURL, p.liveTitle
		p.mu.Unlock()
		s.liveLogin(chat, p, &out)
	}
	var shot struct {
		Data string `json:"data"`
	}
	if p.br.c.call(ctx, at.session, "Page.captureScreenshot", map[string]any{"format": "jpeg", "quality": frameQuality}, &shot) == nil {
		out.Image, _ = base64.StdEncoding.DecodeString(shot.Data)
	}
	return out
}

// lookLocked puts what is known of p into out, and says what is in front. Under
// p.mu: what Turn names is what is looked at.
func (p *page) lookLocked(out *Live) aim {
	out.Control, out.Turn = p.handed != "", p.turnName()
	at := p.frontLocked()
	if p.liveOf == at.session { // else it is another window's: no address is better than a wrong one
		out.URL, out.Title = p.liveURL, p.liveTitle
	}
	out.Window = at.w != nil
	if p.height != 0 {
		out.Height = p.height
	}
	if p.dialog != nil {
		d := p.dialog.Dialog
		out.Dialog = &d
	}
	return at
}

// where notes the address and the title of what is at at, if that is still in front.
func (p *page) where(ctx context.Context, at aim) error {
	var in pageInfo
	if err := p.evalAt(ctx, at, infoScript, &in); err != nil {
		return err
	}
	if _, err := CheckURL(in.URL); err != nil {
		in.URL, in.Title = "", "" // the empty page, or the browser's own error page
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.frontLocked().session != at.session {
		return ErrNoPage
	}
	p.liveOf, p.liveURL, p.liveTitle = at.session, in.URL, cut(strings.Join(strings.Fields(in.Title), " "), 200)
	return nil
}

// Take gives chat's page to the person: no new step of the bot starts from
// now on, and the one under way is waited for.
func (s *Service) Take(ctx context.Context, chat string) error {
	s.mu.Lock()
	p := s.pages[chat]
	if p == nil {
		s.mu.Unlock()
		return ErrNoPage
	}
	mine := !p.human
	if mine {
		p.human = true
		p.holds++
	}
	s.mu.Unlock()
	got, release, err := s.enter(ctx, chat, false, true)
	if err == nil && got != p { // the step waited for closed the page
		release()
		err = ErrNoPage
	}
	if err != nil {
		if mine {
			s.giveBack(p)
		}
		return err
	}
	defer release()
	s.mu.Lock()
	still := p.human // a Release may have come first
	s.mu.Unlock()
	if !still {
		return ErrNotHuman
	}
	p.mu.Lock()
	if p.handed == "" {
		p.handed = rand.Text()
	}
	p.mu.Unlock()
	return nil
}

// giveBack ends the person's turn on p; false when they had none.
func (s *Service) giveBack(p *page) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !p.human {
		return false
	}
	p.human = false
	p.holds--
	p.used = time.Now()
	return true
}

// Release gives the page back to the bot. A box still open is answered no, the
// windows are closed; while one stays, so does the person's turn.
func (s *Service) Release(ctx context.Context, chat string) error {
	p, release, err := s.enter(ctx, chat, false, true)
	if err != nil {
		return err
	}
	defer release()
	p.mu.Lock()
	turn := p.handed
	p.handed = "" // from here on a box is answered as the bot's are, and no window kept
	p.dialogs, p.says, p.wanted = 0, nil, ""
	p.mu.Unlock()
	_ = s.answer(ctx, p, false, "")
	if err := s.shutAll(p); err != nil {
		p.mu.Lock()
		p.handed = turn
		p.mu.Unlock()
		return err
	}
	p.forgetText()
	if !s.giveBack(p) {
		return ErrNotHuman
	}
	return nil
}

// End closes chat's page for the person, whoever has it. The bot's step on
// it, if any, is waited for.
func (s *Service) End(ctx context.Context, chat string) error {
	if err := s.Take(ctx, chat); err != nil {
		if errors.Is(err, ErrNoPage) {
			return nil
		}
		return err
	}
	p, release, err := s.enter(ctx, chat, false, true)
	if err != nil {
		return err
	}
	defer release()
	s.forget(chat, p)
	return nil
}

// Input is one thing the person does.
type Input struct {
	Type   string  `json:"type"` // click, scroll, text, key, open, back, reload, dialog, close (the window in front)
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	DY     float64 `json:"dy"`
	Clicks int     `json:"clicks"`
	Text   string  `json:"text"` // text, a prompt's answer
	Key    string  `json:"key"`
	Shift  bool    `json:"shift"`
	URL    string  `json:"url"`
	Accept bool    `json:"accept"`
	Box    int64   `json:"box"` // the Dialog's ID
}

// humanKeys are the keys that are no text, with what the editor does for them.
var humanKeys = map[string]struct {
	code    int
	text    string
	command string
}{
	"Enter": {code: 13, text: "\r"}, "Tab": {code: 9, text: "\t"}, "Escape": {code: 27},
	"Backspace": {code: 8, command: "deleteBackward"}, "Delete": {code: 46, command: "deleteForward"},
	"ArrowLeft": {code: 37, command: "moveLeft"}, "ArrowUp": {code: 38, command: "moveUp"},
	"ArrowRight": {code: 39, command: "moveRight"}, "ArrowDown": {code: 40, command: "moveDown"},
	"Home": {code: 36, command: "moveToBeginningOfLine"}, "End": {code: 35, command: "moveToEndOfLine"},
	"PageUp": {code: 33}, "PageDown": {code: 34},
	"SelectAll": {code: 65, command: "selectAll"},
}

func (in Input) check(height int) error {
	onPage := in.X >= 0 && in.X < viewWidth && in.Y >= 0 && in.Y < float64(height)
	switch in.Type {
	case "click":
		if onPage && in.Clicks >= 0 && in.Clicks <= 3 {
			return nil
		}
	case "scroll":
		if onPage && in.DY >= -maxScrollStep && in.DY <= maxScrollStep {
			return nil
		}
	case "text":
		if in.Text != "" && len(in.Text) <= maxInputText {
			return nil
		}
	case "key":
		if _, ok := humanKeys[in.Key]; ok {
			return nil
		}
	case "open":
		_, err := CheckURL(in.URL)
		return err
	case "dialog":
		if len(in.Text) <= maxInputText {
			return nil
		}
	case "back", "reload", "close":
		return nil
	}
	return ErrInput
}

// Act does what the person did, in order. Nothing of it is kept or logged: it
// may be a password.
func (s *Service) Act(ctx context.Context, chat, turn string, inputs []Input) error {
	if len(inputs) == 0 || len(inputs) > maxInputs {
		return ErrInput
	}
	for _, in := range inputs {
		if err := in.check(maxHeight); err != nil {
			return err
		}
	}
	p, release, err := s.enter(ctx, chat, false, true)
	if err != nil {
		return err
	}
	defer release()
	if _, mine, _ := p.meant(turn); !mine { // what was done in an earlier turn was meant for another page
		return ErrNotHuman
	}
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	for _, in := range inputs {
		// A window opened or closed: the rest was meant for what was there.
		at, _, inFront := p.meant(turn)
		if !inFront && in.Type != "dialog" {
			return nil
		}
		// The person goes to a site whose login they had remembered: they get it.
		if in.Type == "open" && !s.dialogOpen(p) {
			if o := s.Offer(chat, in.URL); o.Site != "" {
				if err := s.signIn(ctx, chat, p, o.Site, true); err != nil && !errors.Is(err, ErrNoLogin) {
					return s.stepError(ctx, chat, p, err)
				}
			}
		}
		if err := s.input(ctx, p, at, in); err != nil {
			return s.stepError(ctx, chat, p, err)
		}
	}
	// A page that wanted a window of its own gets this one: there is no other
	// to show it in. Scrolling and typing come in a stream, which must not wait.
	if slices.ContainsFunc(inputs, func(in Input) bool { return in.Type != "scroll" && in.Type != "text" }) {
		if err := sleep(ctx, humanSettle); err != nil {
			return err
		}
	}
	p.mu.Lock()
	wanted := p.wanted
	p.wanted = ""
	p.mu.Unlock()
	if _, err := CheckURL(wanted); err == nil {
		return s.send(ctx, p, p.front(), "Page.navigate", map[string]any{"url": wanted})
	}
	return nil
}

func (s *Service) dialogOpen(p *page) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.dialog != nil
}

func (s *Service) answer(ctx context.Context, p *page, yes bool, text string) error {
	p.mu.Lock()
	open := p.dialog
	p.dialog = nil
	p.mu.Unlock()
	if open == nil {
		return nil
	}
	params := map[string]any{"accept": yes}
	if open.Kind == "prompt" && yes {
		params["promptText"] = text
	}
	return p.br.c.call(ctx, open.session, "Page.handleJavaScriptDialog", params, nil)
}

// send makes one call that may open a message box, which holds the answer back
// for as long as the box is open: the box is the end of the wait. So is the
// window's own end, which is what a sign-in does last.
func (s *Service) send(ctx context.Context, p *page, at aim, method string, params any) error {
	done := make(chan error, 1)
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { done <- p.br.c.call(cctx, at.session, method, params, nil) }()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			if err != nil && at.w != nil && p.waitGone(ctx, at.w, 500*time.Millisecond) {
				return nil
			}
			return err
		case <-tick.C:
			if s.dialogOpen(p) || (at.w != nil && !p.has(at.w)) {
				return nil
			}
		}
	}
}

// input does one thing at at, all of it: a press that opens or closes a window
// is not let go of in another.
func (s *Service) input(ctx context.Context, p *page, at aim, in Input) error {
	if in.Type == "dialog" {
		p.mu.Lock()
		same := p.dialog != nil && p.dialog.ID == in.Box
		p.mu.Unlock()
		if !same {
			return nil // that one is gone; another waits for an answer of its own
		}
		return s.answer(ctx, p, in.Accept, in.Text)
	}
	if s.dialogOpen(p) {
		return nil // the page does not hear anything else
	}
	switch in.Type {
	case "click":
		n := max(in.Clicks, 1)
		for _, m := range []map[string]any{
			{"type": "mouseMoved", "x": in.X, "y": in.Y},
			{"type": "mousePressed", "x": in.X, "y": in.Y, "button": "left", "buttons": 1, "clickCount": n},
			{"type": "mouseReleased", "x": in.X, "y": in.Y, "button": "left", "clickCount": n},
		} {
			if err := s.send(ctx, p, at, "Input.dispatchMouseEvent", m); err != nil {
				return err
			}
		}
	case "scroll":
		return s.send(ctx, p, at, "Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": in.X, "y": in.Y, "deltaX": 0, "deltaY": in.DY})
	case "text":
		return s.send(ctx, p, at, "Input.insertText", map[string]any{"text": in.Text})
	case "key":
		k := humanKeys[in.Key]
		mods := 0
		if in.Shift {
			mods = 8
		}
		down := map[string]any{"type": "rawKeyDown", "key": in.Key, "code": in.Key, "windowsVirtualKeyCode": k.code, "modifiers": mods}
		if k.text != "" {
			down["type"], down["text"] = "keyDown", k.text
		}
		if k.command != "" {
			command := k.command
			if in.Shift && strings.HasPrefix(command, "move") {
				command += "AndModifySelection"
			}
			down["commands"] = []string{command}
		}
		if in.Key == "SelectAll" {
			down["key"], down["code"], down["modifiers"] = "a", "KeyA", 4
		}
		if err := s.send(ctx, p, at, "Input.dispatchKeyEvent", down); err != nil {
			return err
		}
		return s.send(ctx, p, at, "Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": down["key"], "code": down["code"], "windowsVirtualKeyCode": k.code, "modifiers": down["modifiers"]})
	case "open":
		target, err := CheckURL(in.URL)
		if err == nil {
			err = s.rules.blocksURL(target)
		}
		if err != nil {
			return err
		}
		return s.send(ctx, p, at, "Page.navigate", map[string]any{"url": target})
	case "close":
		if at.w == nil {
			return nil
		}
		return s.shut(p, at.w)
	case "reload":
		return s.send(ctx, p, at, "Page.reload", nil)
	case "back":
		prev, _, err := p.previous(ctx, at)
		if err != nil {
			return err
		}
		return s.send(ctx, p, at, "Page.navigateToHistoryEntry", map[string]any{"entryId": prev})
	}
	return nil
}

// liveLogin says what is remembered for the site the page is on.
func (s *Service) liveLogin(chat string, p *page, out *Live) {
	out.Site, out.Saved, out.SignedIn = "", false, false
	if s.logins == nil || out.URL == "" || out.Window { // a window's site is not the one that is signed in to
		return
	}
	out.Site = siteOfURL(out.URL)
	s.mu.Lock()
	agent := ""
	if c := s.chats[chat]; c != nil {
		agent = c.agent
	}
	s.mu.Unlock()
	if login, _, ok := s.logins.get(out.Site); ok {
		out.Saved = slices.Contains(login.Agents, agent)
	}
	out.SignedIn = slices.Contains(p.signed(), out.Site)
}
