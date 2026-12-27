package computer

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"image"
	"image/png"
	"regexp"
	"slices"
	"strings"

	"amadeus/internal/browser"
)

// Two ways to use what a window's words do not tell of (H9.1i): a place in its
// picture, and the app's own menus.

var (
	ErrNothingShot = errors.New("önce Computer action=screenshot ile pencerenin görüntüsünü al; point onun üstündeki yeri ister")
	ErrMoved       = errors.New("pencerenin o yeri artık görüntüdeki gibi değil; action=screenshot ile yeniden bak")
	ErrShrunk      = errors.New("pencere Sahne Yöneticisi'nin kenarında küçülmüş duruyor, görüntüsü okunmuyor; action=read yazılarını yine okur ve numaralarla basabilirsin. Görüntü şartsa kullanıcıdan uygulamayı öne getirmesini iste (sohbetteki uygulama kartında \"Göster\")")
	ErrNotExact    = errors.New("bu pencerede görüntüdeki yer ile gerçek yer tutmuyor, noktaya basılamıyor; action=read'in verdiği numaraları kullan")
)

// longEdge is the picture's longest side: more would be made smaller on its
// way to the model, and its places would be others.
var longEdge = 1568

// aim is what a point is about: the place still has to look as the bot saw it.
func (v view) aim(was *seen, a Act) (Step, error) {
	var s Step
	switch {
	case v.shrunk():
		return s, ErrShrunk
	case !v.exact() || v.capture == "":
		return s, ErrNotExact
	case !(box{0, 0, was.w, was.h}).holds(a.X, a.Y):
		return s, refused("bu yer görüntünün dışında; görüntü %.0f x %.0f piksel", was.w, was.h)
	case !sameSpot(was.picture, v.picture, int(a.X), int(a.Y)):
		return s, ErrMoved
	}
	if e, ok := v.at(a.X, a.Y); ok {
		s.Name, s.Near = e.Label, e.near
		s.was = append(s.was, e)
	}
	s.Ask, s.Why, s.capture = true, place(a.X/v.w, a.Y/v.h), v.capture
	return s, nil
}

func place(x, y float64) string {
	third := func(f float64, a, b, c string) string {
		return []string{a, b, c}[min(2, max(0, int(f*3)))]
	}
	row, col := third(y, "üst", "orta", "alt"), third(x, "sol", "orta", "sağ")
	if row == "orta" && col == "orta" {
		return "pencerenin ortası"
	}
	return "pencerenin " + row + " " + col + " bölümü"
}

// sameSpot reports whether two pictures of a window show the same thing around
// a place. A blinking cursor may differ, another button may not.
func sameSpot(a, b []byte, x, y int) bool {
	was, err := png.Decode(bytes.NewReader(a))
	if err != nil {
		return false
	}
	now, err := png.Decode(bytes.NewReader(b))
	if err != nil || was.Bounds() != now.Bounds() {
		return false
	}
	const around, close, much = 20, 8, 24 << 8
	spot := image.Rect(x-around, y-around, x+around, y+around).Intersect(was.Bounds())
	other, here := 0, 0
	for py := spot.Min.Y; py < spot.Max.Y; py++ {
		for px := spot.Min.X; px < spot.Max.X; px++ {
			r, g, b, _ := was.At(px, py).RGBA()
			r2, g2, b2, _ := now.At(px, py).RGBA()
			if apart(r, r2) > much || apart(g, g2) > much || apart(b, b2) > much {
				other++
				if max(px-x, x-px, py-y, y-py) <= close { // what is pressed itself
					here++
				}
			}
		}
	}
	return !spot.Empty() && here <= 4 && other*20 <= spot.Dx()*spot.Dy()
}

func apart(a, b uint32) uint32 { return max(a, b) - min(a, b) }

func menuName(s string) string { return strings.TrimSpace(unmarked(s)) }

// closedMenu names the menus that are not the app's: Apple's holds the Mac's
// own commands and what was open in other apps, Services sends to other apps.
func closedMenu(name string) bool {
	return name == "" || whole(name, []string{"apple", "hizmetler", "servisler", "services"})
}

func checkMenu(path []string, least int) error {
	if len(path) < least || len(path) > 6 {
		return refused("menu için path ver: menünün adından öğeye kadar %d-6 ad", least)
	}
	for _, p := range path {
		if len(p) > 200 || strings.ContainsRune(p, 0) || strings.TrimSpace(p) == "" {
			return refused("menu yolu geçersiz")
		}
		if closedMenu(menuName(p)) {
			return refused("Apple ve Hizmetler menüleri botlara kapalı")
		}
	}
	return nil
}

func (v view) hasMenu(name string) error {
	if !slices.Contains(v.menus, menuName(name)) {
		return refused("uygulamanın böyle bir menüsü yok; menüleri: %s", braces.Replace(strings.Join(v.menus, ", ")))
	}
	return nil
}

// choose is what a menu's item would do, by the names on the way to it.
func (v view) choose(path []string) (Step, error) {
	s := Step{Name: strings.Join(path, " > ")}
	if err := v.hasMenu(path[0]); err != nil {
		return s, err
	}
	if browser.SoundsRisky(path[0]) || slices.ContainsFunc(path[1:], func(n string) bool { return matters(n) || begins(n, closes) }) {
		s.Ask, s.Why = true, "bu adla bir menü öğesi gönderebilir, silebilir ya da başka bir şeyi değiştirebilir"
	}
	return s, nil
}

// closes begin what ends a whole window or app from its menu.
var closes = []string{"kapat", "close"}

// noItem is asked for to have a menu's items told: the driver runs nothing on
// a path it does not find, and no app can have this name in a menu, since it
// is another each time.
const noItem = "amadeus-yok-"

var reItems = regexp.MustCompile(`Items there: ([^\n]*)`)

// Menu tells what is in a menu of the window read last, opening nothing; the
// menus themselves for an empty path.
func (s *Service) Menu(ctx context.Context, id string, path []string) (App, string, error) {
	was := s.lastSeen(id, Menu)
	if was == nil {
		return App{}, "", ErrNothingRead
	}
	if len(path) > 0 {
		if err := checkMenu(path, 1); err != nil {
			return was.app, "", err
		}
	}
	if err := s.Access(id, was.app, View); err != nil {
		return was.app, "", err
	}
	release, err := s.take(ctx, id)
	if err != nil {
		return was.app, "", err
	}
	defer release()
	s.note(id, was.app, "read", "")
	v, err := s.read(ctx, id, was.app, was.pid, was.window.ID, false)
	if err != nil {
		return was.app, "", err
	}
	said := strings.Join(v.menus, "\n")
	if len(path) > 0 {
		if err := v.hasMenu(path[0]); err != nil {
			return was.app, "", err
		}
		r, err := s.call(ctx, id, was.app, View, "invoke_menu", map[string]any{"pid": was.pid, "window_id": was.window.ID, "path": append(slices.Clone(path), noItem+rand.Text())})
		if err != nil {
			return was.app, "", err
		}
		if r.Refused != "menu_path_unavailable" {
			return was.app, "", driverSaid(r)
		}
		said = ""
		if m := reItems.FindStringSubmatch(r.Text); m != nil {
			said = unmarked(m[1])
		}
	}
	if err := s.Access(id, was.app, View); err != nil {
		return was.app, "", err
	}
	s.did(id)
	return was.app, said, nil
}
