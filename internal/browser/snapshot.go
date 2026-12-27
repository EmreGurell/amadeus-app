package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"sort"
	"strings"
)

// maxText bounds the text kept of one page.
const maxText = 400_000

const maxLocalFrames = 20

type axValue struct {
	Value json.RawMessage `json:"value"`
}

func (v axValue) text() string {
	var s string
	if json.Unmarshal(v.Value, &s) == nil {
		return s
	}
	return strings.Trim(string(v.Value), `"`)
}

type axNode struct {
	ID       string   `json:"nodeId"`
	Backend  int64    `json:"backendDOMNodeId"`
	Parent   string   `json:"parentId"`
	Ignored  bool     `json:"ignored"`
	Role     axValue  `json:"role"`
	Name     axValue  `json:"name"`
	Value    axValue  `json:"value"`
	Children []string `json:"childIds"`
	Props    []struct {
		Name  string  `json:"name"`
		Value axValue `json:"value"`
	} `json:"properties"`
}

func (n *axNode) prop(name string) string {
	for _, p := range n.Props {
		if p.Name == name {
			return p.Value.text()
		}
	}
	return ""
}

// snapshot is the page as text, from the browser's accessibility tree: what is
// hidden on the page is not in it. What can be opened, pressed or filled is
// numbered in b; the addresses stay there.
func (p *page) snapshot(ctx context.Context, base string, b *book) (string, error) {
	w := &axWriter{base: base, book: b, session: p.session}
	nodes, err := p.tree(ctx, p.session, "")
	if err != nil {
		return "", err
	}
	w.tree(nodes)
	type frame struct{ session, id, url string }
	var frames []frame
	var ft struct {
		Tree frameTree `json:"frameTree"`
	}
	if err := p.br.c.call(ctx, p.session, "Page.getFrameTree", nil, &ft); err != nil {
		return "", err
	}
	ft.Tree.each(func(id, u string) {
		if len(frames) < maxLocalFrames {
			frames = append(frames, frame{p.session, id, u})
		}
	})
	p.mu.Lock()
	var others []frame
	for session, u := range p.frames {
		others = append(others, frame{session: session, url: u})
	}
	p.mu.Unlock()
	sort.Slice(others, func(i, j int) bool { return others[i].url+others[i].session < others[j].url+others[j].session })
	for _, f := range append(frames, others...) {
		nodes, err := p.tree(ctx, f.session, f.id)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		sub := &axWriter{base: f.url, book: b, session: f.session}
		if err == nil {
			sub.tree(nodes)
		}
		body := sub.String()
		if err == nil && body == "" {
			continue // nothing to read in it
		}
		w.line()
		w.b.WriteString("\n--- gömülü çerçeve: " + hostOf(f.url) + " ---\n")
		if err != nil {
			body = "(okunamadı)"
		}
		w.b.WriteString(body)
	}
	text := w.String()
	if len(text) > maxText {
		text = strings.ToValidUTF8(text[:maxText], "") + "\n[sayfa çok uzun, geri kalanı alınmadı]"
	}
	return text, nil
}

type frameTree struct {
	Frame struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	} `json:"frame"`
	Children []frameTree `json:"childFrames"`
}

func (t frameTree) each(f func(id, url string)) {
	for _, c := range t.Children {
		f(c.Frame.ID, c.Frame.URL)
		c.each(f)
	}
}

func (p *page) tree(ctx context.Context, session, frame string) ([]axNode, error) {
	params := map[string]any{}
	if frame != "" {
		params["frameId"] = frame
	}
	var out struct {
		Nodes []axNode `json:"nodes"`
	}
	err := p.br.c.call(ctx, session, "Accessibility.getFullAXTree", params, &out)
	return out.Nodes, err
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return "adressiz"
}

type axWriter struct {
	base    string
	session string
	b       strings.Builder
	book    *book
	nodes   map[string]*axNode
	seen    map[string]bool
	closed  bool // inside a closed list
}

