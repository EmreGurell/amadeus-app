package computer

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

var (
	ErrRules        = errors.New("bilgisayar kuralları okunamadı; bilgisayar kullanımı bu yüzden kapalı")
	ErrRulesFull    = errors.New("liste dolu")
	ErrNoApp        = errors.New("bu adla bir uygulama yok; adını Uygulamalar klasöründeki gibi yaz")
	ErrClosedApp    = errors.New("bu uygulama bilgisayar kullanımına her zaman kapalı; başka yoldan deneme, web siteleri için Browser aracını kullan")
	ErrBlockedApp   = errors.New("kullanıcı bu uygulamayı botlara kapattı (Ayarlar > Güvenlik); başka yoldan deneme, gerekiyorsa kullanıcıya söyle")
	ErrBotOff       = errors.New("bu botun bilgisayar kullanma izni yok (Ayarlar > Güvenlik)")
	ErrNeedsAsk     = errors.New("uygulama için kullanıcının izni gerekiyor")
	ErrNotRunning   = errors.New("uygulama açık değil; önce action=open")
	ErrNoWindow     = errors.New("uygulamanın açık penceresi yok; action=open ile aç ya da kullanıcıya söyle")
	ErrWindowGone   = errors.New("bu pencere artık yok; uygulamayı action=read ile yeniden oku")
	ErrNothingRead  = errors.New("önce Computer action=read ile bir pencere oku")
	ErrNotReady     = errors.New("pencerenin içi okunamıyor: başka bir masaüstünde (Space) olabilir ya da henüz açılıyor; biraz sonra yeniden dene, olmazsa kullanıcıdan pencereyi bulunduğu masaüstüne getirmesini iste")
	ErrStale        = errors.New("pencere değişti; action=read ile yeniden oku ve yeni numarayı kullan")
	ErrNoElement    = errors.New("bu numarada bir öğe yok; numaralar her okumada yenilenir")
	ErrBusy         = errors.New("bilgisayarı şu an başka bir sohbet kullanıyor; biraz sonra yeniden dene")
	ErrNoPicture    = errors.New("pencerenin görüntüsü alınamadı; action=read ile yazılarını oku")
	ErrNotInstalled = errors.New("CuaDriver kurulu değil; bilgisayar kullanımı için gerekli")
	ErrVersion      = errors.New("CuaDriver'ın bu sürümü desteklenmiyor")
	ErrSignature    = errors.New("CuaDriver'ın imzası doğrulanamadı; bu yüzden kullanılmıyor")
	ErrPermissions  = errors.New("CuaDriver'ın macOS izinleri eksik; kullanıcı Sistem Ayarları > Gizlilik ve Güvenlik altında Erişilebilirlik ile Ekran Kaydı'nı CuaDriver için açmalı")
	ErrNoAnswer     = errors.New("CuaDriver yanıt vermedi; biraz sonra yeniden dene")
)

// UnsureError: the step was sent, what it did could not be read.
type UnsureError struct{ Err error }

func (e *UnsureError) Error() string {
	return "adım gönderildi ama sonucu okunamadı (" + e.Err.Error() + "); yinelemeden önce action=read ile pencereye bak"
}
func (e *UnsureError) Unwrap() error { return e.Err }

const (
	callWait  = 25 * time.Second
	holdFor   = 45 * time.Second // the computer stays a chat's this long after its last step
	queueWait = 60 * time.Second
	idleAfter = 10 * time.Minute
	openWait  = 10 * time.Second
	settle    = 400 * time.Millisecond
)

type Config struct {
	Dir   string
	Apps  Apps
	Start func(ctx context.Context, dir string, bundles []string) (Driver, error)
}

