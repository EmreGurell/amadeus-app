package browser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"
)

// Acting on a page (H9.1b): Plan says what a step would do, from the element
// as it is on the page now, and whether a person has to be asked; Do does
// exactly that step, or nothing when the page is no longer as it was planned.

// The kinds of Act.
const (
	ActClick    = "click"
	ActFill     = "fill"
	ActKey      = "key"
	ActUpload   = "upload"   // Service.Upload does it
	ActDownload = "download" // Service.Download does it
)

const (
	maxFill      = 30
	maxFillText  = 20_000
	actSettle    = 900 * time.Millisecond
	longestAsked = time.Hour // a page a card is open about is kept this long
)

var (
	ErrNoElement = errors.New("bu numarada öğe yok; numaralar son okumaya aittir, sayfayı action=read ile oku")
	ErrStale     = errors.New("sayfa bu arada değişti, bir şey yapılmadı; Browser action=read ile yeniden oku ve tekrar dene")
	ErrCovered   = errors.New("öğenin üstünde başka bir şey var (açılır pencere ya da çerez kutusu olabilir) ya da öğe görünmüyor; ekran görüntüsüne bak")
	ErrNeedsAsk  = errors.New("bu adım kullanıcıya sorulmadan yapılamaz")
	ErrNoDialog  = errors.New("sayfanın sorduğu bir şey yok; accept_dialog yalnız önceki tıklamada çıkan soruyu onaylar")
)

// RefusedError is a step the browser does not take, whoever approves it.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return e.Reason }

func refused(reason string) error { return &RefusedError{Reason: reason} }

// FieldText is one field to fill: a text, or the option of a list.
type FieldText struct {
	Element int
	Text    string
}

// Act is one step on the page the last read showed.
type Act struct {
	Kind    string
	Element int
	Key     string // ActKey: Enter, Escape, ArrowDown, ArrowUp
	Fields  []FieldText
	Files   []string // ActUpload: what is given, as the caller names it
	// AcceptDialog answers yes to the question (confirm box) the same page
	// asked on an earlier click, if it asks the very same again.
	AcceptDialog bool
}

// Field is one filled field of the form a step sends.
type Field struct {
	Label  string `json:"l"`
	Value  string `json:"v"`
	Secret bool   `json:"s"`
}

// Step is what an Act would do.
type Step struct {
	Host  string // the page's site
	Role  string
	Name  string // the element's name; the page's words
	Ask   bool   // a person decides
	Why   string // our words: why it asks
	To    string // the site a form is sent to
	Near  string // the text around the element; the page's words
	Form  []Field
	More  int    // filled fields left out of Form
	Asks  string // the page's question AcceptDialog answers
	Frame string // the site of the embedded frame the element is in, "" the page's own
	Press bool   // ActUpload: not a file field; it is pressed and has to open a chooser
	URL   string // ActDownload: the address asked for, "" when the element is pressed

	digest string
	open   string // a link: opened by address, not clicked
}

// Digest names the step as planned; Do takes it and refuses another.
func (s Step) Digest() string { return s.digest }

// element is one numbered thing of the last read.
type element struct {
	role, name string
	url        string // a link's address
	session    string
	backend    int64
}

// facts are what the element's own document says of it, read in a world of ours.
type facts struct {
	Tag      string  `json:"tag"`
	Type     string  `json:"type"`
	Host     string  `json:"host"`
	URL      string  `json:"url"`
	Href     string  `json:"href"`
	Anchor   bool    `json:"anchor"` // a jump to a place of the same page
	Download bool    `json:"download"`
	Disabled bool    `json:"disabled"`
	ReadOnly bool    `json:"readonly"`
	Editable bool    `json:"editable"`
	Secret   bool    `json:"secret"`
	Opens    bool    `json:"opens"` // it only opens or closes a part of the page
	Submits  bool    `json:"submits"`
	Form     bool    `json:"form"`
	Method   string  `json:"method"`
	Action   string  `json:"action"`
	Search   bool    `json:"search"`
	Files    bool    `json:"files"` // the form carries a chosen file
	Multiple bool    `json:"multiple"`
	Folder   bool    `json:"folder"` // a file field that takes a whole folder
	Fields   []Field `json:"fields"`
	More     int     `json:"more"`
	Near     string  `json:"near"`
	By       string  `json:"by"` // the button Enter would press
}

