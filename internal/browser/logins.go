package browser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

// Using remembered logins (H9.1d). A chat's page starts with none. When its bot
// opens a site whose login it may use, that login - and no other - is put into
// the page's own browser context, after the person was asked if they want that.
// What the site changes in it afterwards is written back.

const (
	keepEvery   = 5 * time.Second
	declinedFor = 10 * time.Minute
	maxChats    = 4096 // whose bot and answers are known
)

// usedLogin is a login put into a page.
type usedLogin struct {
	id   string
	seen map[string]string // what the page last held of it, as digests
}

// chatLogins is what is known of one chat, its page open or not.
type chatLogins struct {
	agent    string
	approved map[string]bool      // sites the person let agent into, in this chat
	declined map[string]time.Time // and those they did not
}

// Offer says what opening an address means for the remembered logins.
type Offer struct {
	Site string // whose login may be used and is not yet; "" none
	Ask  bool   // the person is asked first
	In   bool   // the site's login is in the page already
}

// Bind says which bot chat's next steps are of. A page holding a login that bot
// may not use is closed.
func (s *Service) Bind(chat, agent string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.chats[chat]
	if c == nil {
		if len(s.chats) >= maxChats {
			for k := range s.chats {
				if s.pages[k] == nil {
					delete(s.chats, k)
				}
			}
		}
		c = &chatLogins{}
		s.chats[chat] = c
	}
	if c.agent == agent {
		return
	}
	*c = chatLogins{agent: agent, approved: map[string]bool{}, declined: map[string]time.Time{}}
	if p := s.pages[chat]; p != nil && len(p.signed()) > 0 {
		s.drop(chat, p)
	}
}

// drop closes chat's page, under s.mu.
func (s *Service) drop(chat string, p *page) {
	if s.pages[chat] == p {
		delete(s.pages, chat)
	}
	go s.dispose(p)
}

// signed are the sites whose login is in the page.
func (p *page) signed() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.logins))
	for site := range p.logins {
		out = append(out, site)
	}
	return out
}

func siteOfURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return siteOf(u.Hostname())
}

// Offer looks up what opening address in chat means.
func (s *Service) Offer(chat, address string) Offer {
	site := siteOfURL(address)
	if s.logins == nil || site == "" || s.rules.blocksURL(address) != nil {
		return Offer{}
	}
	s.mu.Lock()
	p, c := s.pages[chat], s.chats[chat]
	var agent string
	var approved, declined bool
	if c != nil {
		agent, approved = c.agent, c.approved[site]
		declined = time.Since(c.declined[site]) < declinedFor
	}
	s.mu.Unlock()
	if p != nil && slices.Contains(p.signed(), site) {
		return Offer{In: true}
	}
	login, _, ok := s.logins.get(site)
	if !ok || agent == "" || !slices.Contains(login.Agents, agent) || (login.Ask && declined && !approved) {
		return Offer{}
	}
	return Offer{Site: site, Ask: login.Ask && !approved}
}

// Decline: the person does not want site's login used in chat now.
func (s *Service) Decline(chat, site string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.chats[chat]; c != nil {
		c.declined[site] = time.Now()
	}
}

// SignIn puts site's login into chat's page, for a bot that may use it; asked
// says the person was asked and agreed.
func (s *Service) SignIn(ctx context.Context, chat, site string, asked bool) error {
	p, release, err := s.acquire(ctx, chat, true)
	if err != nil {
		return err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	return s.signIn(ctx, chat, p, site, asked)
}

func (s *Service) signIn(ctx context.Context, chat string, p *page, site string, asked bool) error {
	if s.logins == nil {
		return ErrNoLogin
	}
	if slices.Contains(p.signed(), site) {
		return nil
	}
	// Known as signed in from before the login is looked at: a bot that
	// changes, a permission taken back or a login forgotten from here on closes
	// the page; one before it is seen by take.
	mark := func(u *usedLogin) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.logins == nil {
			p.logins = map[string]*usedLogin{}
		}
		if u == nil {
			delete(p.logins, site)
		} else {
			p.logins[site] = u
		}
	}
	s.mu.Lock()
	c := s.chats[chat]
	if c == nil || c.agent == "" || s.pages[chat] != p {
		s.mu.Unlock()
		return ErrNoLogin
	}
	agent, approved := c.agent, c.approved[site]
	mark(&usedLogin{})
	s.mu.Unlock()
	id, items, err := s.logins.take(site, agent, asked || approved)
	if err != nil {
		mark(nil)
		return err
	}
	mark(&usedLogin{id: id, seen: digests(items)})
	if err := p.give(ctx, items); err != nil {
		s.forget(chat, p) // half a login
		return err
	}
	s.mu.Lock()
	// Not when the page was closed meanwhile: what was agreed to may have changed.
	if c := s.chats[chat]; c != nil && c.agent == agent && s.pages[chat] == p && (asked || approved) {
		c.approved[site] = true
	}
	s.mu.Unlock()
	return nil
}