// Service is the one computer all chats share: one chat at a time.
type Service struct {
	conf  Config
	rules ruleStore

	step chan struct{} // held for one step; guards the driver

	driver   Driver
	bundles  []string // what the driver may touch
	lastUsed time.Time

	mu     sync.Mutex
	closed bool
	holder string // by family: a chat and its sub-agents take turns freely
	until  time.Time
	chats  map[string]*chat
	apps   []App
	appsAt time.Time
	// allowed changes: the driver is started again before its next call.
	dropped bool
	// patience is how long a step waits for the person to leave the app.
	patience time.Duration
	life     context.Context // ends with Close, and with it what the driver is being asked
	stop     context.CancelFunc
}

type chat struct {
	agent  string
	over   string           // a sub-agent's: the chat it works for (H9.1j)
	grants map[string]Level // by bundle, for this chat
	seen   *seen            // whose numbers the bot has
	shot   *seen            // whose picture it has

	// What the person sees of it (live.go).
	human   bool // they stopped the bot
	busy    bool
	waiting bool
	app     App
	title   string // the window's
	doing   string
	name    string
	done    bool
	used    time.Time
}

// seen is the window the chat read last.
type seen struct {
	app      App
	pid      int
	window   Window
	elements map[int]element
	picture  []byte // of a shot, and its size
	w, h     float64
}

// Sight is a window as the bot reads it.
type Sight struct {
	App     App
	Window  Window
	Windows []Window // the app's others, by title
	Text    string
	Menus   []string // the app's
	Image   []byte
	Mime    string
	W, H    int // the picture's
}

func New(conf Config) *Service {
	if conf.Apps == nil {
		conf.Apps = System{}
	}
	if conf.Start == nil {
		conf.Start = StartDriver
	}
	s := &Service{conf: conf, rules: ruleStore{dir: conf.Dir}, step: make(chan struct{}, 1), chats: map[string]*chat{}, patience: personWait}
	s.life, s.stop = context.WithCancel(context.Background())
	go s.idle()
	return s
}

// idle ends a driver nobody uses.
func (s *Service) idle() {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-s.life.Done():
			return
		case <-t.C:
			select {
			case s.step <- struct{}{}:
				if s.driver != nil && time.Since(s.lastUsed) > idleAfter {
					s.end()
				}
				<-s.step
			default:
			}
		}
	}
}

// end runs under step.
func (s *Service) end() {
	if s.driver != nil {
		s.driver.Close()
		s.driver, s.bundles = nil, nil
	}
}

func (s *Service) Close() {
	s.mu.Lock()
	was := s.closed
	s.closed = true
	s.mu.Unlock()
	if was {
		return
	}
	s.stop()
	s.step <- struct{}{} // held for good: no step comes after
	s.end()
}

// Bind says whose bot the chat's next steps are.
func (s *Service) Bind(id, agent string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.chat(id)
	if c.agent != agent {
		c.agent, c.grants, c.seen, c.shot = agent, map[string]Level{}, nil, nil // the person's stop holds for any bot
	}
}

// Under says id is a sub-agent of the chat over: stopping that chat's bot
// stops it as well.
func (s *Service) Under(id, over string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chat(id).over = over
}

// family runs under s.mu: the chat whose computer turn id's steps are.
func (s *Service) family(id string) string {
	if c := s.chats[id]; c != nil && c.over != "" {
		return c.over
	}
	return id
}

// each runs under s.mu: f for id and its sub-agents.
func (s *Service) each(id string, f func(*chat)) {
	for key, c := range s.chats {
		if key == id || c.over == id {
			f(c)
		}
	}
}

// Drop forgets a sub-agent that is gone.
func (s *Service) Drop(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.chats, id)
}

// chat runs under s.mu.
func (s *Service) chat(id string) *chat {
	c := s.chats[id]
	if c == nil {
		c = &chat{grants: map[string]Level{}}
		s.chats[id] = c
	}
	return c
}

// AgentAllowed reports whether agent may use the computer: only the bots the
// person chose.
func (s *Service) AgentAllowed(agent string) bool {
	r, err := s.rules.get()
	return err == nil && agent != "" && slices.Contains(r.Agents, agent)
}

func (s *Service) Rules() (Rules, error) { return s.rules.get() }

