package browser

import (
	"amadeus/internal/guardproxy"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	viewWidth, viewHeight = 1280, 800
	// maxPages is how many chats have a page open at once; one more closes the
	// page unused for longest.
	maxPages     = 6
	idleClose    = 10 * time.Minute
	startTimeout = 20 * time.Second
	openTimeout  = 30 * time.Second
	// settleMax: how long a loaded page may keep requesting before it is read.
	settleMax    = 6 * time.Second
	settleQuiet  = 300 * time.Millisecond
	jpegQuality  = 70
	maxURL       = 4096
	maxOOPFrames = 20
)

var (
	ErrNoPage      = errors.New("açık sayfa yok; önce action=open ile bir adres aç")
	ErrBusy        = errors.New("tarayıcı şu an başka sohbetlerde dolu; birazdan tekrar dene")
	ErrBadURL      = errors.New("yalnız http ve https adresleri açılır (kullanıcı adı ya da parola içeren adres olmaz)")
	ErrNoLink      = errors.New("bu numarada bağlantı yok; sayfayı action=read ile oku, numaralar son okumaya aittir")
	ErrNoHistory   = errors.New("geri gidilecek sayfa yok")
	ErrDownload    = errors.New("bu adres bir dosya indiriyor, sayfa açılmadı; sayfadaki bağlantısını BrowserAct action=download ile indir")
	ErrMoving      = errors.New("sayfa sürekli başka sayfaya geçiyor; birazdan action=read ile yeniden dene")
	ErrLoadTimeout = errors.New("sayfa zamanında açılmadı")
)

// LoadError is why a page did not open, in the browser's own words.
type LoadError struct{ Reason string }

func (e *LoadError) Error() string { return "sayfa açılamadı: " + e.Reason }

// Config of a Service.
type Config struct {
	Dir       string
	Cage      CageFunc
	BlockedIP func(net.IP) bool // addresses no page may reach
	Idle      time.Duration     // 0: idleClose
	// LoginKey is the key the remembered logins are encrypted with (LoginKey
	// of this package); nil: no login is remembered.
	LoginKey func(create bool) ([]byte, error)
}

// Service owns the one browser process and the chats' pages.
type Service struct {
	cfg Config

	mu     sync.Mutex
	procs  map[*browserProc]struct{} // running, one per page
	pages  map[string]*page
	closed bool

	downloading chan struct{} // one download at a time
	dlMu        sync.Mutex    // taken on the read loop: nothing waits under it
	dl          *download

	rules  *ruleStore
	logins *loginStore            // nil: none are remembered
	chats  map[string]*chatLogins // (mu)
}

type browserProc struct {
	p     *process
	c     *conn
	proxy *guardproxy.Proxy
}

// page is one chat's page, in a browser process of its own (H9.1e): cookies
// and storage are not shared and go when it closes, and a page that breaks its
// process open finds no other chat's in it.
type page struct {
	br        *browserProc  // nil until setup (written under Service.mu)
	lock      chan struct{} // one call at a time
	users     int           // calls holding or waiting for it (Service.mu)
	used      time.Time     // (Service.mu)
	holds     int           // cards open about it, and the person having it (Service.mu)
	human     bool          // the person wants it or has it: no new step of the bot (Service.mu)
	contextID string
	targetID  string
	session   string

	text  string // the last read, whole
	book  book   // what it numbered
	doc   string // the document it was of
	url   string
	title string

	mu        sync.Mutex
	loader    string // the main frame's current document
	reached   map[string]time.Time
	passed    map[string]bool   // documents seen since the last navigation began
	frames    map[string]string // attached out-of-process frames: session -> url
	dialogs   int
	says      []string // what those dialogs said
	asked     string   // the last question (confirm box) a dialog put, answered no
	accept    string   // the question the step at hand may answer yes to
	wanted    string   // the address of a window the page tried to open
	loading   bool     // the main frame is fetching something
	crashed   bool
	handed    string                // names the person's turn on it, "" when they have none; no step of the bot is left
	boxes     int64                 // message boxes shown to the person so far
	height    int                   // of the window; 0 is viewHeight
	dialog    *openDialog           // the box open since then: theirs to answer
	choose    chan chooser          // where the file chooser the step at hand opens is told
	logins    map[string]*usedLogin // remembered logins it holds, by site
	kept      time.Time             // when they were last written back (lock)
	windows   []*window             // the person's, the one in front last
	opening   []*window             // and those not attached yet
	windowSeq int64
	keptAt    time.Time // when a window was last kept
	laid      []string  // directories of files given to it, in the run directory
	// What Live saw last.
	liveURL, liveTitle string
	liveOf             string // the session they are of: the page or a window of it
	cast               *cast  // while it is watched
}