// factsScript runs with the element as this. Everything it calls is of our own
// world; only what the document holds is the page's.
const factsScript = `function(){
const el=this,one=(s,n)=>{s=(s||'').replace(/\s+/g,' ').trim();return s.length>n?s.slice(0,n)+'…':s};
const tag=el.localName||'',type=(el.type||'').toString().toLowerCase(),role=(el.getAttribute('role')||'').toLowerCase();
const auto=e=>(e.getAttribute('autocomplete')||'').toLowerCase();
const words=e=>[e.name,e.id,e.placeholder,e.getAttribute('aria-label'),...[...(e.labels||[])].map(l=>l.textContent)].join(' ').replace(/[İIı]/g,'i').toLowerCase();
const secret=e=>(e.type||'')==='password'||/(^|\s)(cc-|current-password|new-password|one-time-code)/.test(auto(e))||
 (textual(e)&&/passw|parola|şifre|card.?n(o|um)|credit.?card|kart.?n(o|um)|kredi kart|\bcv[cv]2?\b|\botp\b|\bpin\b|one.?time|(verification|security|auth\w*|sms).?code|(doğrulama|güvenlik|onay|sms).?kod/.test(words(e)));
const label=e=>one(e.getAttribute('aria-label')||[...(e.labels||[])].map(l=>l.textContent).join(' ')||e.placeholder||e.title||e.name||'',80);
const textual=e=>e.localName==='textarea'||(e.localName==='input'&&!/^(checkbox|radio|submit|button|image|reset|file|hidden|range|color)$/.test(e.type));
const link=el.closest('a[href],area[href]');
const f=el.form||(tag==='button'||tag==='input'?null:el.closest('form'));
const out={tag,type,host:location.host,url:location.href,href:'',anchor:false,download:false,
 disabled:!!(el.matches(':disabled')||el.closest('[aria-disabled="true"],[inert]')),readonly:!!(el.readOnly||el.getAttribute('aria-readonly')==='true'),
 editable:textual(el)||el.isContentEditable||tag==='select',secret:secret(el),opens:false,submits:false,form:!!f,method:'',action:'',search:false,files:false,multiple:!!el.multiple,folder:!!el.webkitdirectory,fields:[],more:0,near:'',by:''};
if(link&&(link===el||!el.closest('button'))){out.href=link.href.toString();out.download=link.hasAttribute('download');
 const raw=(link.getAttribute('href')||'').trim();
 if(raw.length>1&&raw[0]==='#')try{out.anchor=!!document.getElementById(decodeURIComponent(raw.slice(1)))}catch{}}
out.opens=!!(el.closest('summary')||role==='tab'||el.hasAttribute('aria-expanded')||(el.getAttribute('aria-haspopup')||'false')!=='false');
out.submits=!!f&&((tag==='button'&&type==='submit')||(tag==='input'&&(type==='submit'||type==='image')));
let box=null;
if(f){
 // Enter in a field presses the form's first sending button, with what that button says.
 const by=out.submits?el:[...document.querySelectorAll('button,input')].find(e=>e.form===f&&(e.type==='submit'||e.type==='image'));
 if(by&&by!==el)out.by=one(by.getAttribute('aria-label')||by.innerText||by.value||by.alt,80);
 out.method=((by&&by.getAttribute('formmethod'))||f.getAttribute('method')||'').toLowerCase();
 try{out.action=new URL((by&&by.getAttribute('formaction'))||f.getAttribute('action')||location.href,document.baseURI).href}catch{}
 const all=[...f.elements].filter(e=>e.type!=='hidden');
 out.files=all.some(e=>e.type==='file'&&e.files.length>0);
 const texts=all.filter(textual);
 const says=f.getAttribute('role')==='search'||!!f.closest('search,[role=search]')||texts.some(e=>e.type==='search'||e.getAttribute('role')==='searchbox'||e.enterKeyHint==='search'||/^(q|query|search|s|ara|arama|k|field-keywords)$/i.test(e.name));
 out.search=says&&texts.length===1&&!all.some(secret);
 for(const e of all){let v='';
  if(textual(e))v=e.value;else if(e.localName==='select')v=[...e.selectedOptions].map(o=>o.text).join(', ');
  else if(e.type==='checkbox'||e.type==='radio'){if(e.checked)v='✓'+(e.type==='radio'?' '+one(e.value,60):'')}
  else if(e.type==='file')v=[...e.files].map(x=>x.name).join(', ');
  if(!v)continue;
  if(out.fields.length>=25){out.more++;continue}
  const s=secret(e);out.fields.push({l:label(e),v:s?'':one(v,300),s});}
 for(const e of f.querySelectorAll('[contenteditable]')){const v=one(e.innerText,300);if(v&&out.fields.length<25)out.fields.push({l:label(e),v,s:false})}
 box=f;
}else{
 out.search=type==='search'||role==='searchbox'||el.enterKeyHint==='search'||!!el.closest('search,[role=search]');
 if(out.editable&&tag!=='select'&&!out.secret){const v=one(textual(el)?el.value:el.innerText,300);if(v)out.fields.push({l:label(el),v,s:false})}
}
if(!out.fields.length){
 for(let e=el.parentElement;e&&e!==document.body;e=e.parentElement){const t=one(e.innerText,200);if(t.length>one(el.innerText,200).length+15){out.near=t;break}}
}
return out}`

// risky are the beginnings of the words that make a control ask although it
// looks harmless (it only opens something, or belongs to a search).
var risky = []string{"sil", "kaldır", "gönder", "yolla", "satın", "öde", "ödeme", "sipariş", "onayla", "kabul", "abone", "yayınla", "paylaş", "iptal", "aktar", "havale", "kaydet", "imzala",
	"delete", "remove", "send", "buy", "pay", "purchase", "checkout", "confirm", "accept", "subscribe", "unsubscribe", "publish", "post", "share", "cancel", "transfer", "withdraw", "sign", "save", "book", "place"}

// plain are whole names of buttons that only show more or close something. A
// button of any other name asks.
var plain = map[string]bool{"daha fazla": true, "daha fazla göster": true, "daha fazla yükle": true, "devamını gör": true, "devamını oku": true, "devamını göster": true, "tümünü göster": true, "tümünü gör": true,
	"sonraki": true, "sonraki sayfa": true, "önceki": true, "önceki sayfa": true, "kapat": true, "menü": true, "tümünü reddet": true, "yalnızca gerekli": true, "yalnızca gerekli çerezler": true,
	"more": true, "show more": true, "load more": true, "see more": true, "read more": true, "view more": true, "show all": true, "see all": true, "next": true, "next page": true, "previous": true, "previous page": true,
	"close": true, "menu": true, "reject all": true, "decline all": true, "only necessary": true, "necessary cookies only": true, "×": true, "✕": true}