// book is the numbered things of a document. A thing keeps its number for as
// long as the document lives, and a number is never given to another one.
type book struct {
	elements []element
	index    map[nodeKey]int
	shown    map[int]bool // the numbers the last look at the page gave
}

type nodeKey struct {
	session string
	backend int64
}

func (b book) clone() book {
	return book{elements: slices.Clone(b.elements), index: maps.Clone(b.index)} // shown: of another look
}

func (b *book) number(e element) int {
	n := b.give(e)
	if b.shown == nil {
		b.shown = map[int]bool{}
	}
	b.shown[n] = true
	return n
}

// only is the number of the one thing shown that is of e's kind and name, 0
// when there is none or more than one.
func (b book) only(e element) int {
	found := 0
	for n := range b.shown {
		if x := b.elements[n-1]; x.session == e.session && x.name == e.name && kind(x.role) == kind(e.role) {
			if found != 0 {
				return 0
			}
			found = n
		}
	}
	return found
}

func kind(role string) string {
	switch role {
	case "searchbox", "combobox":
		return "textbox"
	}
	return role
}

func (b *book) give(e element) int {
	key := nodeKey{e.session, e.backend}
	if n := b.index[key]; n > 0 && e.backend != 0 {
		b.elements[n-1] = e
		return n
	}
	b.elements = append(b.elements, e)
	if b.index == nil {
		b.index = map[nodeKey]int{}
	}
	b.index[key] = len(b.elements)
	return len(b.elements)
}

// label is the name an element is known by.
func label(n *axNode) string { return orDash(n.Name.text()) }

// mark numbers n and gives the number as it stands in the text.
func (w *axWriter) mark(n *axNode, address string) int {
	return w.book.number(element{role: n.Role.text(), name: label(n), url: address, session: w.session, backend: n.Backend})
}

// control writes a thing that can be pressed or filled.
func (w *axWriter) control(n *axNode, kind, value string, inline bool) {
	text := "[" + kind + label(n) + value + w.state(n) + "]"
	if n.prop("disabled") != "true" && n.Backend != 0 && !w.closed {
		text += fmt.Sprintf("{%d}", w.mark(n, ""))
	}
	w.put(text, inline)
}