type openDialog struct {
	Dialog
	session string
}

func New(cfg Config) *Service {
	if cfg.Idle <= 0 {
		cfg.Idle = idleClose
	}
	s := &Service{cfg: cfg, procs: map[*browserProc]struct{}{}, pages: map[string]*page{}, downloading: make(chan struct{}, 1), chats: map[string]*chatLogins{}, rules: &ruleStore{dir: cfg.Dir}}
	if cfg.LoginKey != nil {
		s.logins = &loginStore{dir: cfg.Dir, key: cfg.LoginKey}
	}
	return s
}

// Close stops the browser for good (the gateway's shutdown).
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	var procs []*browserProc
	for br := range s.procs {
		procs = append(procs, br)
	}
	var signed []*page
	for _, p := range s.pages {
		if len(p.signed()) > 0 {
			signed = append(signed, p)
		}
	}
	s.mu.Unlock()
	var last sync.WaitGroup
	for _, p := range signed {
		last.Go(func() { s.dispose(p) }) // a few seconds at most
	}
	last.Wait()
	for _, br := range procs {
		br.p.kill()
	}
	end := time.After(5 * time.Second)
	for _, br := range procs {
		select {
		case <-br.p.done:
		case <-end:
			return
		}
	}
}

// Running reports whether a browser process is up (tests).
func (s *Service) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.procs) > 0
}

// start runs a browser for one page. It takes a while: not under s.mu.
func (s *Service) start(ctx context.Context) (*browserProc, error) {
	m, err := LoadManifest(s.cfg.Dir)
	if err != nil {
		return nil, err
	}
	proxy, err := guardproxy.Start(guardproxy.Config{BlockedIP: s.cfg.BlockedIP, Off: s.rules.blocks, Ports: guardproxy.BrowserPorts})
	if err != nil {
		return nil, err
	}
	p, err := launch(s.cfg.Cage, m, s.cfg.Dir, proxy.Port())
	if err != nil {
		proxy.Close()
		return nil, err
	}
	br := &browserProc{p: p, proxy: proxy}
	br.c = newConn(p.r, p.w, func(m cdpMessage) { s.event(br, m) })
	s.mu.Lock()
	closed := s.closed
	if !closed {
		s.procs[br] = struct{}{}
	}
	s.mu.Unlock()
	go func() {
		select {
		case <-br.c.done:
		case <-p.done:
			br.c.close()
		}
		p.kill()
		proxy.Close()
		s.mu.Lock()
		s.dropLocked(br)
		s.mu.Unlock()
	}()
	if closed {
		p.kill()
		return nil, ErrGone
	}
	sctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	if err := br.c.call(sctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true}, nil); err != nil {
		p.kill()
		return nil, err
	}
	go s.reap(br)
	return br, nil
}

func (s *Service) dropLocked(br *browserProc) {
	for key, p := range s.pages {
		if p.br == br {
			delete(s.pages, key)
		}
	}
	delete(s.procs, br)
}

// reap closes br's page once it is idle, and br with it; a br that is no
// page's any more goes too.
func (s *Service) reap(br *browserProc) {
	tick := time.NewTicker(min(s.cfg.Idle/2, 30*time.Second))
	defer tick.Stop()
	for alone := 0; alone < 2; { // twice: its page may be writing its logins back
		select {
		case <-br.c.done:
			return
		case <-tick.C:
		}
		s.mu.Lock()
		var gone, mine *page
		for key, p := range s.pages {
			if p.br != br {
				continue
			}
			mine = p
			idle := s.cfg.Idle
			if p.holds > 0 {
				idle = max(idle, longestAsked)
			}
			if p.users == 0 && time.Since(p.used) > idle {
				delete(s.pages, key)
				gone = p
			}
		}
		s.mu.Unlock()
		if gone != nil {
			s.dispose(gone)
			return
		}
		if mine != nil {
			alone = 0
		} else {
			alone++
		}
	}
	br.p.kill()
}

// end stops the page's browser; its run directory goes with it.
func (s *Service) end(p *page) {
	s.mu.Lock()
	br := p.br
	s.mu.Unlock()
	if br != nil && br.p != nil {
		br.p.kill()
	}
}

// acquire hands out chat's page for one call; create opens one when there is
// none. The caller must release it.
func (s *Service) acquire(ctx context.Context, chat string, create bool) (*page, func(), error) {
	return s.enter(ctx, chat, create, false)
}