// AllowAgent gives a bot the computer or takes it, which ends what it was
// doing at its next step.
func (s *Service) AllowAgent(agent string, on bool) error {
	return s.rules.change(func(r *Rules) error { return r.setAgent(agent, on) })
}

// SetApp keeps the person's answer for an app. What chats were given for it is
// forgotten: the new answer is the only one.
func (s *Service) SetApp(ctx context.Context, bundle string, level Level) error {
	rule := AppRule{Bundle: bundle, Name: bundle, Level: level}
	if level == View || level == Control {
		if Closed(bundle) {
			return ErrClosedApp
		}
	}
	if level != Ask {
		apps, err := s.installed(ctx)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(apps, func(a App) bool { return strings.EqualFold(a.Bundle, bundle) })
		if i < 0 {
			return ErrNoApp
		}
		rule.Bundle, rule.Name = apps[i].Bundle, apps[i].Name
	}
	if err := s.rules.change(func(r *Rules) error { return r.setApp(rule) }); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.chats {
		delete(c.grants, strings.ToLower(bundle))
	}
	s.dropped = true
	return nil
}

// Installed are the apps the person may choose from.
func (s *Service) Installed(ctx context.Context) ([]App, error) {
	apps, err := s.installed(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	open := slices.DeleteFunc(slices.Clone(apps), func(a App) bool {
		key := strings.ToLower(a.Bundle)
		was := seen[key]
		seen[key] = true
		return was || Closed(a.Bundle)
	})
	slices.SortFunc(open, func(x, y App) int { return strings.Compare(fold(x.Name), fold(y.Name)) })
	return open, nil
}

func (s *Service) installed(ctx context.Context) ([]App, error) {
	s.mu.Lock()
	apps, at := s.apps, s.appsAt
	s.mu.Unlock()
	if apps != nil && time.Since(at) < time.Minute {
		return apps, nil
	}
	apps, err := s.conf.Apps.Installed(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.apps, s.appsAt = apps, time.Now()
	s.mu.Unlock()
	return apps, nil
}

// AmbiguousError: the name means several apps.
type AmbiguousError struct{ Names []string }

func (e *AmbiguousError) Error() string {
	return "bu ad birden çok uygulamaya uyuyor: " + strings.Join(e.Names, ", ")
}

// Find is the app name means, if a bot may be given it at all. It says nothing
// of a closed app but that it is closed.
func (s *Service) Find(ctx context.Context, name string) (App, error) {
	apps, err := s.installed(ctx)
	if err != nil {
		return App{}, err
	}
	found := match(apps, name)
	if len(found) == 0 {
		return App{}, ErrNoApp
	}
	open := slices.DeleteFunc(slices.Clone(found), func(a App) bool { return Closed(a.Bundle) })
	switch {
	case len(open) == 0:
		return App{}, ErrClosedApp
	case len(open) > 1:
		e := &AmbiguousError{}
		for _, a := range open {
			e.Names = append(e.Names, a.Name+" ("+a.Bundle+")")
		}
		return App{}, e
	}
	return open[0], nil
}

// Access is nil when the chat's bot may use app for want, ErrNeedsAsk when the
// person has to be asked, or why it may not.
func (s *Service) Access(id string, app App, want Level) error {
	r, err := s.rules.get()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.chat(id)
	switch level := r.level(app.Bundle); {
	case c.agent == "" || !slices.Contains(r.Agents, c.agent):
		return ErrBotOff
	case c.human, c.over != "" && s.chats[c.over] != nil && s.chats[c.over].human:
		return ErrHuman
	case Closed(app.Bundle):
		return ErrClosedApp
	case level == Blocked:
		return ErrBlockedApp
	case level.covers(want), c.grants[strings.ToLower(app.Bundle)].covers(want):
		return nil
	}
	return ErrNeedsAsk
}

// Grant keeps the person's yes for this chat.
func (s *Service) Grant(id string, app App, level Level) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chat(id).grants[strings.ToLower(app.Bundle)] = level
}

// Usable are the apps the chat's bot may use without asking.
func (s *Service) Usable(ctx context.Context, id string) (map[App]Level, error) {
	if s.Live(id).Control {
		return nil, ErrHuman
	}
	apps, err := s.Installed(ctx)
	if err != nil {
		return nil, err
	}
	out := map[App]Level{}
	for _, a := range apps {
		if s.Access(id, a, Control) == nil {
			out[a] = Control
		} else if s.Access(id, a, View) == nil {
			out[a] = View
		}
	}
	return out, nil
}

// take waits until the computer is this chat's, then holds it for one step.
func (s *Service) take(ctx context.Context, id string) (func(), error) {
	end := time.Now().Add(queueWait)
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil, ErrNoAnswer
		}
		mine := s.holder == "" || s.holder == s.family(id) || time.Now().After(s.until)
		if mine {
			s.holder, s.until = s.family(id), time.Now().Add(queueWait+holdFor)
		}
		s.mu.Unlock()
		if mine {
			select {
			case s.step <- struct{}{}:
				s.mu.Lock()
				s.chat(id).busy = true
				s.mu.Unlock()
				return func() {
					s.lastUsed = time.Now()
					s.mu.Lock()
					c := s.chat(id)
					c.busy, c.used = false, time.Now()
					if s.holder == s.family(id) {
						s.until = time.Now().Add(holdFor)
					}
					s.mu.Unlock()
					<-s.step
				}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Until(end)):
				return nil, ErrBusy
			}
		}
		if time.Now().After(end) {
			return nil, ErrBusy
		}
		if err := wait(ctx, 200*time.Millisecond); err != nil {
			return nil, err
		}
	}
}

