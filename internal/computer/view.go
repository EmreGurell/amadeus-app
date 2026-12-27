package computer

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// Window is one window of the app that was asked for.
type Window struct {
	ID       int    `json:"window_id"`
	PID      int    `json:"pid"`
	Title    string `json:"title"`
	OnScreen bool   `json:"is_on_screen"`
	Z        *int   `json:"z_index"`
	Bounds   struct {
		W float64 `json:"width"`
		H float64 `json:"height"`
	} `json:"bounds"`
}

// element is one thing of a window that can be used, by the number the bot
// reads in front of it.
type element struct {
	Token   string
	Role    string // without the leading AX
	Label   string
	Value   string
	Secret  bool
	Enabled bool
	near    string  // the words around it
	x, y    float64 // in its window
	shot    box     // in its window's picture
}

// box is a place in a window's picture.
type box struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

func (b box) holds(x, y float64) bool { return x >= b.X && y >= b.Y && x < b.X+b.W && y < b.Y+b.H }

// view is the inside of a window at one reading.
type view struct {
	text     string
	elements map[int]element
	menus    []string // the app's own, in the bar
	picture  []byte
	mime     string
	capture  string // the driver's name for the picture
	w, h     float64
	frame    box // the window in its picture; none when it was not told
}

// shrunk reports whether the picture is of a window Stage Manager keeps small
// at the side: nothing in it can be read, and a click would land elsewhere.
func (v view) shrunk() bool { return v.w > 0 && v.frame.W > 1.5*v.w }

// exact reports whether a place in the picture is that place in the window.
func (v view) exact() bool {
	return v.w > 0 && abs(v.frame.X) < 3 && abs(v.frame.Y) < 3 && abs(v.frame.W-v.w) < 3 && abs(v.frame.H-v.h) < 3
}

// at is the smallest thing the window tells of at a place in its picture.
func (v view) at(x, y float64) (element, bool) {
	best, found := element{}, false
	for _, e := range v.elements {
		if e.Role != "Window" && e.shot.holds(x, y) && (!found || e.shot.W*e.shot.H < best.shot.W*best.shot.H) {
			best, found = e, true
		}
	}
	return best, found
}

// same reports whether e is still what was read: a number alone is not, after
// a list moved up by a line.
func (e element) same(o element) bool {
	return e.Role == o.Role && e.Label == o.Label && e.Secret == o.Secret && e.near == o.near &&
		abs(e.x-o.x) < 2 && abs(e.y-o.y) < 2
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

// windowsOf are pid's windows in a list_windows answer; one of another process
// in it is an answer to something else, and nothing of it is used.
func windowsOf(r Reply, pid int) ([]Window, error) {
	var all struct {
		Windows []Window `json:"windows"`
	}
	if err := json.Unmarshal(r.Data, &all); err != nil {
		return nil, fmt.Errorf("computer: window list: %w", err)
	}
	for _, w := range all.Windows {
		if w.PID != pid {
			return nil, fmt.Errorf("computer: the driver answered for another app")
		}
	}
	return all.Windows, nil
}

type rawState struct {
	WindowID int    `json:"window_id"`
	PID      int    `json:"pid"`
	Tree     string `json:"tree_markdown"`
	Degraded string `json:"degraded_reason"`
	Partial  bool   `json:"truncated"`
	Capture  string `json:"capture_id"`
	Space    struct {
		W float64 `json:"width"`
		H float64 `json:"height"`
	} `json:"coordinate_space"`
	Elements []struct {
		Index   int    `json:"element_index"`
		Token   string `json:"element_token"`
		Role    string `json:"role"`
		Label   string `json:"label"`
		Value   string `json:"value"`
		Says    string `json:"value_description"`
		Enabled *bool  `json:"enabled"`
		Frame   struct {
			X float64 `json:"x"`
			Y float64 `json:"y"`
		} `json:"frame"`
		Shot box `json:"screenshot_frame"`
	} `json:"elements"`
}

var (
	reTreeLine = regexp.MustCompile(`^( *)- (?:\[(\d+)\] )?AX(\w+)(.*)$`)
	reActions  = regexp.MustCompile(` \[actions=\[[\w,]*\]\]$`)
	// A number in braces is ours alone: the window's own braces are not.
	braces = strings.NewReplacer("{", "(", "}", ")")
	// secretWords name a field the bot neither fills nor sends (as the browser's).
	secretWords = regexp.MustCompile(`(?i)passw|parola|şifre|passcode|card.?n(o|um)|credit.?card|kart.?n(o|um)|kredi kart|\bcv[cv]2?\b|\botp\b|\bpin\b|one.?time|(verification|security|auth\w*|sms).?code|(doğrulama|güvenlik|onay|sms).?kod`)
)

// unmarked is s without the signs no font writes: macOS puts one for every
// letter of a password field, which would tell its length.
func unmarked(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Co, r) {
			return -1
		}
		return r
	}, s)
}

type treeLine struct {
	depth, index int
	text         string
}