// enter is acquire for the bot, or for the person who has the page.
func (s *Service) enter(ctx context.Context, chat string, create, human bool) (*page, func(), error) {
	s.mu.Lock()
	if c := s.chats[chat]; c != nil && !human && !s.AgentAllowed(c.agent) {
		s.mu.Unlock()
		return nil, nil, ErrBotOff
	}
	p := s.pages[chat]
	var evicted *page
	if p == nil {
		if !create {
			s.mu.Unlock()
			return nil, nil, ErrNoPage
		}
		if s.closed {
			s.mu.Unlock()
			return nil, nil, ErrGone
		}
		if len(s.pages) >= maxPages {
			oldKey := ""
			for key, q := range s.pages {
				if q.users == 0 && !q.human && (evicted == nil || (q.holds == 0 && evicted.holds > 0) ||
					((q.holds > 0) == (evicted.holds > 0) && q.used.Before(evicted.used))) {
					oldKey, evicted = key, q
				}
			}
			if evicted == nil {
				s.mu.Unlock()
				return nil, nil, ErrBusy
			}
			delete(s.pages, oldKey)
		}
		p = &page{lock: make(chan struct{}, 1), reached: map[string]time.Time{}, passed: map[string]bool{}, frames: map[string]string{}}
		s.pages[chat] = p
	}
	if p.human && !human {
		s.mu.Unlock()
		return nil, nil, ErrHuman
	}
	p.users++
	s.mu.Unlock()
	if evicted != nil {
		go s.dispose(evicted)
	}
	leave := func() {
		s.mu.Lock()
		p.users--
		p.used = time.Now()
		s.mu.Unlock()
	}
	select {
	case p.lock <- struct{}{}:
	case <-ctx.Done():
		leave()
		return nil, nil, ctx.Err()
	}
	release := func() { s.keepSoon(p); <-p.lock; leave() }
	// The call before this one may have let the page go (closed, failed to
	// open): start over instead of using what is being taken down.
	s.mu.Lock()
	current, taken := s.pages[chat] == p, p.human && !human
	s.mu.Unlock()
	if taken { // while this step waited for the one before it
		release()
		return nil, nil, ErrHuman
	}
	if !current {
		release()
		return s.enter(ctx, chat, create, human)
	}
	if p.session == "" {
		if err := s.setup(ctx, p); err != nil {
			s.forget(chat, p)
			release()
			return nil, nil, err
		}
	}
	return p, release, nil
}

func (s *Service) forget(chat string, p *page) {
	s.mu.Lock()
	if s.pages[chat] == p {
		delete(s.pages, chat)
	}
	s.mu.Unlock()
	go s.dispose(p)
}

// setup opens the page's context and target.
func (s *Service) setup(ctx context.Context, p *page) error {
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	br, err := s.start(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	mine := slices.Contains(slices.Collect(maps.Values(s.pages)), p) // not let go of meanwhile
	if mine {
		p.br = br
	}
	s.mu.Unlock()
	if !mine {
		br.p.kill()
		return ErrGone
	}
	c := br.c
	var bc struct {
		ID string `json:"browserContextId"`
	}
	if err := c.call(ctx, "", "Target.createBrowserContext", map[string]any{"disposeOnDetach": true}, &bc); err != nil {
		return err
	}
	p.contextID = bc.ID
	if err := c.call(ctx, "", "Browser.setDownloadBehavior", map[string]any{"behavior": "deny", "browserContextId": bc.ID}, nil); err != nil {
		return err
	}
	var tg struct {
		ID string `json:"targetId"`
	}
	if err := c.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank", "browserContextId": bc.ID, "width": viewWidth, "height": viewHeight}, &tg); err != nil {
		return err
	}
	var at struct {
		Session string `json:"sessionId"`
	}
	if err := c.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": tg.ID, "flatten": true}, &at); err != nil {
		return err
	}
	s.mu.Lock() // event looks pages up by these
	p.targetID, p.session = tg.ID, at.Session
	s.mu.Unlock()
	for _, step := range []struct {
		method string
		params any
	}{
		{"Page.enable", nil},
		{"Page.setLifecycleEventsEnabled", map[string]any{"enabled": true}},
		{"Page.setInterceptFileChooserDialog", map[string]any{"enabled": true}}, // no chooser opens
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": viewWidth, "height": viewHeight, "deviceScaleFactor": 1, "mobile": false}},
		{"Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": false, "flatten": true}},
	} {
		if err := c.call(ctx, at.Session, step.method, step.params, nil); err != nil {
			s.mu.Lock()
			p.session = ""
			s.mu.Unlock()
			return err
		}
	}
	return nil
}