// call runs under step: one question to a driver that may touch app.
func (s *Service) call(ctx context.Context, id string, app App, want Level, tool string, args map[string]any) (Reply, error) {
	// Asked again before every call: the person may have taken it back.
	if err := s.Access(id, app, want); err != nil {
		return Reply{}, err
	}
	for try := 0; ; try++ {
		d, err := s.ready(ctx, app)
		if err != nil {
			return Reply{}, err
		}
		// Starting the driver takes a while: stopped meanwhile, it does nothing.
		if err := s.Access(id, app, want); err != nil {
			return Reply{}, err
		}
		one, cancel := s.within(ctx)
		r, err := d.Call(one, tool, args)
		cancel()
		// A driver that died, or whose manifest ran out, is started once more,
		// for a question only: a step may have been done.
		asks := tool == "list_windows" || tool == "get_window_state"
		if again := err != nil || strings.HasPrefix(r.Refused, "bounded_") || strings.HasPrefix(r.Refused, "authorization_") || r.Refused == "session_ended"; again {
			if err := ctx.Err(); err != nil {
				if !asks {
					err = &UnsureError{err}
				}
				return Reply{}, err
			}
			s.end()
			if asks && try == 0 && s.life.Err() == nil {
				continue
			}
			if err == nil {
				err = ErrNoAnswer
			}
			if !asks { // only what reached the driver may have been done
				err = &UnsureError{err}
			}
			return Reply{}, err
		}
		return r, nil
	}
}

// within bounds one question, and ends it when the service closes.
func (s *Service) within(ctx context.Context) (context.Context, context.CancelFunc) {
	one, cancel := context.WithTimeout(ctx, callWait)
	free := context.AfterFunc(s.life, cancel)
	return one, func() { free(); cancel() }
}

func (s *Service) ready(ctx context.Context, app App) (Driver, error) {
	s.mu.Lock()
	dropped := s.dropped
	s.dropped = false
	s.mu.Unlock()
	if dropped {
		s.end()
	}
	if s.driver != nil && slices.Contains(s.bundles, app.Bundle) {
		return s.driver, nil
	}
	s.end()
	r, err := s.rules.get()
	if err != nil {
		return nil, err
	}
	want := map[string]bool{app.Bundle: true}
	for _, a := range r.Apps {
		if a.Level != Blocked && !Closed(a.Bundle) {
			want[a.Bundle] = true
		}
	}
	s.bundles = slices.Sorted(maps.Keys(want))
	start, cancel := s.within(ctx)
	defer cancel()
	d, err := s.conf.Start(start, s.conf.Dir, s.bundles)
	if err != nil {
		return nil, err
	}
	s.driver = d
	return d, nil
}