func (w *axWriter) String() string {
	lines := strings.Split(w.b.String(), "\n")
	out := lines[:0]
	blank := true
	for _, l := range lines {
		l = strings.TrimRight(l, " ")
		if strings.TrimLeft(l, "- #|") == "" && l != "" && !strings.HasPrefix(l, "---") {
			continue // a bullet or heading with nothing in it
		}
		if l == "" && blank {
			continue
		}
		blank = l == ""
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func (w *axWriter) tree(nodes []axNode) {
	w.nodes, w.seen = make(map[string]*axNode, len(nodes)), map[string]bool{}
	for i := range nodes {
		w.nodes[nodes[i].ID] = &nodes[i]
	}
	for i := range nodes {
		if nodes[i].Parent == "" {
			w.node(&nodes[i], false, 0)
		}
	}
}

// line ends the current line, if anything is on it.
func (w *axWriter) line() {
	if s := w.b.String(); s != "" && !strings.HasSuffix(s, "\n") {
		w.b.WriteByte('\n')
	}
}

// atMark: the line at hand holds only a bullet or a heading's mark.
func (w *axWriter) atMark() bool {
	s := w.b.String()
	last := s[strings.LastIndexByte(s, '\n')+1:]
	return last != "" && strings.Trim(last, "-# ") == ""
}

// put writes one piece: on the line at hand when inline, else on its own.
func (w *axWriter) put(text string, inline bool) {
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return
	}
	if !inline {
		w.line()
	} else if s := w.b.String(); s != "" && !strings.HasSuffix(s, "\n") && !strings.HasSuffix(s, " ") {
		w.b.WriteByte(' ')
	}
	w.b.WriteString(text)
	if !inline {
		w.b.WriteByte('\n')
	}
}

func (w *axWriter) kids(n *axNode, inline bool, depth int) {
	for _, id := range n.Children {
		if c := w.nodes[id]; c != nil && !w.seen[id] {
			w.seen[id] = true
			w.node(c, inline, depth+1)
		}
	}
}

func (w *axWriter) node(n *axNode, inline bool, depth int) {
	if depth > 400 || w.b.Len() > maxText {
		return
	}
	if n.Ignored {
		w.kids(n, inline, depth)
		return
	}
	name := n.Name.text()
	block := func(prefix string, gap bool) {
		if !w.atMark() { // the first block of a list item stays beside its bullet
			w.line()
		}
		if gap {
			w.b.WriteByte('\n')
		}
		w.b.WriteString(prefix)
		w.kids(n, true, depth)
		w.line()
	}
	switch n.Role.text() {
	case "InlineTextBox", "ListMarker":
	case "StaticText":
		w.put(name, inline)
	case "heading":
		level := len(n.prop("level"))
		if level == 1 {
			level = max(1, min(6, int(n.prop("level")[0]-'0')))
		}
		block(strings.Repeat("#", max(level, 1))+" ", true)
	case "code":
		if inline {
			w.kids(n, true, depth)
		} else {
			block("", false)
		}
	case "paragraph", "blockquote", "caption", "Figcaption", "term", "definition":
		block("", false)
	case "listitem":
		block("- ", false)
	case "row":
		w.line()
		for i, id := range n.Children {
			if c := w.nodes[id]; c != nil && !w.seen[id] {
				w.seen[id] = true
				if i > 0 {
					w.b.WriteString(" |")
				}
				w.kids(c, true, depth+1)
			}
		}
		w.line()
	case "link":
		w.put(w.link(n, name), inline)
	case "image", "img":
		if name != "" {
			w.put("[görsel: "+name+"]", inline)
		}
	case "button", "DisclosureTriangle", "DisclosureTriangleGrouped":
		w.control(n, "düğme: ", "", inline)
	case "textbox", "searchbox", "spinbutton", "combobox", "slider", "Date", "DateTime", "InputTime", "ColorWell":
		value := ""
		if v := n.Value.text(); v != "" {
			value = " = " + cut(v, 200)
		}
		w.control(n, "alan: ", value, inline)
		if n.Role.text() == "combobox" {
			w.kids(n, inline, depth)
		}
	case "checkbox", "radio", "switch", "menuitemcheckbox", "menuitemradio":
		w.control(n, "kutu: ", "", inline)
	case "MenuListPopup":
		// The options of a closed list: chosen by name, not pressed.
		w.closed = true
		w.kids(n, inline, depth)
		w.closed = false
	case "option", "menuitem", "tab":
		w.control(n, "", "", inline)
	case "Iframe":
		// Its content comes after the page, under its own heading.
	default:
		if n.prop("editable") != "" && n.prop("focusable") == "true" {
			w.control(n, "alan: ", "", inline) // a writing area made of ordinary elements
		}
		w.kids(n, inline, depth)
	}
}

func (w *axWriter) state(n *axNode) string {
	var out string
	if v := n.prop("checked"); v == "true" || v == "mixed" {
		out += ", işaretli"
	}
	if n.prop("selected") == "true" {
		out += ", seçili"
	}
	if n.prop("expanded") == "true" {
		out += ", açık"
	}
	if n.prop("disabled") == "true" {
		out += ", kapalı"
	}
	return out
}

func (w *axWriter) link(n *axNode, name string) string {
	name = cut(strings.Join(strings.Fields(name), " "), 300)
	target := n.prop("url")
	if name == "" {
		name = "adsız"
	}
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		if target == "" && n.prop("focusable") != "true" {
			return name
		}
		return fmt.Sprintf("[%s]{%d}", name, w.mark(n, ""))
	}
	text := fmt.Sprintf("[%s]{%d", name, w.mark(n, target))
	if b, err := url.Parse(w.base); err != nil || !strings.EqualFold(b.Host, u.Host) {
		text += " " + u.Host // it leaves this site
	}
	return text + "}"
}

func orDash(s string) string {
	if s = strings.Join(strings.Fields(s), " "); s == "" {
		return "adsız"
	}
	return cut(s, 200)
}

func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