// event runs on the connection's read loop: it never waits for an answer.
func (s *Service) event(br *browserProc, m cdpMessage) {
	fire := func(session, method string, params any) {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = br.c.call(ctx, session, method, params, nil)
		}()
	}
	switch m.Method {
	case "Target.targetCreated":
		// A window a page opened by itself: nobody drives it, so it goes.
		var e struct {
			Info struct {
				ID     string `json:"targetId"`
				Type   string `json:"type"`
				Opener string `json:"openerId"`
				Talks  bool   `json:"canAccessOpener"`
				Ctx    string `json:"browserContextId"`
			} `json:"targetInfo"`
		}
		if json.Unmarshal(m.Params, &e) == nil && e.Info.Type == "page" && e.Info.Opener != "" {
			// One the person's page opened and talks to is kept for them.
			if p := s.pageOfContext(br, e.Info.Ctx); p != nil && e.Info.Talks {
				if w := p.opened(e.Info.ID); w != nil {
					go s.keepWindow(p, w)
					return
				}
			}
			fire("", "Target.closeTarget", map[string]any{"targetId": e.Info.ID})
		}
	case "Target.targetDestroyed":
		var e struct {
			ID string `json:"targetId"`
		}
		if json.Unmarshal(m.Params, &e) == nil {
			s.windowGone(br, e.ID)
		}
	case "Page.javascriptDialogOpening":
		var e struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(m.Params, &e)
		yes := e.Type == "beforeunload"
		if p := s.pageOf(br, m.SessionID); p != nil {
			said := cut(strings.Join(strings.Fields(e.Message), " "), 300)
			p.mu.Lock()
			if p.handed != "" { // the person reads it and answers
				p.boxes++
				p.dialog = &openDialog{Dialog: Dialog{ID: p.boxes, Kind: e.Type, Message: said}, session: m.SessionID}
				p.mu.Unlock()
				return
			}
			if !yes {
				p.dialogs++
				if len(p.says) < 3 {
					p.says = append(p.says, said)
				}
			}
			if e.Type == "confirm" {
				// Yes only to the question a person approved, and once.
				if yes = said != "" && said == p.accept; yes {
					p.accept = ""
				} else {
					p.asked = said
				}
			}
			p.mu.Unlock()
		}
		fire(m.SessionID, "Page.handleJavaScriptDialog", map[string]any{"accept": yes})
	case "Browser.downloadWillBegin", "Browser.downloadProgress":
		s.downloadEvent(br, m, fire)
	case "Fetch.requestPaused":
		s.asFile(br, m, fire)
	case "Page.fileChooserOpened":
		var e struct {
			Frame   string `json:"frameId"`
			Mode    string `json:"mode"`
			Backend int64  `json:"backendNodeId"`
		}
		if p := s.pageOf(br, m.SessionID); p != nil && json.Unmarshal(m.Params, &e) == nil {
			p.mu.Lock()
			if p.choose != nil {
				select {
				case p.choose <- chooser{session: m.SessionID, frame: e.Frame, single: e.Mode == "selectSingle", backend: e.Backend}:
				default:
				}
			}
			p.mu.Unlock()
		}
	case "Page.screencastFrame":
		var e struct {
			Data string `json:"data"`
			ID   int64  `json:"sessionId"` // of the picture, not the target's
		}
		if json.Unmarshal(m.Params, &e) == nil {
			if p := s.pageOf(br, m.SessionID); p != nil {
				p.castFrame(m.SessionID, e.Data)
			}
			// At once, also when nobody takes them this fast: the browser drops what
			// changes while answers are missing, the last picture too.
			fire(m.SessionID, "Page.screencastFrameAck", map[string]any{"sessionId": e.ID})
		}
	case "Page.javascriptDialogClosed":
		if p := s.pageOf(br, m.SessionID); p != nil {
			p.mu.Lock()
			if p.dialog != nil && p.dialog.session == m.SessionID {
				p.dialog = nil
			}
			p.mu.Unlock()
		}
	case "Page.windowOpen":
		var e struct {
			URL string `json:"url"`
		}
		if p := s.pageOf(br, m.SessionID); p != nil && json.Unmarshal(m.Params, &e) == nil {
			if u, err := CheckURL(e.URL); err == nil {
				p.mu.Lock()
				if p.handed == "" || time.Since(p.keptAt) > time.Second { // else it has its window
					p.wanted = u
				}
				p.mu.Unlock()
			}
		}
	case "Page.frameStartedLoading", "Page.frameStoppedLoading":
		var e struct {
			Frame string `json:"frameId"`
		}
		if p := s.pageOf(br, m.SessionID); p != nil && json.Unmarshal(m.Params, &e) == nil && e.Frame == p.targetID {
			p.mu.Lock()
			p.loading = m.Method == "Page.frameStartedLoading"
			p.mu.Unlock()
		}
	case "Page.lifecycleEvent":
		var e struct {
			Frame  string `json:"frameId"`
			Loader string `json:"loaderId"`
			Name   string `json:"name"`
		}
		p := s.pageOf(br, m.SessionID)
		if p == nil || json.Unmarshal(m.Params, &e) != nil || e.Frame != p.targetID {
			return
		}
		p.mu.Lock()
		if e.Loader != p.loader {
			p.loader, p.reached = e.Loader, map[string]time.Time{}
			p.passed[e.Loader] = true
		}
		p.reached[e.Name] = time.Now()
		p.mu.Unlock()
	case "Target.attachedToTarget":
		var e struct {
			Session string `json:"sessionId"`
			Info    struct {
				Type string `json:"type"`
				URL  string `json:"url"`
			} `json:"targetInfo"`
		}
		if m.SessionID == "" || json.Unmarshal(m.Params, &e) != nil || e.Info.Type != "iframe" {
			return
		}
		if p := s.pageOf(br, m.SessionID); p != nil {
			p.mu.Lock()
			ok := len(p.frames) < maxOOPFrames
			if w := p.windowOf(m.SessionID); w != nil {
				if ok = len(w.frames) < maxOOPFrames; ok {
					w.frames[e.Session] = true
				}
			} else if ok {
				p.frames[e.Session] = e.Info.URL
			}
			p.mu.Unlock()
			if ok { // frames inside this one, and its message boxes
				fire(e.Session, "Page.enable", nil)
				fire(e.Session, "Page.setInterceptFileChooserDialog", map[string]any{"enabled": true})
				fire(e.Session, "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": false, "flatten": true})
			}
		}
	case "Target.detachedFromTarget":
		var e struct {
			Session string `json:"sessionId"`
		}
		if json.Unmarshal(m.Params, &e) != nil {
			return
		}
		if p := s.pageOf(br, m.SessionID); p != nil {
			p.mu.Lock()
			delete(p.frames, e.Session)
			if w := p.windowOf(m.SessionID); w != nil {
				delete(w.frames, e.Session)
			}
			p.mu.Unlock()
		}
	case "Inspector.targetCrashed":
		if p := s.pageOf(br, m.SessionID); p != nil {
			p.mu.Lock()
			w := p.windowOf(m.SessionID)
			if w == nil {
				p.crashed = true
			}
			p.mu.Unlock()
			if w != nil {
				fire("", "Target.closeTarget", map[string]any{"targetId": w.targetID})
			}
		}
	}
}