// Open starts the app, or gives it a window, behind what the person has open.
func (s *Service) Open(ctx context.Context, id string, app App) (Sight, error) {
	if err := s.Access(id, app, View); err != nil { // before it keeps others waiting
		return Sight{}, err
	}
	release, err := s.take(ctx, id)
	if err != nil {
		return Sight{}, err
	}
	defer release()
	if err := s.Access(id, app, View); err != nil {
		return Sight{}, err
	}
	s.note(id, app, "open", "")
	if err := s.conf.Apps.Open(ctx, app); err != nil {
		return Sight{}, fmt.Errorf("computer: open: %w", err)
	}
	for end := time.Now().Add(openWait); ; {
		v, now, err := s.look(ctx, id, app, 0, false)
		if err == nil {
			s.keep(id, now)
			s.did(id)
		}
		if !(errors.Is(err, ErrNotRunning) || errors.Is(err, ErrNoWindow)) || time.Now().After(end) {
			return v, err
		}
		if err := wait(ctx, settle); err != nil {
			return Sight{}, err
		}
	}
}

// Look reads one window of app: window by its number, 0 for the front one.
func (s *Service) Look(ctx context.Context, id string, app App, window int, picture bool) (Sight, error) {
	if err := s.Access(id, app, View); err != nil {
		return Sight{}, err
	}
	release, err := s.take(ctx, id)
	if err != nil {
		return Sight{}, err
	}
	defer release()
	if err := s.Access(id, app, View); err != nil {
		return Sight{}, err
	}
	doing := "read"
	if picture {
		doing = "picture"
	}
	s.note(id, app, doing, "")
	v, now, err := s.look(ctx, id, app, window, picture)
	if err == nil {
		s.did(id)
	}
	if err == nil && !picture { // the numbers are in the text only
		s.keep(id, now)
	} else if err == nil {
		s.mu.Lock()
		s.chat(id).shot = now
		s.mu.Unlock()
	}
	return v, err
}

// keep makes now the window whose numbers the bot has in front of it.
func (s *Service) keep(id string, now *seen) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.chat(id)
	c.seen = now
	// A place is one in the window the bot is at.
	if c.shot != nil && (now == nil || c.shot.pid != now.pid || c.shot.window.ID != now.window.ID) {
		c.shot = nil
	}
}

// look runs under step.
func (s *Service) look(ctx context.Context, id string, app App, window int, picture bool) (Sight, *seen, error) {
	if err := s.Access(id, app, View); err != nil {
		return Sight{}, nil, err
	}
	pid, err := s.conf.Apps.PID(ctx, app.Bundle)
	if err != nil {
		return Sight{}, nil, err
	}
	if pid == 0 {
		return Sight{}, nil, ErrNotRunning
	}
	r, err := s.call(ctx, id, app, View, "list_windows", map[string]any{"pid": pid})
	if err != nil {
		return Sight{}, nil, err
	}
	if r.Refused != "" {
		return Sight{}, nil, driverSaid(r)
	}
	all, err := windowsOf(r, pid)
	if err != nil {
		return Sight{}, nil, err
	}
	v := Sight{App: app}
	if window == 0 {
		var ok bool
		if v.Window, ok = front(all); !ok {
			return Sight{}, nil, ErrNoWindow
		}
	} else if i := slices.IndexFunc(all, func(w Window) bool { return w.ID == window }); i >= 0 {
		v.Window = all[i]
	} else {
		return Sight{}, nil, ErrWindowGone
	}
	for _, w := range all {
		if w.ID != v.Window.ID && w.Title != "" {
			v.Windows = append(v.Windows, w)
		}
	}
	in, err := s.read(ctx, id, app, pid, v.Window.ID, picture)
	if err != nil {
		return Sight{}, nil, err
	}
	// Taken back while it was being read: it is not told.
	if err := s.Access(id, app, View); err != nil {
		return Sight{}, nil, err
	}
	v.Text, v.Menus = in.text, in.menus
	s.mu.Lock()
	s.chat(id).title = v.Window.Title
	s.mu.Unlock()
	if picture {
		if len(in.picture) == 0 {
			return Sight{}, nil, ErrNoPicture
		}
		if in.shrunk() {
			return Sight{}, nil, ErrShrunk
		}
		v.Image, v.Mime, v.W, v.H = in.picture, in.mime, int(in.w), int(in.h)
	}
	return v, &seen{app: app, pid: pid, window: v.Window, elements: in.elements, picture: in.picture, w: in.w, h: in.h}, nil
}