func lower(s string) string {
	s = strings.NewReplacer("İ", "i", "I", "ı").Replace(s)
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

// forms is s lower-cased both the Turkish and the English way: "SIL" is sıl in
// one and sil in the other.
func forms(s string) [2]string {
	return [2]string{lower(s), strings.Join(strings.Fields(strings.ToLower(s)), " ")}
}

func soundsRisky(name string) bool {
	for _, form := range forms(name) {
		for _, w := range strings.FieldsFunc(form, func(r rune) bool { return strings.ContainsRune(" .,:;!?/()[]-–—'’\"", r) }) {
			for _, r := range risky {
				if strings.HasPrefix(w, r) {
					return true
				}
			}
		}
	}
	return false
}

// SoundsRisky reports whether a link or button of this name may do something
// that matters.
func SoundsRisky(name string) bool { return soundsRisky(name) }

func soundsPlain(name string) bool {
	f := forms(name)
	return plain[f[0]] || plain[f[1]]
}

// judge decides from the element and its facts what the step is: refused,
// free, or asked about.
func judge(a Act, el element, f facts) (Step, error) {
	s := Step{Role: el.role, Name: el.name, Near: f.Near}
	ask := func(why string) (Step, error) {
		s.Ask, s.Why, s.Form, s.More = true, why, f.Fields, f.More
		if f.Form && f.Action != "" {
			s.To = hostOf(f.Action)
		}
		return s, nil
	}
	if f.Disabled {
		return s, refused("öğe şu an kapalı (sayfa kullandırmıyor)")
	}
	// What sending the form does: a search is browsing, the rest is asked.
	send := func() (Step, error) {
		if f.Form && f.Action != "" {
			if u, err := url.Parse(f.Action); err != nil || (u.Scheme != "http" && u.Scheme != "https") {
				return s, refused("form web dışı bir yere gidiyor")
			}
		}
		if f.Search && !f.Files && (f.Method == "" || f.Method == "get") && !soundsRisky(el.name) && !soundsRisky(f.By) {
			return s, nil
		}
		if f.Form {
			return ask("form gönderilecek")
		}
		return ask("yazılan gönderilebilir")
	}
	switch a.Kind {
	case ActFill:
		switch {
		case f.Secret:
			return s, refused("parola, kart ve doğrulama kodu alanlarını bot doldurmaz; bunu kullanıcı kendisi yapar")
		case f.Type == "file":
			return s, refused("dosya alanı yazıyla doldurulmaz; action=upload kullan")
		case !f.Editable:
			return s, refused("bu öğeye yazılamaz; bir düğme ya da kutuysa action=click kullan")
		case f.ReadOnly:
			return s, refused("bu alan salt okunur")
		}
		return s, nil
	case ActKey:
		if a.Key != "Enter" {
			return s, nil
		}
		if f.Secret {
			return s, refused("parola, kart ve doğrulama kodu alanlarını bot göndermez; bunu kullanıcı kendisi yapar")
		}
		if f.Editable && f.Tag != "select" {
			return send()
		}
		return s, refused("Enter yalnız yazı alanında; başka öğe için action=click kullan")
	case ActUpload:
		return judgeUpload(a, s, f)
	case ActDownload:
		return judgeDownload(s, f, ask)
	}
	switch {
	case f.Download:
		return s, refused("bu bağlantı dosya indiriyor; action=download kullan")
	case f.Type == "file":
		return s, refused("bu bir dosya alanı; action=upload kullan")
	case f.Tag == "select":
		return s, refused("liste kutusu için action=fill kullan (text: seçeneğin adı)")
	case f.Submits:
		return send()
	case f.Type == "reset":
		return s, nil
	case f.Href != "":
		u, err := url.Parse(f.Href)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "javascript") {
			return s, refused("bağlantı web dışı bir yere gidiyor")
		}
		here, _ := url.Parse(f.URL)
		if u.Scheme != "javascript" {
			target := *u
			target.Fragment, target.RawFragment = "", ""
			if here != nil {
				here.Fragment, here.RawFragment = "", ""
			}
			if here == nil || target.String() != here.String() {
				// An ordinary link is opened by its address: no script of the page's
				// decides what the click does.
				s.open = f.Href
				return s, nil
			}
			if f.Anchor && !soundsRisky(el.name) {
				s.open = f.Href // a place on this page: gone to, not pressed
				return s, nil
			}
		}
		if f.Opens && !soundsRisky(el.name) {
			return s, nil
		}
		return ask("ne yapacağı belli olmayan bir düğme")
	case f.Editable:
		return s, nil // only puts the cursor there
	case f.Type == "checkbox" || f.Type == "radio", el.role == "checkbox", el.role == "radio", el.role == "option":
		return s, nil // filling a form
	case f.Opens && !soundsRisky(el.name):
		return s, nil
	case !f.Form && soundsPlain(el.name):
		return s, nil
	}
	if soundsRisky(el.name) {
		return ask("adına göre önemli bir işlem")
	}
	return ask("ne yapacağı belli olmayan bir düğme")
}