// pageOf finds the page a session belongs to: its own, or a frame's of it.
//
// Only one of br: what a browser says is about its own page.
func (s *Service) pageOf(br *browserProc, session string) *page {
	if session == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.pages {
		if p.br != br {
			continue
		}
		if p.session == session {
			return p
		}
		p.mu.Lock()
		_, ok := p.frames[session]
		ok = ok || p.windowOf(session) != nil
		p.mu.Unlock()
		if ok {
			return p
		}
	}
	return nil
}

// CheckURL is raw as an address the browser may be sent to.
func CheckURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || len(raw) > maxURL || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return "", ErrBadURL
	}
	return u.String(), nil
}

// View is what a page says after a step.
type View struct {
	URL, Title string
	Status     int    // the document's HTTP status, 0 when unknown
	Text       string // the asked part of the page's text
	Offset     int    // where Text begins, in characters
	Next       int    // the offset of the rest, 0 at the end
	Total      int
	Dialogs    int      // message boxes the page opened since the last step, dismissed
	Says       []string // what the first of them said
	Wanted     string   // the address of a window the page tried to open since; it was closed
	Login      string   // the site, when its remembered login may be used here and is not
	Position   int      // how far down the page is scrolled, percent
}

// Open opens an address in chat's page and reads it.
func (s *Service) Open(ctx context.Context, chat, raw string, max int) (View, error) {
	target, err := CheckURL(raw)
	if err != nil {
		return View{}, err
	}
	p, release, err := s.acquire(ctx, chat, true)
	if err != nil {
		return View{}, err
	}
	defer release()
	return s.navigate(ctx, chat, p, target, max)
}