// cookie is a cookie as the browser tells it, with what is given back to it.
type cookie struct {
	Name         string          `json:"name"`
	Value        string          `json:"value"`
	Domain       string          `json:"domain"`
	Path         string          `json:"path"`
	Expires      float64         `json:"expires"`
	HTTPOnly     bool            `json:"httpOnly"`
	Secure       bool            `json:"secure"`
	Session      bool            `json:"session"`
	SameSite     string          `json:"sameSite,omitempty"`
	Priority     string          `json:"priority,omitempty"`
	SourceScheme string          `json:"sourceScheme,omitempty"`
	SourcePort   int             `json:"sourcePort,omitempty"`
	PartitionKey json.RawMessage `json:"partitionKey,omitempty"`
}

func itemKey(kind string, parts ...string) string {
	b, _ := json.Marshal(append([]string{kind}, parts...))
	return string(b)
}

func digests(items map[string]json.RawMessage) map[string]string {
	out := make(map[string]string, len(items))
	for k, v := range items {
		sum := sha256.Sum256(v)
		out[k] = hex.EncodeToString(sum[:8])
	}
	return out
}

// storageScript puts the entries of the page's origin back, once a tab: a
// marker in the tab's own storage says it was done.
const storageScript = `(()=>{const all=%DATA%;try{const v=all[location.origin];if(!v||sessionStorage.getItem('amadeus'))return;
sessionStorage.setItem('amadeus','1');for(const k in v)localStorage.setItem(k,v[k])}catch{}})()`

// give puts a login's items into the page's context.
func (p *page) give(ctx context.Context, items map[string]json.RawMessage) error {
	var cookies []map[string]any
	stored := map[string]map[string]string{}
	for k, raw := range items {
		var key []string
		if json.Unmarshal([]byte(k), &key) != nil || len(key) < 3 {
			continue
		}
		switch key[0] {
		case "c":
			var c cookie
			if json.Unmarshal(raw, &c) != nil {
				continue
			}
			cookies = append(cookies, c.param())
		case "s":
			var v string
			if json.Unmarshal(raw, &v) != nil {
				continue
			}
			if stored[key[1]] == nil {
				stored[key[1]] = map[string]string{}
			}
			stored[key[1]][key[2]] = v
		}
	}
	if len(cookies) > 0 {
		if err := p.br.c.call(ctx, "", "Storage.setCookies", map[string]any{"cookies": cookies, "browserContextId": p.contextID}, nil); err != nil {
			return err
		}
	}
	if len(stored) > 0 {
		data, err := json.Marshal(stored) // escapes < and the line separators
		if err != nil {
			return err
		}
		// In a world of ours: the page cannot see the script or what it carries.
		return p.br.c.call(ctx, p.session, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
			"source": strings.Replace(storageScript, "%DATA%", string(data), 1), "worldName": "amadeus"}, nil)
	}
	return nil
}

// param is c as the browser takes it. A cookie of one host only is told by an
// address: with a domain it would go to the hosts below it too.
func (c cookie) param() map[string]any {
	out := map[string]any{"name": c.Name, "value": c.Value, "path": c.Path, "secure": c.Secure, "httpOnly": c.HTTPOnly}
	if strings.HasPrefix(c.Domain, ".") {
		out["domain"] = c.Domain
	} else {
		scheme := "http"
		if c.Secure || c.SourceScheme == "Secure" {
			scheme = "https"
		}
		host := c.Domain
		if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
			host = "[" + host + "]"
		}
		out["url"] = scheme + "://" + host + "/"
	}
	if !c.Session && c.Expires > 0 {
		out["expires"] = c.Expires
	}
	if c.SameSite != "" {
		out["sameSite"] = c.SameSite
	}
	if c.Priority != "" {
		out["priority"] = c.Priority
	}
	if c.SourceScheme != "" && c.SourceScheme != "Unset" {
		out["sourceScheme"] = c.SourceScheme
	}
	if len(c.PartitionKey) > 0 {
		out["partitionKey"] = c.PartitionKey
	}
	return out
}

const readStorage = `(()=>{const o={};let n=0,whole=true;try{for(let i=0;i<localStorage.length&&i<1000;i++){const k=localStorage.key(i),v=localStorage.getItem(k);
if(v===null||v.length>200000||n+k.length+v.length>2000000){whole=false;continue}n+=k.length+v.length;o[k]=v}if(localStorage.length>1000)whole=false}catch{whole=false}return {o:location.origin,h:location.hostname,v:o,whole}})()`

