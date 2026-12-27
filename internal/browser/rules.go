package browser

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// What the person closed (H9.1d-2): sites no page of a bot may reach, and bots
// that get no browser. One file in the managed directory, which no tool and no
// command of a bot reaches. One that cannot be read closes everything.

const (
	rulesFile    = "rules.json"
	maxBlocked   = 500
	maxOffAgents = 500
)

var (
	ErrOffLimits = errors.New("kullanıcı bu siteyi bota kapattı (Ayarlar > Güvenlik); başka yoldan deneme, gerekiyorsa kullanıcıya söyle")
	ErrBotOff    = errors.New("kullanıcı bu bota tarayıcıyı kapattı (Ayarlar > Güvenlik)")
	ErrRules     = errors.New("tarayıcı kuralları okunamadı; tarayıcı bu yüzden kapalı")
	ErrBadSite   = errors.New("geçerli bir site yaz, örneğin ornek.com")
	ErrRulesFull = errors.New("liste dolu")
)

// Rules are the sites (each with everything below it) and the bots closed.
type Rules struct {
	Blocked []string `json:"blocked"`
	Off     []string `json:"off_agents"`
}

type ruleStore struct {
	dir string

	mu     sync.Mutex
	loaded bool
	file   os.FileInfo
	rules  Rules
}

func (r *ruleStore) path() string { return filepath.Join(r.dir, rulesFile) }

// load runs under r.mu; it reads the file again when it changed.
func (r *ruleStore) load() error {
	now, err := os.Stat(r.path())
	if errors.Is(err, os.ErrNotExist) {
		r.rules, r.file, r.loaded = Rules{}, nil, true
		return nil
	}
	if err != nil {
		return ErrRules
	}
	if r.loaded && sameFile(r.file, now) {
		return nil
	}
	r.loaded = false
	raw, err := os.ReadFile(r.path())
	var rules Rules
	if err != nil || json.Unmarshal(raw, &rules) != nil || rules.Blocked == nil || rules.Off == nil { // both are always written
		return ErrRules
	}
	r.rules, r.file, r.loaded = rules, now, true
	return nil
}

func (r *ruleStore) get() (Rules, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.load(); err != nil {
		return Rules{}, err
	}
	return Rules{Blocked: slices.Clone(r.rules.Blocked), Off: slices.Clone(r.rules.Off)}, nil
}

func (r *ruleStore) change(fn func(*Rules) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.load(); err != nil {
		return err
	}
	next := Rules{Blocked: append([]string{}, r.rules.Blocked...), Off: append([]string{}, r.rules.Off...)}
	if err := fn(&next); err != nil {
		return err
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := writeWhole(r.path(), raw); err != nil {
		return err
	}
	r.loaded = false // read back
	return r.load()
}

// blocks is why host may not be reached: ErrOffLimits, ErrRules or nil.
func (r *ruleStore) blocks(host string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.load(); err != nil {
		return err
	}
	if len(r.rules.Blocked) == 0 {
		return nil
	}
	if ascii, err := idna.Lookup.ToASCII(hostKey(host)); err == nil {
		host = ascii
	}
	host = hostKey(host)
	for _, b := range r.rules.Blocked {
		if host == b || strings.HasSuffix(host, "."+b) {
			return ErrOffLimits
		}
	}
	return nil
}

func (r *ruleStore) blocksURL(address string) error {
	u, err := url.Parse(address)
	if err != nil {
		return ErrBadURL
	}
	return r.blocks(u.Hostname())
}

// siteRule is what the person typed (a host or an address) as a rule.
func siteRule(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || len(raw) > maxURL {
		return "", ErrBadSite
	}
	host := hostKey(u.Hostname())
	if net.ParseIP(host) != nil {
		return host, nil
	}
	host, err = idna.Lookup.ToASCII(host)
	host = strings.TrimPrefix(host, "www.")
	if err != nil || !strings.Contains(host, ".") || strings.HasPrefix(host, ".") {
		return "", ErrBadSite
	}
	if suffix, icann := publicsuffix.PublicSuffix(host); icann && suffix == host { // all of com.tr
		return "", ErrBadSite
	}
	return host, nil
}

// SiteBlocked is why the person's rules keep a bot from host; nil when they do
// not. For the tools that read pages without the browser.
func (s *Service) SiteBlocked(host string) error { return s.rules.blocks(host) }

// AgentAllowed reports whether agent gets the browser.
func (s *Service) AgentAllowed(agent string) bool {
	r, err := s.rules.get()
	return err == nil && !slices.Contains(r.Off, agent)
}

// Rules are the person's, the sites as people write them.
func (s *Service) Rules() (Rules, error) {
	r, err := s.rules.get()
	if err != nil {
		return Rules{}, err
	}
	for i, b := range r.Blocked {
		if name, err := idna.Display.ToUnicode(b); err == nil {
			r.Blocked[i] = name
		}
	}
	if r.Blocked == nil {
		r.Blocked = []string{}
	}
	if r.Off == nil {
		r.Off = []string{}
	}
	return r, nil
}

// BlockSite closes or opens a site. Closed, its connections are cut and the
// pages on it go.
func (s *Service) BlockSite(raw string, blocked bool) error {
	site, err := siteRule(raw)
	if err != nil {
		return err
	}
	err = s.rules.change(func(r *Rules) error {
		r.Blocked = slices.DeleteFunc(r.Blocked, func(b string) bool { return b == site })
		if blocked {
			if len(r.Blocked) >= maxBlocked {
				return ErrRulesFull
			}
			r.Blocked = append(r.Blocked, site)
			slices.Sort(r.Blocked)
		}
		return nil
	})
	if err == nil && blocked {
		s.leaveBlocked()
	}
	return err
}

// AllowAgent gives agent the browser or takes it; taken, its pages go.
func (s *Service) AllowAgent(agent string, allowed bool) error {
	err := s.rules.change(func(r *Rules) error {
		r.Off = slices.DeleteFunc(r.Off, func(a string) bool { return a == agent })
		if !allowed {
			if len(r.Off) >= maxOffAgents {
				return ErrRulesFull
			}
			r.Off = append(r.Off, agent)
		}
		return nil
	})
	if err != nil || allowed {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for chat, p := range s.pages {
		if c := s.chats[chat]; c != nil && c.agent == agent {
			s.drop(chat, p)
		}
	}
	return nil
}

// leaveBlocked cuts the connections to closed sites and closes the pages that
// are on one; when the browser does not say where they are, all of them.
func (s *Service) leaveBlocked() {
	s.mu.Lock()
	procs := slices.Collect(maps.Keys(s.procs))
	s.mu.Unlock()
	var all sync.WaitGroup
	for _, br := range procs {
		all.Go(func() { s.leaveBlockedIn(br) })
	}
	all.Wait()
}

func (s *Service) leaveBlockedIn(br *browserProc) {
	br.proxy.cut()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var all struct {
		Targets []struct {
			ID  string `json:"targetId"`
			URL string `json:"url"`
		} `json:"targetInfos"`
	}
	err := br.c.call(ctx, "", "Target.getTargets", nil, &all)
	on := map[string]bool{}
	for _, t := range all.Targets {
		on[t.ID] = s.rules.blocksURL(t.URL) != nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for chat, p := range s.pages {
		if p.br == br && p.targetID != "" && (err != nil || on[p.targetID]) {
			s.drop(chat, p)
		}
	}
}