// Link is the address and the name of link n of the last read.
func (s *Service) Link(ctx context.Context, chat string, n int) (address, name string, err error) {
	p, release, err := s.acquire(ctx, chat, false)
	if err != nil {
		return "", "", err
	}
	defer release()
	if n < 1 || n > len(p.book.elements) || p.book.elements[n-1].url == "" {
		return "", "", ErrNoLink
	}
	return p.book.elements[n-1].url, p.book.elements[n-1].name, nil
}

// OpenLink opens link n of the last read.
func (s *Service) OpenLink(ctx context.Context, chat string, n, max int) (View, error) {
	p, release, err := s.acquire(ctx, chat, false)
	if err != nil {
		return View{}, err
	}
	defer release()
	if n < 1 || n > len(p.book.elements) || p.book.elements[n-1].url == "" {
		return View{}, ErrNoLink
	}
	target, err := CheckURL(p.book.elements[n-1].url)
	if err != nil {
		return View{}, err
	}
	return s.navigate(ctx, chat, p, target, max)
}

func (s *Service) navigate(ctx context.Context, chat string, p *page, target string, max int) (View, error) {
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	if err := s.rules.blocksURL(target); err != nil {
		return View{}, err
	}
	began := time.Now()
	p.forgetText() // numbers of a page that is going away
	p.mu.Lock()
	p.passed = map[string]bool{}
	p.mu.Unlock()
	var nav struct {
		Loader   string `json:"loaderId"`
		Err      string `json:"errorText"`
		Download bool   `json:"isDownload"`
	}
	err := p.br.c.call(ctx, p.session, "Page.navigate", map[string]any{"url": target}, &nav)
	if err == nil {
		switch {
		case nav.Download:
			return View{}, ErrDownload
		case nav.Err != "":
			if u, uerr := url.Parse(target); uerr == nil && p.br.proxy.WasBlocked(u.Host, began) {
				return View{}, ErrBlocked
			}
			if p.br.proxy.RefusedSince(began) && strings.Contains(nav.Err, "TUNNEL") { // led to one
				return View{}, ErrOffLimits
			}
			return View{}, &LoadError{Reason: nav.Err}
		}
		if nav.Loader == "" { // a place on the page that is open: nothing loads
			err = sleep(ctx, settleQuiet)
		} else {
			err = p.settle(ctx, nav.Loader)
		}
	}
	if err != nil {
		return View{}, s.stepError(ctx, chat, p, err)
	}
	return s.read(ctx, chat, p, 0, max, began)
}

func (p *page) forgetText() {
	p.text, p.book, p.doc = "", book{}, ""
	p.mu.Lock()
	p.asked = ""
	p.mu.Unlock()
}

// stepError names a failed step, and lets go of a page that cannot be used.
func (s *Service) stepError(ctx context.Context, chat string, p *page, err error) error {
	p.mu.Lock()
	crashed := p.crashed
	p.mu.Unlock()
	if crashed {
		s.forget(chat, p)
		return ErrGone
	}
	if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		stop, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = p.br.c.call(stop, p.session, "Page.stopLoading", nil, nil)
		if errors.Is(ctx.Err(), context.Canceled) {
			return context.Canceled
		}
		return ErrLoadTimeout
	}
	return err
}

// settle waits until the main document is parsed and has mostly stopped
// asking for more, at most settleMax after it was parsed. want is the document
// of the navigation, "" when it stayed on the same one.
func (p *page) settle(ctx context.Context, want string) error {
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		p.mu.Lock()
		crashed := p.crashed
		// A script may send the page on at once: the document asked for can come
		// and go between two looks, and the one after it is the one awaited.
		seen := want == "" || p.passed[want]
		parsed, idle := p.reached["DOMContentLoaded"], p.reached["networkAlmostIdle"]
		p.mu.Unlock()
		if crashed {
			return ErrGone
		}
		if seen && !parsed.IsZero() &&
			((!idle.IsZero() && time.Since(idle) > settleQuiet) || time.Since(parsed) > settleMax) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.br.c.done:
			return ErrGone
		case <-tick.C:
		}
	}
}