// judgeUpload: a file goes to the site the moment it is in the field (a script
// may send it on at once), so giving it always asks.
func judgeUpload(a Act, s Step, f facts) (Step, error) {
	s.Ask, s.Why = true, "dosya siteye verilecek"
	if f.Form && f.Action != "" {
		s.To = hostOf(f.Action)
	}
	if f.Type == "file" && f.Tag == "input" {
		switch {
		case f.Folder:
			return s, refused("bu alan bütün bir klasör istiyor; klasör yüklenmez")
		case len(a.Files) > 1 && !f.Multiple:
			return s, refused("bu alan tek dosya alıyor")
		}
		return s, nil
	}
	s.Press = true
	switch u, err := url.Parse(f.Href); {
	case f.Submits:
		return s, refused("bu düğme formu gönderiyor; dosya seçme düğmesinin ya da alanının numarasını ver")
	case f.Editable, f.Tag == "select":
		return s, refused("bu öğe dosya almaz; dosya seçme düğmesinin ya da alanının numarasını ver")
	case f.Href != "" && !f.Anchor && (err != nil || u.Scheme != "javascript") && !samePlace(f):
		return s, refused("bu bir bağlantı; dosya seçme düğmesinin ya da alanının numarasını ver")
	}
	return s, nil
}

// judgeDownload: what a site gives is put in the person's folder, so it always
// asks.
func judgeDownload(s Step, f facts, ask func(string) (Step, error)) (Step, error) {
	if f.Type == "file" || f.Tag == "select" || (f.Editable && !f.Submits) {
		return s, refused("bu öğe dosya indirmez; bağlantının ya da düğmenin numarasını ver")
	}
	if f.Href != "" {
		u, err := url.Parse(f.Href)
		switch {
		case err != nil:
			return s, refused("bağlantının adresi okunamadı")
		case (u.Scheme == "http" || u.Scheme == "https") && !samePlace(f):
			target, err := CheckURL(f.Href)
			if err != nil {
				return s, err
			}
			s.Ask, s.Why, s.open, s.URL, s.To = true, "dosya indirilecek", target, target, hostOf(target)
			return s, nil
		case u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "javascript" && u.Scheme != "blob" && u.Scheme != "data":
			return s, refused("bağlantı web dışı bir yere gidiyor")
		}
	}
	if f.Form && f.Submits && f.Action != "" {
		if u, err := url.Parse(f.Action); err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return s, refused("form web dışı bir yere gidiyor")
		}
	}
	return ask("başlattığı indirme kaydedilecek")
}

// samePlace: the link leads to the page it is on, so a script decides what it
// does.
func samePlace(f facts) bool {
	to, err := url.Parse(f.Href)
	at, err2 := url.Parse(f.URL)
	if err != nil || err2 != nil {
		return false
	}
	to.Fragment, to.RawFragment, at.Fragment, at.RawFragment = "", "", "", ""
	return to.String() == at.String()
}

// find resolves element n of the last read to an object of a world of ours in
// its own document, and makes sure it is still the thing that was read.
func (p *page) find(ctx context.Context, n int) (element, string, string, error) {
	if n < 1 || n > len(p.book.elements) {
		return element{}, "", "", ErrNoElement
	}
	el := p.book.elements[n-1]
	if p.doc == "" || p.document() != p.doc || el.backend == 0 {
		return el, "", "", ErrStale
	}
	c := p.br.c
	stale := func(err error) error {
		var ce *cdpError
		if errors.As(err, &ce) {
			return ErrStale // no such node any more
		}
		return err
	}
	// Numbers of nodes are reused by another document, so the element is known
	// by what it says as well.
	var ax struct {
		Nodes []axNode `json:"nodes"`
	}
	if err := c.call(ctx, el.session, "Accessibility.getPartialAXTree", map[string]any{"backendNodeId": el.backend, "fetchRelatives": false}, &ax); err != nil {
		return el, "", "", stale(err)
	}
	if len(ax.Nodes) == 0 || ax.Nodes[0].Ignored || ax.Nodes[0].Role.text() != el.role || label(&ax.Nodes[0]) != el.name {
		return el, "", "", ErrStale
	}
	object, frame, err := p.resolve(ctx, el)
	if err != nil {
		return el, "", "", stale(err)
	}
	return el, object, frame, nil
}

// replaced: many pages put a new element in the place of one that was touched.
// Where element n was the only one of its kind and name, and the same page has
// just one such again, n means that one from now on. What is known of it is
// read anew, so a step a person approved on the old one is not taken.
func (p *page) replaced(ctx context.Context, n int) bool {
	if p.doc == "" || p.document() != p.doc {
		return false
	}
	el := p.book.elements[n-1]
	if el.name == orDash("") || p.book.only(el) == 0 {
		return false
	}
	if _, _, err := p.resolve(ctx, el); !errors.Is(err, ErrStale) {
		return false // still there, only called something else now
	}
	b := p.book.clone()
	if _, err := p.snapshot(ctx, p.url, &b); err != nil || p.document() != p.doc {
		return false
	}
	m := b.only(el)
	if m == 0 {
		return false
	}
	b.elements[n-1] = b.elements[m-1]
	p.book = b
	return true
}