// held is what the page's context holds of site now. The storage is only that
// of the document the page shows; origin says whose, "" when it is no part of
// the site or too large to be read whole (then what is missing is not gone).
func (p *page) held(ctx context.Context, site string) (items map[string]json.RawMessage, origin string, err error) {
	var all struct {
		Cookies []cookie `json:"cookies"`
	}
	if err := p.br.c.call(ctx, "", "Storage.getCookies", map[string]any{"browserContextId": p.contextID}, &all); err != nil {
		return nil, "", err
	}
	items = map[string]json.RawMessage{}
	for _, c := range all.Cookies {
		if siteOf(strings.TrimPrefix(c.Domain, ".")) != site {
			continue
		}
		raw, err := json.Marshal(c)
		if err != nil {
			return nil, "", err
		}
		items[itemKey("c", c.Domain, c.Path, c.Name, string(c.PartitionKey))] = raw
	}
	var st struct {
		Origin string            `json:"o"`
		Host   string            `json:"h"`
		Values map[string]string `json:"v"`
		Whole  bool              `json:"whole"`
	}
	if err := p.eval(ctx, readStorage, &st); err != nil {
		return nil, "", err
	}
	if siteOf(st.Host) == site && strings.HasPrefix(st.Origin, "http") {
		for k, v := range st.Values {
			raw, _ := json.Marshal(v)
			items[itemKey("s", st.Origin, k)] = raw
		}
		if st.Whole {
			origin = st.Origin
		}
	}
	return items, origin, nil
}

// keep writes back what the page's sites changed in their logins.
func (s *Service) keep(ctx context.Context, p *page) {
	for _, site := range p.signed() {
		p.mu.Lock()
		u := p.logins[site]
		p.mu.Unlock()
		now, origin, err := p.held(ctx, site)
		if err != nil || u == nil {
			return
		}
		set, gone := changes(u.seen, now, origin)
		if len(set) == 0 && len(gone) == 0 {
			continue
		}
		if err := s.logins.merge(site, u.id, set, gone); err != nil {
			continue
		}
		for k, d := range digests(set) {
			u.seen[k] = d
		}
		for _, k := range gone {
			delete(u.seen, k)
		}
	}
}

// changes is what now has that seen had not, and what is gone from it. Storage
// of an origin the page is not on now is not known, so nothing of it is gone.
func changes(seen map[string]string, now map[string]json.RawMessage, origin string) (set map[string]json.RawMessage, gone []string) {
	set = map[string]json.RawMessage{}
	for k, d := range digests(now) {
		if seen[k] != d {
			set[k] = now[k]
		}
	}
	for k := range seen {
		if _, ok := now[k]; ok {
			continue
		}
		var key []string
		if json.Unmarshal([]byte(k), &key) == nil && len(key) > 1 && (key[0] == "c" || key[1] == origin) {
			gone = append(gone, k)
		}
	}
	return set, gone
}

// keepSoon is keep between steps, not at every one. The caller has the page.
func (s *Service) keepSoon(p *page) {
	if s.logins == nil || p.session == "" || len(p.signed()) == 0 || time.Since(p.kept) < keepEvery || s.dialogOpen(p) {
		return
	}
	if _, open := p.windowMark(); open { // half a sign-in
		return
	}
	p.kept = time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s.keep(ctx, p)
}

// dispose lets a page go that nobody uses any more, its logins written back.
func (s *Service) dispose(p *page) {
	if s.logins != nil && p.session != "" && len(p.signed()) > 0 && !s.dialogOpen(p) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		select {
		case p.lock <- struct{}{}: // a step may still be on it
			s.keep(ctx, p)
			<-p.lock
		case <-ctx.Done():
		}
		cancel()
	}
	s.end(p)
}