// Read gives the page's text from offset on; offset 0 reads the page anew.
func (s *Service) Read(ctx context.Context, chat string, offset, max int) (View, error) {
	p, release, err := s.acquire(ctx, chat, false)
	if err != nil {
		return View{}, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	if offset > 0 && p.text != "" {
		return p.view(offset, max), nil
	}
	return s.read(ctx, chat, p, offset, max, time.Now())
}

// document names the main document the page is on.
func (p *page) document() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.loader
}

type pageInfo struct {
	URL    string `json:"u"`
	Title  string `json:"t"`
	Status int    `json:"s"`
	Pos    int    `json:"p"`
}

const infoScript = `(()=>{const n=performance.getEntriesByType('navigation')[0],d=document.scrollingElement||document.documentElement,h=d.scrollHeight-innerHeight;
return {u:location.href,t:document.title,s:n&&n.responseStatus||0,p:h>4?Math.round(100*d.scrollTop/h):100}})()`

// eval runs a script of ours in a world of its own: the page's scripts cannot
// see it or replace what it uses.
func (p *page) eval(ctx context.Context, script string, out any) error {
	return p.evalAt(ctx, p.main(), script, out)
}

func (p *page) evalAt(ctx context.Context, at aim, script string, out any) error {
	var world struct {
		ID int64 `json:"executionContextId"`
	}
	if err := p.br.c.call(ctx, at.session, "Page.createIsolatedWorld", map[string]any{"frameId": at.targetID, "worldName": "amadeus"}, &world); err != nil {
		return err
	}
	var res struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception json.RawMessage `json:"exceptionDetails"`
	}
	if err := p.br.c.call(ctx, at.session, "Runtime.evaluate", map[string]any{"expression": script, "contextId": world.ID, "returnByValue": true}, &res); err != nil {
		return err
	}
	if len(res.Exception) > 0 {
		return errors.New("browser: page script failed")
	}
	return json.Unmarshal(res.Result.Value, out)
}

// info is where the page is now. A page that ended up on an address the proxy
// refused is an error, not a page.
func (p *page) info(ctx context.Context, since time.Time) (pageInfo, error) {
	var in pageInfo
	if err := p.eval(ctx, infoScript, &in); err != nil {
		return in, err
	}
	u, err := url.Parse(in.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return in, &LoadError{Reason: "sayfa web dışı bir adrese gitti"}
	}
	if err := p.br.proxy.Refuses(u.Host); err != nil {
		return in, err
	}
	if in.Status == 403 && p.br.proxy.WasBlocked(u.Host, since) {
		return in, ErrBlocked
	}
	return in, nil
}

func (s *Service) read(ctx context.Context, chat string, p *page, offset, max int, since time.Time) (View, error) {
	var in pageInfo
	var text string
	var b book
	var before string
	for try := 0; ; try++ {
		before = p.document()
		var err error
		if in, err = p.info(ctx, since); err == nil {
			b = book{}
			if before == p.doc {
				b = p.book.clone() // what is still there keeps its number
			}
			text, err = p.snapshot(ctx, in.URL, &b)
		}
		// The page moved on while it was read: its address and its text could be
		// of two documents, and an error of the one that left. Read the new one.
		if p.document() != before && ctx.Err() == nil {
			if try == 3 {
				return View{}, ErrMoving
			}
			if err := p.settle(ctx, ""); err != nil {
				return View{}, s.stepError(ctx, chat, p, err)
			}
			continue
		}
		if err != nil {
			return View{}, s.stepError(ctx, chat, p, err)
		}
		break
	}
	p.url, p.title, p.text, p.book, p.doc = in.URL, in.Title, text, b, before
	v := p.view(offset, max)
	v.Status, v.Position = in.Status, in.Pos
	v.Login = s.Offer(chat, in.URL).Site
	return v, nil
}

func (p *page) view(offset, max int) View {
	runes := []rune(p.text)
	v := View{URL: p.url, Title: p.title, Total: len(runes), Position: -1}
	p.takeSaid(&v)
	v.Offset = min(max0(offset), len(runes))
	end := min(v.Offset+max, len(runes))
	if end < len(runes) {
		// End at a line where there is one near.
		for i := end; i > end-400 && i > v.Offset; i-- {
			if runes[i-1] == '\n' {
				end = i
				break
			}
		}
		v.Next = end
	}
	v.Text = string(runes[v.Offset:end])
	return v
}

func max0(n int) int { return max(n, 0) }

// takeSaid moves what the page tried to say since the last step to v.
func (p *page) takeSaid(v *View) {
	p.mu.Lock()
	defer p.mu.Unlock()
	v.Dialogs, v.Says, v.Wanted = p.dialogs, p.says, p.wanted
	p.dialogs, p.says, p.wanted = 0, nil, ""
}

