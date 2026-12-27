package computer

import (
	"context"
	"errors"
	"strings"
	"time"
)

// The person's side of a chat's computer use (H9.1h): what the bot is doing in
// an app, stopping it there, and giving the app back. The app itself is on the
// person's own screen, so there is no picture of it here.

var (
	ErrHuman      = errors.New("kullanıcı seni durdurdu ve uygulamayı kendisi aldı; yeniden deneme: bunu söyleyip turu bitir, kullanıcı geri verdiğini yazınca action=read ile pencereyi yeniden oku")
	ErrPersonBusy = errors.New("kullanıcı şu an bu uygulamayı kendisi kullanıyor, bu adım atılmadı; bunu söyle ya da biraz sonra action=read ile yeniden başla")
	ErrNothingYet = errors.New("bu sohbette kullanılan bir uygulama yok")
	ErrHeld       = errors.New("uygulama sende; önce bota geri ver")
)

const (
	quietFor   = 3 * time.Second  // the person's hands are off this long before the bot goes on
	personWait = 30 * time.Second // and it waits this long for that
	liveFor    = 10 * time.Minute // what was done is told this long after
)

// Live is what a chat's bot is doing on the computer.
type Live struct {
	Open    bool
	Control bool // the person stopped it: no step until they give it back
	Busy    bool
	Waiting bool // for the person, who is using the app
	App     string
	Window  string
	Doing   string // open, read, picture or an Act's kind
	Done    bool   // and it was done; meanwhile, and when it failed, false
	Name    string // press, point, menu: the element's own words; key: the key
}

// note runs without s.mu: the step the chat is at now.
func (s *Service) note(id string, app App, doing, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.chat(id)
	if c.app.Bundle != app.Bundle {
		c.title = ""
	}
	c.app, c.doing, c.name, c.done, c.used = app, doing, name, false, time.Now()
}

// did says the step noted last was done.
func (s *Service) did(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chat(id).done = true
}

func (s *Service) Live(id string) Live {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.chats[id]
	if c == nil || c.app.Bundle == "" || (!c.human && !c.busy && time.Since(c.used) > liveFor) {
		return Live{}
	}
	return Live{Open: true, Control: c.human, Busy: c.busy, Waiting: c.waiting, App: c.app.Name, Window: c.title, Doing: c.doing, Done: c.done, Name: c.name}
}

// Take stops the chat's bot and its sub-agents: nothing of it begins from here on, and what had
// begun has ended when Take returns without an error.
func (s *Service) Take(ctx context.Context, id string) error {
	s.mu.Lock()
	c := s.chats[id]
	if c == nil || c.app.Bundle == "" {
		s.mu.Unlock()
		return ErrNothingYet
	}
	c.human = true
	s.each(id, func(c *chat) { c.human = true })
	if s.holder == id {
		s.holder = "" // the others need not wait for the person
	}
	s.mu.Unlock()
	return s.quiet(ctx, id)
}

// Release gives the app back, to its sub-agents too. The bot has to read it again first: the person
// may have changed anything in it.
func (s *Service) Release(ctx context.Context, id string) error {
	if err := s.quiet(ctx, id); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.each(id, func(c *chat) {
		if c.human {
			c.human, c.seen, c.shot = false, nil, nil
			if c.app.Bundle != "" {
				c.used = time.Now()
			}
		}
	})
	return nil
}

// End takes back what the person allowed this chat, and forgets what it did.
func (s *Service) End(ctx context.Context, id string) error {
	forget := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		c := s.chats[id]
		if c == nil {
			return nil
		}
		if c.human {
			return ErrHeld
		}
		c.grants, c.seen, c.shot = map[string]Level{}, nil, nil
		if s.holder == id {
			s.holder = ""
		}
		if !c.busy {
			c.app, c.title, c.doing, c.name = App{}, "", "", ""
		}
		return nil
	}
	if err := forget(); err != nil {
		return err
	}
	if err := s.quiet(ctx, id); err != nil {
		return err
	}
	return forget()
}

// Show brings the app the bot used in front of the person, who asked for it.
func (s *Service) Show(ctx context.Context, id string) error {
	s.mu.Lock()
	var app App
	if c := s.chats[id]; c != nil {
		app = c.app
	}
	s.mu.Unlock()
	if app.Bundle == "" {
		return ErrNothingYet
	}
	pid, err := s.conf.Apps.PID(ctx, app.Bundle)
	if err != nil {
		return err
	}
	if pid == 0 {
		return ErrNotRunning
	}
	return s.conf.Apps.Show(ctx, app)
}

// quiet waits until no step of the chat or of its sub-agents runs.
func (s *Service) quiet(ctx context.Context, id string) error {
	for {
		s.mu.Lock()
		busy := false
		s.each(id, func(c *chat) { busy = busy || c.busy })
		s.mu.Unlock()
		if !busy {
			return nil
		}
		if err := wait(ctx, 50*time.Millisecond); err != nil {
			return err
		}
	}
}

// yield keeps the bot's hands off an app the person is using this moment: it
// is in front, and they moved or typed a moment ago. Runs under step; waited
// says the window may have become another.
func (s *Service) yield(ctx context.Context, id string, app App) (waited bool, err error) {
	defer s.waits(id, false)
	for end := time.Now().Add(s.patience); ; {
		if err := s.Access(id, app, Control); err != nil { // stopped meanwhile
			return waited, err
		}
		front, idle, err := s.conf.Apps.Person(ctx)
		if ctx.Err() != nil {
			return waited, ctx.Err()
		}
		// A courtesy, not a wall: what cannot be told holds nothing up.
		if err != nil || !strings.EqualFold(front, app.Bundle) || idle >= quietFor {
			return waited, nil
		}
		if time.Now().After(end) || s.life.Err() != nil {
			return waited, ErrPersonBusy
		}
		waited = true
		s.waits(id, true)
		if err := wait(ctx, settle); err != nil {
			return waited, err
		}
	}
}

func (s *Service) waits(id string, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chat(id).waiting = on
}