// resolve gives the element as an object of a world of ours in the frame its
// document is shown in. The browser hands a node to any world of its process,
// so the world is asked whether the document is its own.
func (p *page) resolve(ctx context.Context, el element) (object, frame string, err error) {
	var ft struct {
		Tree frameTree `json:"frameTree"`
	}
	c := p.br.c
	if err := c.call(ctx, el.session, "Page.getFrameTree", nil, &ft); err != nil {
		return "", "", err
	}
	ids := []string{ft.Tree.Frame.ID}
	ft.Tree.each(func(id, _ string) { ids = append(ids, id) })
	for _, id := range ids {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		var world struct {
			ID int64 `json:"executionContextId"`
		}
		var obj struct {
			Object struct {
				ID string `json:"objectId"`
			} `json:"object"`
		}
		if c.call(ctx, el.session, "Page.createIsolatedWorld", map[string]any{"frameId": id, "worldName": "amadeus"}, &world) != nil ||
			c.call(ctx, el.session, "DOM.resolveNode", map[string]any{"backendNodeId": el.backend, "executionContextId": world.ID}, &obj) != nil ||
			obj.Object.ID == "" {
			continue
		}
		var own bool
		if p.callOn(ctx, el.session, obj.Object.ID, `function(){return this.isConnected&&this.ownerDocument.defaultView===globalThis}`, &own) == nil && own {
			return obj.Object.ID, id, nil
		}
	}
	return "", "", ErrStale
}

// callOn runs fn with the element as this.
func (p *page) callOn(ctx context.Context, session, object, fn string, out any, args ...any) error {
	list := make([]map[string]any, len(args))
	for i, a := range args {
		list[i] = map[string]any{"value": a}
	}
	var res struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception json.RawMessage `json:"exceptionDetails"`
	}
	if err := p.br.c.call(ctx, session, "Runtime.callFunctionOn", map[string]any{
		"objectId": object, "functionDeclaration": fn, "arguments": list, "returnByValue": true}, &res); err != nil {
		return err
	}
	if len(res.Exception) > 0 {
		return errors.New("browser: page script failed")
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(res.Result.Value, out)
}

// look reads the element's facts again.
func (p *page) look(ctx context.Context, t target) (facts, error) {
	var f facts
	err := p.callOn(ctx, t.el.session, t.object, factsScript, &f)
	return f, err
}

// same says whether the element is still what was planned, the text around it
// aside: the last thing asked before a press.
func (p *page) same(ctx context.Context, t target) error {
	now, err := p.look(ctx, t)
	if err != nil {
		return err
	}
	was := t.facts
	was.Near, now.Near = "", ""
	if !reflect.DeepEqual(was, now) {
		return ErrStale
	}
	return nil
}

type target struct {
	el     element
	object string
	facts  facts
	frame  string
}

func (p *page) plan(ctx context.Context, a Act) (Step, []target, error) {
	if p.text == "" {
		return Step{}, nil, ErrNoElement
	}
	var numbers []int
	if a.Kind == ActFill {
		for _, f := range a.Fields {
			numbers = append(numbers, f.Element)
		}
	} else {
		numbers = []int{a.Element}
	}
	question := ""
	if a.AcceptDialog {
		p.mu.Lock()
		question = p.asked
		p.mu.Unlock()
		if question == "" {
			return Step{}, nil, ErrNoDialog
		}
	}
	var out Step
	var targets []target
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	for i, n := range numbers {
		el, object, frame, err := p.find(ctx, n)
		if err == ErrStale && p.replaced(ctx, n) {
			el, object, frame, err = p.find(ctx, n)
		}
		if err != nil {
			return Step{}, nil, err
		}
		var f facts
		if err := p.callOn(ctx, el.session, object, factsScript, &f); err != nil {
			return Step{}, nil, err
		}
		s, err := judge(a, el, f)
		if err != nil {
			return Step{}, nil, err
		}
		if i == 0 {
			out = s
			out.Host = hostOf(p.url)
			if f.Host != out.Host {
				out.Frame = f.Host
			}
		}
		_ = enc.Encode(el.backend)
		_ = enc.Encode(f)
		targets = append(targets, target{el, object, f, frame})
	}
	// Where the person is signed in, opening an address may do something too.
	if out.open != "" && !out.Ask && slices.Contains(p.signed(), siteOfURL(out.open)) && (SoundsRisky(out.Name) || Doing(out.open)) {
		out.Ask, out.Why, out.URL = true, "kullanıcının hesabında bir şey değiştirebilecek bağlantı", out.open
	}
	if question != "" {
		out.Asks = question
		if !out.Ask {
			out.Ask, out.Why, out.open = true, "sayfanın sorusuna evet denecek", ""
		}
	}
	_ = enc.Encode(a)
	_ = enc.Encode(out)
	_ = enc.Encode(p.document())
	out.digest = hex.EncodeToString(hash.Sum(nil))
	return out, targets, nil
}

// Plan says what a would do now. It changes nothing.
func (s *Service) Plan(ctx context.Context, chat string, a Act) (Step, error) {
	p, release, err := s.acquire(ctx, chat, false)
	if err != nil {
		return Step{}, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	step, _, err := p.plan(ctx, a)
	if err != nil {
		return Step{}, s.stepError(ctx, chat, p, err)
	}
	return step, nil
}

// Hold keeps chat's page while a person is asked about it; the returned func
// lets go. A page in hold is neither closed for being idle, up to an hour, nor
// taken for another chat while there is another to take.
func (s *Service) Hold(chat string) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pages[chat]
	if p == nil {
		return func() {}
	}
	p.holds++
	return func() {
		s.mu.Lock()
		p.holds--
		p.used = time.Now()
		s.mu.Unlock()
	}
}

// Done is what came of a step.
type Done struct {
	View    View     // the page after a click or a key; empty after a fill
	Partial bool     // View.Text is only what is new on the same page
	Filled  []string // a fill: what each field holds now
}