// read asks for the inside of one window; runs under step.
func (s *Service) read(ctx context.Context, id string, app App, pid, window int, picture bool) (view, error) {
	no := func(err error) (view, error) { return view{}, err }
	args := map[string]any{"pid": pid, "window_id": window, "include_screenshot": picture, "tree_format": "both", "max_elements": 2000, "timeout_ms": 5000}
	if picture {
		args["max_image_dimension"] = longEdge
	}
	for try := 0; ; try++ {
		r, err := s.call(ctx, id, app, View, "get_window_state", args)
		switch {
		case err != nil:
			return no(err)
		case r.Refused == "window_id_not_found", r.Refused == "window_owner_pid_mismatch":
			return no(ErrWindowGone)
		case r.Refused != "":
			return no(driverSaid(r))
		}
		v, err := readState(r.Data, pid, window)
		if errors.Is(err, ErrNotReady) {
			if try == 5 {
				return no(err)
			}
			if err := wait(ctx, settle); err != nil { // a window that just opened
				return no(err)
			}
			continue
		}
		if err != nil {
			return no(err)
		}
		v.picture, v.mime = r.Image, r.Mime
		return v, nil
	}
}

func driverSaid(r Reply) error {
	return fmt.Errorf("sürücü bu adımı yapmadı (%s); pencereyi yeniden oku", r.Refused)
}

// Plan looks at the window again and says what a would do there.
func (s *Service) Plan(ctx context.Context, id string, a Act) (Step, error) {
	if err := CheckAct(a); err != nil {
		return Step{}, err
	}
	was := s.lastSeen(id, a.Kind)
	if was == nil {
		return Step{}, unread(a.Kind)
	}
	if err := s.Access(id, was.app, Control); err != nil {
		return Step{App: was.app, Window: was.window.Title}, err
	}
	release, err := s.take(ctx, id)
	if err != nil {
		return Step{}, err
	}
	defer release()
	s.note(id, was.app, "read", "")
	step, err := s.plan(ctx, id, a, was)
	if err == nil {
		s.did(id)
	}
	return step, err
}

// lastSeen is the reading an act of kind is about.
func (s *Service) lastSeen(id, kind string) *seen {
	s.mu.Lock()
	defer s.mu.Unlock()
	if kind == Point {
		return s.chat(id).shot
	}
	return s.chat(id).seen
}

func unread(kind string) error {
	if kind == Point {
		return ErrNothingShot
	}
	return ErrNothingRead
}

// plan runs under step. The numbers are the ones the bot read (was); the
// window as it is now must still have the same thing there.
func (s *Service) plan(ctx context.Context, id string, a Act, was *seen) (Step, error) {
	v, err := s.read(ctx, id, was.app, was.pid, was.window.ID, a.Kind == Point)
	if err != nil {
		return Step{}, err
	}
	var step Step
	switch a.Kind {
	case Point:
		step, err = v.aim(was, a)
	case Menu:
		step, err = v.choose(a.Path)
	default:
		step, err = judge(a, func(n int) (element, error) {
			e, ok := was.elements[n]
			if !ok {
				return e, ErrNoElement
			}
			f, ok := v.elements[n]
			if !ok || !f.same(e) {
				return e, ErrStale
			}
			return f, nil
		})
	}
	step.App, step.Window, step.at, step.of = was.app, was.window.Title, time.Now(), was
	return step, err
}