// Remember keeps the login of the site chat's page is on, for that chat's bot
// to use from now on. It is the person's button, never the bot's.
func (s *Service) Remember(ctx context.Context, chat string) (string, error) {
	if s.logins == nil {
		return "", ErrNoLogin
	}
	p, release, err := s.enter(ctx, chat, false, true)
	if err != nil {
		return "", err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, frameTimeout)
	defer cancel()
	mark, open := p.windowMark()
	if open {
		return "", ErrWindow
	}
	in, err := p.info(ctx, time.Now())
	if err != nil {
		return "", err
	}
	site := siteOfURL(in.URL)
	s.mu.Lock()
	c := s.chats[chat]
	agent := ""
	if c != nil {
		agent = c.agent
	}
	s.mu.Unlock()
	if site == "" || agent == "" {
		return "", ErrNoLogin
	}
	items, _, err := p.held(ctx, site)
	if err != nil {
		return "", err
	}
	if now, open := p.windowMark(); open || now != mark { // a sign-in began meanwhile
		return "", ErrWindow
	}
	if len(items) > maxLoginItems || sizeOf(items) > maxLoginBytes {
		return "", errors.New("bu sitenin verisi saklanamayacak kadar büyük")
	}
	id, err := s.logins.remember(site, agent, items)
	if err != nil {
		return "", err
	}
	p.mu.Lock()
	if p.logins == nil {
		p.logins = map[string]*usedLogin{}
	}
	p.logins[site] = &usedLogin{id: id, seen: digests(items)}
	p.mu.Unlock()
	s.mu.Lock()
	if c := s.chats[chat]; c != nil && c.agent == agent {
		c.approved[site] = true
	}
	s.mu.Unlock()
	return site, nil
}

// Logins are the remembered logins, without their contents.
func (s *Service) Logins() ([]Login, error) {
	if s.logins == nil {
		return []Login{}, nil
	}
	return s.logins.list()
}

// SetLogin changes whether site's login asks first, and lets agent use it or no
// longer; nil and "" leave that. Pages that hold it and would now have to ask,
// or are of a bot that may no longer, are closed.
func (s *Service) SetLogin(site string, ask *bool, agent string, allowed bool) error {
	if s.logins == nil {
		return ErrNoLogin
	}
	if err := s.logins.set(site, ask, agent, allowed); err != nil {
		return err
	}
	if ask != nil && *ask {
		s.closeSigned(site, func(string) bool { return true })
	}
	if agent != "" && !allowed {
		s.closeSigned(site, func(of string) bool { return of == agent })
	}
	return nil
}

// ForgetLogin removes site's login and closes the pages that have it. "" is
// all of them, also when the file does not open.
func (s *Service) ForgetLogin(site string) error {
	if s.logins == nil {
		return ErrNoLogin
	}
	var err error
	if site == "" {
		err = s.logins.forgetAll()
	} else {
		err = s.logins.forget(site)
	}
	if err != nil {
		return err
	}
	s.closeSigned(site, func(string) bool { return true })
	return nil
}

func (s *Service) closeSigned(site string, whose func(agent string) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for chat, p := range s.pages {
		signed := p.signed()
		agent := ""
		if c := s.chats[chat]; c != nil {
			agent = c.agent
		}
		if len(signed) > 0 && (site == "" || slices.Contains(signed, site)) && whose(agent) {
			s.drop(chat, p)
		}
	}
	for _, c := range s.chats {
		if whose(c.agent) {
			if site == "" {
				clear(c.approved)
			} else {
				delete(c.approved, site)
			}
		}
	}
}

func (l *loginStore) forgetAll() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.Remove(l.path()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	l.recs, l.loaded = map[string]*loginRecord{}, true
	return nil
}

// doing are the words of an address that may change something in an account by
// being opened.
var doing = map[string]bool{"logout": true, "signout": true, "logoff": true, "signoff": true, "delete": true, "remove": true, "destroy": true, "unsubscribe": true, "cancel": true, "confirm": true,
	"approve": true, "accept": true, "authorize": true, "revoke": true, "transfer": true, "withdraw": true, "pay": true, "buy": true, "purchase": true, "checkout": true, "disable": true, "deactivate": true, "vote": true,
	"cikis": true, "çıkış": true, "sil": true, "iptal": true, "onayla": true, "onay": true, "kabul": true, "kaldir": true, "kaldır": true, "satinal": true, "gonder": true, "gönder": true, "send": true}

// Doing reports whether opening address looks like doing something there, not
// like reading: said of the sites the page is signed in to.
func Doing(address string) bool {
	u, err := url.Parse(address)
	if err != nil {
		return true
	}
	words := func(s string) bool {
		s = strings.NewReplacer("log-out", "logout", "log_out", "logout", "sign-out", "signout", "sign_out", "signout", "satin-al", "satinal").Replace(strings.ToLower(s))
		for _, w := range strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune("/.-_=&?+;:, ", r) }) {
			if doing[w] {
				return true
			}
		}
		return false
	}
	if words(u.Path) {
		return true
	}
	for k, vs := range u.Query() {
		// The words of a search are no deed.
		if doing[strings.ToLower(k)] {
			return true
		}
		switch strings.ToLower(k) {
		case "action", "act", "do", "op", "cmd", "command", "method", "_method", "mode", "task", "event", "islem":
			if slices.ContainsFunc(vs, words) {
				return true
			}
		}
	}
	return false
}