// Scroll turns the mouse wheel over the page's middle, screens at a time
// (negative: up), so a list inside the page scrolls as well.
func (s *Service) Scroll(ctx context.Context, chat string, screens float64) (View, error) {
	p, release, err := s.acquire(ctx, chat, false)
	if err != nil {
		return View{}, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	began := time.Now()
	err = p.br.c.call(ctx, p.session, "Input.dispatchMouseEvent", map[string]any{
		"type": "mouseWheel", "x": viewWidth / 2, "y": viewHeight / 2, "deltaX": 0, "deltaY": screens * float64(p.tall()) * 0.9}, nil)
	if err == nil {
		err = sleep(ctx, 800*time.Millisecond) // what the scroll loads
	}
	if err != nil {
		return View{}, s.stepError(ctx, chat, p, err)
	}
	in, err := p.info(ctx, began)
	if err != nil {
		return View{}, s.stepError(ctx, chat, p, err)
	}
	v := View{URL: in.URL, Title: in.Title, Position: in.Pos}
	p.takeSaid(&v)
	return v, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// previous is the history entry before the current one.
func (p *page) previous(ctx context.Context, at aim) (id int64, address string, err error) {
	var h struct {
		Current int `json:"currentIndex"`
		Entries []struct {
			ID  int64  `json:"id"`
			URL string `json:"url"`
		} `json:"entries"`
	}
	if err := p.br.c.call(ctx, at.session, "Page.getNavigationHistory", nil, &h); err != nil {
		return 0, "", err
	}
	if h.Current < 1 || h.Current >= len(h.Entries) {
		return 0, "", ErrNoHistory
	}
	prev := h.Entries[h.Current-1]
	if _, err := CheckURL(prev.URL); err != nil {
		return 0, "", ErrNoHistory // the empty page every chat starts on
	}
	return prev.ID, prev.URL, nil
}

// Back goes to the page before this one and reads it.
func (s *Service) Back(ctx context.Context, chat string, max int) (View, error) {
	p, release, err := s.acquire(ctx, chat, false)
	if err != nil {
		return View{}, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	began := time.Now()
	prev, address, err := p.previous(ctx, p.main())
	if err != nil {
		return View{}, s.stepError(ctx, chat, p, err)
	}
	if Doing(address) && slices.Contains(p.signed(), siteOfURL(address)) {
		return View{}, refused("önceki sayfanın adresi kullanıcının hesabında bir şey değiştirebilir; gitmek istediğin sayfayı action=open ile aç")
	}
	p.mu.Lock()
	p.reached = map[string]time.Time{}
	p.mu.Unlock()
	p.forgetText()
	err = p.br.c.call(ctx, p.session, "Page.navigateToHistoryEntry", map[string]any{"entryId": prev}, nil)
	if err == nil {
		// A step within one document sends no load events: wait a little for them.
		if err = sleep(ctx, settleQuiet); err == nil {
			p.mu.Lock()
			loading := len(p.reached) > 0
			p.mu.Unlock()
			if loading {
				err = p.settle(ctx, "")
			}
		}
	}
	if err != nil {
		return View{}, s.stepError(ctx, chat, p, err)
	}
	return s.read(ctx, chat, p, 0, max, began)
}

// Screenshot is what the page shows right now, as a JPEG.
func (s *Service) Screenshot(ctx context.Context, chat string) (View, []byte, error) {
	p, release, err := s.acquire(ctx, chat, false)
	if err != nil {
		return View{}, nil, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	in, err := p.info(ctx, time.Now())
	if err != nil {
		return View{}, nil, s.stepError(ctx, chat, p, err)
	}
	var shot struct {
		Data string `json:"data"`
	}
	if err := p.br.c.call(ctx, p.session, "Page.captureScreenshot", map[string]any{"format": "jpeg", "quality": jpegQuality}, &shot); err != nil {
		return View{}, nil, s.stepError(ctx, chat, p, err)
	}
	data, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil {
		return View{}, nil, err
	}
	v := View{URL: in.URL, Title: in.Title, Position: in.Pos}
	p.takeSaid(&v)
	return v, data, nil
}

// ClosePage closes chat's page and forgets its cookies; false when it had none.
func (s *Service) ClosePage(ctx context.Context, chat string) (bool, error) {
	p, release, err := s.acquire(ctx, chat, false)
	if errors.Is(err, ErrNoPage) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer release()
	s.forget(chat, p)
	return true, nil
}