// Do does the act the person (or judge) let through, if the window is still
// what step was about.
func (s *Service) Do(ctx context.Context, id string, a Act, step Step) (Sight, error) {
	release, err := s.take(ctx, id)
	if err != nil {
		return Sight{}, err
	}
	defer release()
	was := s.lastSeen(id, a.Kind)
	if was == nil {
		return Sight{}, unread(a.Kind)
	}
	if was != step.of { // another window was read since
		return Sight{}, ErrStale
	}
	name := a.Key
	if a.Kind == Press || a.Kind == Point || a.Kind == Menu {
		name = step.Name
	}
	s.note(id, was.app, a.Kind, name)
	waited, err := s.yield(ctx, id, was.app)
	if err != nil {
		return Sight{}, err
	}
	now := step
	if waited || step.Ask || time.Since(step.at) > time.Second { // time went by: look again
		if now, err = s.plan(ctx, id, a, was); err != nil {
			return Sight{}, err
		}
	}
	if now.Ask != step.Ask || now.Why != step.Why || now.Name != step.Name || len(now.was) != len(step.was) {
		return Sight{}, ErrStale
	}
	for i := range now.was {
		if !now.was[i].same(step.was[i]) || (a.Kind == Fill && step.Ask && now.was[i].Value != step.was[i].Value) {
			return Sight{}, ErrStale
		}
	}
	pid, win := was.pid, was.window.ID
	args := func(more map[string]any) map[string]any {
		more["pid"] = pid
		return more
	}
	aim := func(n int, more map[string]any) map[string]any {
		if n >= 0 {
			more["element_token"] = now.was[0].Token
		} else {
			more["window_id"] = win
		}
		return args(more)
	}
	send := func(tool string, with map[string]any) error {
		r, err := s.call(ctx, id, was.app, Control, tool, with)
		switch {
		case err != nil:
			return err
		case r.Refused == "stale_element_token":
			return ErrStale
		case r.Refused != "":
			return driverSaid(r)
		}
		return nil
	}
	switch a.Kind {
	case Press:
		err = send("click", aim(a.Element, map[string]any{}))
	case Point: // the driver takes a place only in the picture it just made
		err = send("click", args(map[string]any{"window_id": win, "x": a.X, "y": a.Y, "capture_id": now.capture}))
	case Menu:
		err = send("invoke_menu", args(map[string]any{"window_id": win, "path": a.Path}))
	case Fill:
		for i, f := range a.Fields {
			if err = send("set_value", args(map[string]any{"element_token": now.was[i].Token, "value": f.Text})); err != nil {
				if i > 0 {
					err = fmt.Errorf("ilk %d alan yazıldı, kalanı yazılmadı: %w", i, err)
				}
				break
			}
		}
	case Key:
		err = send("press_key", aim(a.Element, map[string]any{"key": Keys[a.Key]}))
	case Scroll:
		dir := "up"
		if a.Down {
			dir = "down"
		}
		err = send("scroll", aim(a.Element, map[string]any{"direction": dir, "by": "page", "amount": a.Screens}))
	}
	if err != nil {
		return Sight{}, err
	}
	s.did(id)
	if err := wait(ctx, settle); err != nil {
		return Sight{}, &UnsureError{err}
	}
	// The step may have closed the window or put another in front of it.
	v, after, err := s.look(ctx, id, was.app, 0, false)
	if errors.Is(err, ErrNoWindow) || errors.Is(err, ErrNotRunning) {
		s.keep(id, nil)
		return Sight{App: was.app}, nil
	}
	if err != nil {
		return Sight{}, &UnsureError{err}
	}
	s.keep(id, after)
	return v, nil
}