// Do takes the step digest names, if the page would still do just that.
// asked says a person approved it.
func (s *Service) Do(ctx context.Context, chat string, a Act, digest string, asked bool, max int) (Done, error) {
	p, release, err := s.acquire(ctx, chat, false)
	if err != nil {
		return Done{}, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	if a.Kind == ActUpload || a.Kind == ActDownload {
		return Done{}, ErrNeedsAsk // these have a way of their own
	}
	step, targets, err := p.plan(ctx, a)
	if err != nil {
		return Done{}, s.stepError(ctx, chat, p, err)
	}
	if step.digest != digest {
		return Done{}, ErrStale
	}
	if step.Ask && !asked {
		return Done{}, ErrNeedsAsk
	}
	if step.open != "" {
		target, err := CheckURL(step.open)
		if err != nil {
			return Done{}, err
		}
		v, err := s.navigate(ctx, chat, p, target, max)
		return Done{View: v}, err
	}
	if a.Kind == ActFill {
		var done Done
		for i, t := range targets {
			// Filling one field may change the next.
			now, err := p.look(ctx, t)
			if err == nil {
				_, err = judge(a, t.el, now)
			}
			if err != nil {
				return done, s.stepError(ctx, chat, p, err)
			}
			got, err := p.fill(ctx, t, a.Fields[i].Text)
			if err != nil {
				return done, s.stepError(ctx, chat, p, err)
			}
			done.Filled = append(done.Filled, got)
		}
		return done, nil
	}
	began, before, doc := time.Now(), p.text, p.document()
	p.ready(step.Asks)
	defer func() {
		p.mu.Lock()
		p.accept = ""
		p.mu.Unlock()
	}()
	t := targets[0]
	sent := false
	if a.Kind == ActKey {
		err = p.press(ctx, t, a.Key, &sent)
	} else {
		err = p.click(ctx, t, &sent)
	}
	if err != nil && !sent {
		return Done{}, s.stepError(ctx, chat, p, err)
	}
	if err == ErrCovered { // the guard let none of it through
		return Done{}, err
	}
	if err != nil {
		return Done{}, s.unsure(chat, p, err)
	}
	return s.outcome(ctx, chat, p, doc, before, max, began)
}

// ready clears what the step before left; accept is the question this one may
// answer yes to.
func (p *page) ready(accept string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.passed = map[string]bool{}
	p.accept, p.asked, p.wanted = accept, "", ""
	p.loading = false
}

// unsure is err after a step that was taken.
func (s *Service) unsure(chat string, p *page, err error) error {
	p.mu.Lock()
	crashed := p.crashed
	p.mu.Unlock()
	if crashed {
		s.forget(chat, p)
	}
	return &UnsureError{Err: err}
}

// outcome waits for what a step on document doc set off and reads the page.
func (s *Service) outcome(ctx context.Context, chat string, p *page, doc, before string, max int, began time.Time) (Done, error) {
	err := p.afterAct(ctx, doc)
	var v View
	if err == nil {
		v, err = s.read(ctx, chat, p, 0, max, began)
	}
	if err != nil {
		return Done{}, s.unsure(chat, p, err)
	}
	if p.document() == doc {
		if news, few := added(before, p.text); few {
			v.Text, v.Next, v.Total = news, 0, len([]rune(news))
			return Done{View: v, Partial: true}, nil
		}
	}
	return Done{View: v}, nil
}

// UnsureError: the step was taken, what came of it is not known.
type UnsureError struct{ Err error }

func (e *UnsureError) Error() string {
	return "adım yapıldı ama sonucu okunamadı (" + e.Err.Error() + "); yinelemeden önce action=read ile sayfaya bak"
}
func (e *UnsureError) Unwrap() error { return e.Err }

// afterAct waits for what the step set off: the page it leads to, or a moment
// for what the page shows on its own.
func (p *page) afterAct(ctx context.Context, doc string) error {
	if err := sleep(ctx, actSettle); err != nil {
		return err
	}
	for {
		p.mu.Lock()
		moved, loading, crashed := p.loader != doc, p.loading, p.crashed
		p.mu.Unlock()
		switch {
		case crashed:
			return ErrGone
		case moved:
			return p.settle(ctx, "")
		case !loading:
			return nil
		}
		if err := sleep(ctx, 50*time.Millisecond); err != nil {
			return err
		}
	}
}

// added is the lines of after that before does not have; few when they say it
// better than the whole page would.
func added(before, after string) (string, bool) {
	had := map[string]int{}
	for _, l := range strings.Split(before, "\n") {
		had[l]++
	}
	var news []string
	size := 0
	for _, l := range strings.Split(after, "\n") {
		if had[l] > 0 {
			had[l]--
			continue
		}
		news = append(news, l)
		size += len(l) + 1
	}
	return strings.TrimSpace(strings.Join(news, "\n")), size < 6000 && size*2 < len(after)
}

// guardScript lets the coming events reach the element (or what is in it)
// alone: the page may have moved something else under the pointer since.
const guardScript = `function(names){
const el=this,st={missed:false,seen:false};
const h=e=>{if(!e.isTrusted)return;st.seen=true;if(!e.composedPath().includes(el)){st.missed=true;e.preventDefault();e.stopImmediatePropagation()}else if(st.missed){e.preventDefault();e.stopImmediatePropagation()}};
const w=el.ownerDocument.defaultView;for(const n of names)w.addEventListener(n,h,{capture:true,passive:false});
el.__amadeusGuard=()=>{for(const n of names)w.removeEventListener(n,h,{capture:true});delete el.__amadeusGuard;return st};
const f=el.form||el.closest('form');if(f&&f.target&&f.target!=='_self')f.target='_self';
if(el.hasAttribute('formtarget'))el.setAttribute('formtarget','_self');
return true}`

const unguardScript = `function(){return this.__amadeusGuard?this.__amadeusGuard():{missed:false,seen:false}}`

type guarded struct {
	Missed bool `json:"missed"`
	Seen   bool `json:"seen"`
}

// guard runs send with the guard on the element. A document that went away
// with the step (it sent a form, it followed a link) has no guard to ask.
func (p *page) guard(ctx context.Context, t target, names []string, send func() error) error {
	doc := p.document()
	if err := p.callOn(ctx, t.el.session, t.object, guardScript, nil, names); err != nil {
		return err
	}
	if err := send(); err != nil {
		_ = p.callOn(ctx, t.el.session, t.object, unguardScript, nil)
		return err
	}
	var g guarded
	err := p.callOn(ctx, t.el.session, t.object, unguardScript, &g)
	switch {
	case err != nil && ctx.Err() == nil:
		return nil
	case err != nil:
		return err
	case g.Missed:
		return ErrCovered
	case !g.Seen && p.document() == doc:
		return &UnsureError{Err: ErrCovered} // it went to something else
	}
	return nil
}

func (p *page) click(ctx context.Context, t target, sent *bool) error {
	c := p.br.c
	if err := c.call(ctx, t.el.session, "DOM.scrollIntoViewIfNeeded", map[string]any{"objectId": t.object}, nil); err != nil {
		return coveredOr(err)
	}
	if err := sleep(ctx, 100*time.Millisecond); err != nil {
		return err
	}
	var q struct {
		Quads [][]float64 `json:"quads"`
	}
	if err := c.call(ctx, t.el.session, "DOM.getContentQuads", map[string]any{"objectId": t.object}, &q); err != nil {
		return coveredOr(err)
	}
	x, y, ok := 0.0, 0.0, false
	for _, quad := range q.Quads {
		if len(quad) != 8 {
			continue
		}
		area := 0.0
		x, y = 0, 0
		for i := 0; i < 8; i += 2 {
			x += quad[i] / 4
			y += quad[i+1] / 4
			area += quad[i]*quad[(i+3)%8] - quad[(i+2)%8]*quad[i+1]
		}
		if area > 2 || area < -2 {
			ok = true
			break
		}
	}
	if !ok {
		return ErrCovered
	}
	// What is at that place in the page as a whole: an embedded frame's guard
	// does not see what the page around it has put over it.
	// That question takes a place of the document, not of the window.
	var lay struct {
		View struct {
			X float64 `json:"pageX"`
			Y float64 `json:"pageY"`
		} `json:"cssLayoutViewport"`
	}
	if err := c.call(ctx, t.el.session, "Page.getLayoutMetrics", nil, &lay); err != nil {
		return err
	}
	onTop := func() error {
		var at struct {
			Frame string `json:"frameId"`
		}
		if err := c.call(ctx, t.el.session, "DOM.getNodeForLocation", map[string]any{"x": int(x + lay.View.X), "y": int(y + lay.View.Y)}, &at); err != nil {
			return coveredOr(err)
		}
		if at.Frame != t.frame {
			return ErrCovered
		}
		return nil
	}
	mouse := func(kind string, buttons int) error {
		m := map[string]any{"type": kind, "x": x, "y": y, "buttons": buttons}
		if kind != "mouseMoved" {
			m["button"], m["clickCount"] = "left", 1
		}
		return c.call(ctx, t.el.session, "Input.dispatchMouseEvent", m, nil)
	}
	return p.guard(ctx, t, []string{"pointerdown", "mousedown", "pointerup", "mouseup", "click"}, func() error {
		if err := mouse("mouseMoved", 0); err != nil {
			return err
		}
		// Scrolling to it and pointing at it run scripts of the page.
		if err := onTop(); err != nil {
			return err
		}
		if err := p.same(ctx, t); err != nil {
			return err
		}
		*sent = true
		if err := mouse("mousePressed", 1); err != nil {
			return err
		}
		return mouse("mouseReleased", 0)
	})
}

// coveredOr: the browser has no place for the element.
func coveredOr(err error) error {
	var ce *cdpError
	if errors.As(err, &ce) {
		return ErrCovered
	}
	return err
}

const focusScript = `function(){this.focus();let a=this.ownerDocument.activeElement;while(a&&a.shadowRoot&&a.shadowRoot.activeElement)a=a.shadowRoot.activeElement;return a===this||(!!a&&this.contains(a))}`

func (p *page) focus(ctx context.Context, t target) error {
	var ok bool
	if err := p.callOn(ctx, t.el.session, t.object, focusScript, &ok); err != nil {
		return err
	}
	if !ok {
		return ErrCovered
	}
	return nil
}

var keys = map[string]struct {
	code int
	text string
}{"Enter": {13, "\r"}, "Escape": {27, ""}, "ArrowDown": {40, ""}, "ArrowUp": {38, ""}}

// KnownKey reports whether ActKey takes key.
func KnownKey(key string) bool { _, ok := keys[key]; return ok }

func (p *page) press(ctx context.Context, t target, key string, sent *bool) error {
	k, ok := keys[key]
	if !ok {
		return refused("bilinmeyen tuş")
	}
	if err := p.focus(ctx, t); err != nil {
		return err
	}
	send := func(kind string) error {
		m := map[string]any{"type": kind, "key": key, "code": key, "windowsVirtualKeyCode": k.code}
		if kind == "keyDown" && k.text != "" {
			m["text"] = k.text
		}
		return p.br.c.call(ctx, t.el.session, "Input.dispatchKeyEvent", m, nil)
	}
	return p.guard(ctx, t, []string{"keydown", "keypress"}, func() error {
		if err := p.same(ctx, t); err != nil {
			return err
		}
		*sent = true
		kind := "keyDown"
		if k.text == "" {
			kind = "rawKeyDown"
		}
		if err := send(kind); err != nil {
			return err
		}
		return send("keyUp")
	})
}

// fillScript puts a text in the element. "type": the caller types it (the page
// sees it as typing); otherwise what the field holds now.
const fillScript = `function(text){
const el=this,fire=()=>{el.dispatchEvent(new Event('input',{bubbles:true,composed:true}));el.dispatchEvent(new Event('change',{bubbles:true}))};
const one=s=>(s||'').replace(/\s+/g,' ').trim();
if(el.localName==='select'){
 const low=s=>one(s).replace(/[İIı]/g,'i').toLowerCase(),opts=[...el.options].filter(o=>!o.disabled);
 const o=opts.find(o=>one(o.text)===one(text))||opts.find(o=>low(o.text)===low(text))||opts.find(o=>o.value===text);
 if(!o)return {error:'option',options:opts.slice(0,40).map(o=>one(o.text).slice(0,60))};
 if(el.multiple){for(const x of el.options)x.selected=x===o}else el.value=o.value,o.selected=true;
 fire();return {value:one(o.text)};
}
if(el.localName==='input'&&/^(date|time|datetime-local|month|week|color|range)$/.test(el.type)){
 el.focus();el.value=text;fire();return {value:el.value,want:text};
}
el.focus();
if(el.select&&!el.isContentEditable)el.select();
else{const s=el.ownerDocument.defaultView.getSelection(),r=el.ownerDocument.createRange();r.selectNodeContents(el);s.removeAllRanges();s.addRange(r)}
return {type:true}}`

const valueScript = `function(){return this.isContentEditable?this.innerText:this.value}`

func (p *page) fill(ctx context.Context, t target, text string) (string, error) {
	var r struct {
		Type    bool     `json:"type"`
		Value   string   `json:"value"`
		Want    string   `json:"want"`
		Error   string   `json:"error"`
		Options []string `json:"options"`
	}
	if err := p.callOn(ctx, t.el.session, t.object, fillScript, &r, text); err != nil {
		return "", err
	}
	switch {
	case r.Error != "":
		return "", &NoOptionError{Options: r.Options}
	case !r.Type:
		if r.Want != "" && r.Value == "" {
			return "", refused("alan bu değeri kabul etmedi; tarih için YYYY-AA-GG, saat için SS:DD yaz")
		}
		return cut(r.Value, 200), nil
	}
	if err := p.focus(ctx, t); err != nil {
		return "", err
	}
	var err error
	if text == "" {
		err = p.br.c.call(ctx, t.el.session, "Input.dispatchKeyEvent", map[string]any{"type": "rawKeyDown", "key": "Backspace", "code": "Backspace", "windowsVirtualKeyCode": 8, "commands": []string{"deleteBackward"}}, nil)
	} else {
		err = p.br.c.call(ctx, t.el.session, "Input.insertText", map[string]any{"text": text}, nil)
	}
	if err != nil {
		return "", err
	}
	var now string
	if err := p.callOn(ctx, t.el.session, t.object, valueScript, &now); err != nil {
		return "", err
	}
	return cut(strings.TrimSpace(now), 200), nil
}

// NoOptionError: a list has no such option. Options are the page's words.
type NoOptionError struct{ Options []string }

func (e *NoOptionError) Error() string { return "listede bu seçenek yok" }

// CheckAct says what is wrong with a before the page is looked at.
func CheckAct(a Act) error {
	switch a.Kind {
	case ActFill:
		if len(a.Fields) == 0 || len(a.Fields) > maxFill {
			return refused("fill için 1 ile 30 arası alan ver (fields)")
		}
		seen := map[int]bool{}
		for _, f := range a.Fields {
			if f.Element < 1 || seen[f.Element] {
				return refused("fields içindeki her alanın kendi numarası olmalı")
			}
			if len(f.Text) > maxFillText {
				return refused("bir alana en çok 20000 karakter yazılır")
			}
			seen[f.Element] = true
		}
	case ActKey:
		if a.Element < 1 || !KnownKey(a.Key) {
			return refused("key için element ve key (Enter, Escape, ArrowDown, ArrowUp) ver")
		}
	case ActClick:
		if a.Element < 1 {
			return refused("click için element ver")
		}
	case ActUpload:
		if a.Element < 1 || len(a.Files) == 0 || len(a.Files) > maxUploads {
			return refused("upload için element ve 1 ile 5 arası dosya yolu (paths) ver")
		}
	case ActDownload:
		if a.Element < 1 {
			return refused("download için element ver")
		}
	default:
		return refused("action click, fill, key, upload ya da download olmalı")
	}
	if a.AcceptDialog && a.Kind != ActClick {
		return refused("accept_dialog yalnız click ile kullanılır")
	}
	return nil
}