// readState turns the driver's answer into the text the bot reads and what
// each number in it is. The menu bar is left out: its Apple menu names what
// was open in other apps.
func readState(data json.RawMessage, pid, window int) (view, error) {
	var raw rawState
	if err := json.Unmarshal(data, &raw); err != nil {
		return view{}, fmt.Errorf("computer: window answer: %w", err)
	}
	if raw.PID != pid || raw.WindowID != window {
		return view{}, fmt.Errorf("computer: the driver answered for another window")
	}
	if strings.HasPrefix(raw.Degraded, "ax_window_unresolved") {
		return view{}, ErrNotReady
	}
	var lines []treeLine
	hidden := -1 // the depth of the menu bar being left out
	for _, l := range strings.Split(unmarked(raw.Tree), "\n") {
		m := reTreeLine.FindStringSubmatch(l)
		if m == nil {
			if hidden < 0 && strings.TrimSpace(l) != "" && len(lines) > 0 { // a text of several lines
				lines[len(lines)-1].text += "\n" + strings.Repeat("  ", lines[len(lines)-1].depth+1) + strings.TrimSpace(braces.Replace(l))
			}
			continue
		}
		depth := len(m[1]) / 2
		if hidden >= 0 && depth > hidden {
			continue
		}
		hidden = -1
		if m[3] == "MenuBar" {
			hidden = depth
			continue
		}
		line := treeLine{depth: depth, index: -1, text: m[3] + braces.Replace(reActions.ReplaceAllString(m[4], ""))}
		if m[2] != "" {
			_, _ = fmt.Sscan(m[2], &line.index)
		}
		lines = append(lines, line)
	}
	at := map[int]int{}
	var b strings.Builder
	for i, l := range lines {
		b.WriteString(strings.Repeat("  ", l.depth))
		if l.index >= 0 {
			at[l.index] = i
			fmt.Fprintf(&b, "{%d} ", l.index)
		}
		b.WriteString(l.text + "\n")
	}
	if raw.Partial {
		b.WriteString("(pencere çok kalabalık: devamı okunamadı)\n")
	}
	elements := map[int]element{}
	v := view{elements: elements, capture: raw.Capture, w: raw.Space.W, h: raw.Space.H}
	var ox, oy float64
	for _, e := range raw.Elements {
		if e.Role == "AXWindow" || e.Role == "AXSheet" || e.Role == "AXDialog" {
			ox, oy = e.Frame.X, e.Frame.Y
			v.frame = e.Shot
			break
		}
	}
	for _, e := range raw.Elements {
		if name := menuName(e.Label); e.Role == "AXMenuBarItem" && !closedMenu(name) {
			v.menus = append(v.menus, name)
		}
		i, ok := at[e.Index]
		if !ok || e.Token == "" {
			continue
		}
		el := element{Token: e.Token, Role: strings.TrimPrefix(e.Role, "AX"), Label: strings.TrimSpace(unmarked(e.Label)), Value: unmarked(e.Value),
			Enabled: e.Enabled == nil || *e.Enabled, near: around(lines, i), x: e.Frame.X - ox, y: e.Frame.Y - oy, shot: e.Shot}
		if el.Role == "Window" { // it may be anywhere on the screen
			el.x, el.y = 0, 0
		}
		if el.writable() && el.Label == strings.TrimSpace(el.Value) {
			el.Label = "" // a field without a name repeats what is in it
		}
		el.Secret = strings.Contains(strings.ToLower(e.Says), "secure") || strings.Contains(el.Role, "Secure") || (el.writable() && unmarked(e.Value) != e.Value) || (el.writable() && secretWords.MatchString(el.Label+" "+e.Says))
		elements[e.Index] = el
	}
	v.text = b.String()
	return v, nil
}

// around is what stands beside line i: the words of the smallest part of the
// window that has more in it than the line itself.
func around(lines []treeLine, i int) string {
	top := i
	for d := lines[i].depth; d > 0; {
		j := top - 1
		for j >= 0 && lines[j].depth >= d {
			j--
		}
		if j < 0 {
			break
		}
		top, d = j, lines[j].depth
		var words []string
		for k := top; k < len(lines) && (k == top || lines[k].depth > d); k++ {
			// The line itself is left out: a field being typed in is still that field.
			if _, says, ok := strings.Cut(lines[k].text, " "); ok && k != i && d > 0 {
				words = append(words, strings.Trim(says, `= "`))
			}
		}
		if s := strings.Join(words, " · "); strings.TrimSpace(s) != "" {
			if r := []rune(s); len(r) > 200 {
				s = string(r[:200])
			}
			return s
		}
	}
	return ""
}

// front is the window a person would call the app's: the frontmost on the
// screen, else the first with a title.
func front(all []Window) (Window, bool) {
	best, found := Window{}, false
	for _, w := range all {
		if !w.OnScreen || w.Bounds.W < 40 || w.Bounds.H < 40 {
			continue
		}
		if !found || (w.Z != nil && (best.Z == nil || *w.Z > *best.Z)) {
			best, found = w, true
		}
	}
	if found {
		return best, true
	}
	for _, w := range all {
		if w.Title != "" {
			return w, true
		}
	}
	return Window{}, false
}
