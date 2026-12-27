package computer

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"amadeus/internal/browser"
)

// Act is one step in the window last looked at.
type Act struct {
	Kind    string
	Element int // press, key, scroll; -1: none
	Fields  []Field
	Key     string
	Down    bool
	Screens int
	X, Y    float64  // point: in the last picture
	Path    []string // menu: from the bar to the item
}

type Field struct {
	Element int
	Text    string
}

const (
	Press  = "press"
	Fill   = "fill"
	Key    = "key"
	Scroll = "scroll"
	Point  = "point"
	Menu   = "menu"
)

// Step is what an act turned out to be once the window was looked at.
type Step struct {
	App    App
	Window string // its title
	Ask    bool
	Why    string
	Name   string // the element's own words
	Near   string
	was    []element
	of     *seen // the reading its numbers are of
	at     time.Time
	// point: the driver's name for the picture the place was last checked in.
	capture string
}

type RefusedError struct{ why string }

func (e *RefusedError) Error() string { return e.why }

func refused(format string, args ...any) error { return &RefusedError{fmt.Sprintf(format, args...)} }

// Keys are what key may press, by the driver's names.
var Keys = map[string]string{"Enter": "return", "Escape": "escape", "Tab": "tab", "ArrowUp": "up", "ArrowDown": "down", "ArrowLeft": "left", "ArrowRight": "right", "PageUp": "pageup", "PageDown": "pagedown"}

// answers are whole names that say yes to something named elsewhere, and
// deeds the beginnings of the words that do something outside the window
// (beside the browser's own list, browser.SoundsRisky).
var (
	answers = []string{"tamam", "ok", "evet", "yes", "devam", "devam et", "continue", "uygula", "apply", "bitti", "done", "izin ver", "allow", "ara", "call", "aç", "open", "başlat", "start", "çalıştır", "run", "geri al", "ilet"}
	deeds   = []string{"yükle", "kur", "install", "güncelle", "update", "değiştir", "replace", "sıfırla", "reset", "boşalt", "empty", "çöp", "trash", "çık", "quit", "log", "oturum", "arşiv", "archive", "forward", "yanıtla", "reply", "katıl", "join", "bağlan", "connect", "yazdır", "print", "sesli", "görüntülü", "facetime", "taşı", "move", "yapıştır", "paste", "kes", "cut", "undo", "revert", "engelle", "block", "biçimlendir", "erase", "format", "discard", "dışa", "export", "başlat", "submit", "bağış", "donate", "oluştur", "create", "davet", "invite", "geri yükle", "restore"}
)

func begins(name string, with []string) bool {
	for _, w := range strings.FieldsFunc(fold(name), func(r rune) bool { return strings.ContainsRune(" .,:;!?/()[]-–—'’\"…", r) }) {
		if slices.ContainsFunc(with, func(s string) bool { return strings.HasPrefix(w, fold(s)) }) {
			return true
		}
	}
	return false
}

func whole(name string, of []string) bool {
	n := strings.Trim(fold(name), " .…")
	return slices.ContainsFunc(of, func(s string) bool { return n == fold(s) })
}

func matters(name string) bool {
	return browser.SoundsRisky(name) || whole(name, answers) || begins(name, deeds)
}

// CheckAct is what is wrong with a whatever the window shows.
func CheckAct(a Act) error {
	switch a.Kind {
	case Press:
		if a.Element < 0 {
			return refused("press için element ver")
		}
	case Fill:
		if len(a.Fields) == 0 || len(a.Fields) > 20 {
			return refused("fill için 1-20 alan ver")
		}
		for _, f := range a.Fields {
			if f.Element < 0 || len(f.Text) > 20_000 || strings.ContainsRune(f.Text, 0) {
				return refused("fill alanı geçersiz")
			}
		}
	case Key:
		if Keys[a.Key] == "" {
			return refused("bu tuş desteklenmiyor")
		}
		if a.Key == "Enter" && a.Element < 0 {
			return refused("Enter için element ver: hangi alandayken basılacağı bilinmeli")
		}
	case Scroll:
		if a.Screens < 1 || a.Screens > 10 {
			return refused("screens 1 ile 10 arasında olmalı")
		}
	case Point: // judged against the picture
	case Menu:
		return checkMenu(a.Path, 2)
	default:
		return refused("action press, fill, key, scroll, point ya da menu olmalı")
	}
	return nil
}

var pressable = []string{"Button", "CheckBox", "RadioButton", "PopUpButton", "MenuButton", "MenuItem", "Tab", "TabGroup", "DisclosureTriangle", "Cell", "Row", "StaticText", "Image", "Link", "TextField", "TextArea", "SearchField", "ComboBox", "Group", "Switch", "Incrementor", "List", "Outline", "Heading", "SegmentedControl", "Checkbox", "ColorWell", "DateField"}

// writable are the fields fill writes into.
func (e element) writable() bool {
	switch e.Role {
	case "TextField", "TextArea", "SearchField", "ComboBox", "PopUpButton", "DateField", "SecureTextField":
		return true
	}
	return false
}

// judge decides what an act is: refused, free, or the person's to answer. The
// person has already given the bot the app; what reaches beyond the window
// (sending, deleting, buying) or cannot be told from its name is asked.
func judge(a Act, find func(int) (element, error)) (Step, error) {
	var s Step
	ask := func(why string) { s.Ask, s.Why = true, why }
	at := func(n int) (element, error) {
		e, err := find(n)
		if err != nil {
			return e, err
		}
		if !e.Enabled {
			return e, refused("{%d} şu an kapalı (uygulama kullandırmıyor)", n)
		}
		s.was = append(s.was, e)
		s.Name, s.Near = e.Label, e.near
		return e, nil
	}
	switch a.Kind {
	case Press:
		e, err := at(a.Element)
		switch {
		case err != nil:
			return s, err
		case !slices.Contains(pressable, e.Role):
			return s, refused("{%d} basılacak bir öğe değil (%s)", a.Element, e.Role)
		case e.Role == "Link":
			ask("bağlantı senin tarayıcında ya da başka bir uygulamada açılabilir")
		case e.writable(): // only puts the cursor there, or opens the list
		case e.Label == "":
			ask("öğenin adı yok, ne yaptığı belli değil")
		case matters(e.Label):
			ask("bu adla bir düğme gönderebilir, silebilir ya da başka bir şeyi değiştirebilir")
		}
	case Fill:
		over := 0
		for _, f := range a.Fields {
			e, err := at(f.Element)
			switch {
			case err != nil:
				return s, err
			case e.Secret:
				return s, refused("parola, kart ve doğrulama kodu alanlarını bot doldurmaz; bunu kullanıcı kendisi yapar")
			case !e.writable():
				return s, refused("{%d} yazılacak bir alan değil (%s)", f.Element, e.Role)
			case e.Role == "TextArea" && strings.TrimSpace(e.Value) != "":
				over++
			}
		}
		if over > 0 {
			ask("alandaki yazının tamamı silinip yerine yenisi yazılacak")
		}
	case Key:
		if a.Element >= 0 {
			e, err := at(a.Element)
			if err != nil {
				return s, err
			}
			if e.Secret {
				return s, refused("parola, kart ve doğrulama kodu alanlarını bot göndermez; bunu kullanıcı kendisi yapar")
			}
			if a.Key == "Enter" && e.Role != "SearchField" {
				ask("Enter yazılanı gönderebilir ya da seçili olanı açabilir")
			}
		}
	case Scroll:
		if a.Element >= 0 {
			if _, err := at(a.Element); err != nil {
				return s, err
			}
		}
	}
	return s, nil
}
