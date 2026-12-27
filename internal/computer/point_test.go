package computer

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"slices"
	"strings"
	"testing"
)

// picture is a window's: white, with one black square where at says.
func picture(w int, at *image.Point) []byte {
	m := image.NewGray(image.Rect(0, 0, w, 400))
	for i := range m.Pix {
		m.Pix[i] = 255
	}
	if at != nil {
		for y := range 30 {
			for x := range 30 {
				m.SetGray(at.X+x, at.Y+y, color.Gray{})
			}
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, m)
	return b.Bytes()
}

func point(x, y float64) Act { return Act{Kind: Point, Element: -1, X: x, Y: y} }

func TestPoint(t *testing.T) {
	s, d, _ := newTest(t)
	s.Grant("c", notes, Control)
	if _, err := s.Look(ctx, "c", notes, 0, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Plan(ctx, "c", point(300, 300)); !errors.Is(err, ErrNothingShot) {
		t.Fatal("a place in no picture:", err)
	}
	v, err := s.Look(ctx, "c", notes, 0, true)
	if err != nil || v.W != 500 || v.H != 400 || len(v.Image) == 0 {
		t.Fatal(v.W, v.H, err)
	}
	step, err := s.Plan(ctx, "c", point(300, 300))
	if err != nil || !step.Ask || step.Name != "" || step.Why != "pencerenin alt orta bölümü" {
		t.Fatalf("%+v %v", step, err)
	}
	if _, err := s.Do(ctx, "c", point(300, 300), step); err != nil {
		t.Fatal(err)
	}
	// The place goes with the picture made just before, not the bot's.
	if got := d.did("click"); len(got) != 1 || !strings.Contains(got[0], `"x":300`) || strings.Contains(got[0], "element_token") || strings.Contains(got[0], step.capture) || !strings.Contains(got[0], `"capture_id":"cap`) {
		t.Fatal(got)
	}
	// What the window tells of the place is on the card, and has to stay so.
	if step, err = s.Plan(ctx, "c", point(30, 90)); err != nil || step.Name != "Sil" || !strings.Contains(step.Near, "Ayşe") {
		t.Fatalf("%+v %v", step, err)
	}
	d.tree = strings.Replace(tree, "Ayşe", "Mehmet", 1)
	if _, err := s.Do(ctx, "c", point(30, 90), step); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	d.tree = tree
	// Something else came there while the card was open.
	if step, err = s.Plan(ctx, "c", point(300, 300)); err != nil {
		t.Fatal(err)
	}
	d.pic = picture(500, &image.Point{X: 290, Y: 290})
	if _, err := s.Do(ctx, "c", point(300, 300), step); !errors.Is(err, ErrMoved) {
		t.Fatal(err)
	}
	if _, err := s.Plan(ctx, "c", point(100, 300)); err != nil { // elsewhere it is as it was
		t.Fatal(err)
	}
	mark := picture(500, nil)
	for w, same := range map[int]bool{1: true, 6: false} { // a dot is nothing, another small sign is
		m, _ := png.Decode(bytes.NewReader(mark))
		for y := range w {
			for x := range w {
				m.(*image.Gray).SetGray(297+x, 297+y, color.Gray{})
			}
		}
		var b bytes.Buffer
		_ = png.Encode(&b, m)
		if sameSpot(mark, b.Bytes(), 300, 300) != same {
			t.Fatal(w)
		}
	}
	var no *RefusedError
	for _, p := range [][2]float64{{500, 10}, {10, 400}, {-1, 5}} {
		if _, err := s.Plan(ctx, "c", point(p[0], p[1])); !errors.As(err, &no) {
			t.Fatal(p, err)
		}
	}
	// A picture of one window says nothing of another.
	if _, err := s.Look(ctx, "c", notes, 5, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Plan(ctx, "c", point(100, 300)); !errors.Is(err, ErrNothingShot) {
		t.Fatal(err)
	}
	if len(d.did("click")) != 1 {
		t.Fatal(d.did("click"))
	}
}

func TestAWindowKeptSmallAtTheSide(t *testing.T) {
	s, d, _ := newTest(t)
	s.Grant("c", notes, Control)
	if _, err := s.Look(ctx, "c", notes, 0, true); err != nil {
		t.Fatal(err)
	}
	d.wide, d.pic = 110, picture(110, nil)
	if v, err := s.Look(ctx, "c", notes, 0, true); !errors.Is(err, ErrShrunk) || v.Image != nil {
		t.Fatal(err)
	}
	if _, err := s.Plan(ctx, "c", point(100, 300)); !errors.Is(err, ErrShrunk) {
		t.Fatal(err)
	}
	if _, err := s.Look(ctx, "c", notes, 0, false); err != nil { // its words are read as ever
		t.Fatal(err)
	}
	d.wide = 480
	if _, err := s.Plan(ctx, "c", point(100, 300)); !errors.Is(err, ErrNotExact) {
		t.Fatal(err)
	}
}

func TestMenus(t *testing.T) {
	s, d, _ := newTest(t)
	s.Grant("c", notes, View)
	if _, _, err := s.Menu(ctx, "c", nil); !errors.Is(err, ErrNothingRead) {
		t.Fatal(err)
	}
	v, err := s.Look(ctx, "c", notes, 0, false)
	if err != nil || !slices.Equal(v.Menus, []string{"Dosya"}) {
		t.Fatal(v.Menus, err)
	}
	if _, items, err := s.Menu(ctx, "c", []string{"Dosya"}); err != nil || items != `"Yeni", "Sil"` {
		t.Fatal(items, err)
	}
	if got := d.did("invoke_menu"); len(got) != 1 || !strings.Contains(got[0], "amadeus-yok") {
		t.Fatal("it ran an item to read the menu:", got)
	}
	menu := func(path ...string) Act { return Act{Kind: Menu, Element: -1, Path: path} }
	if _, err := s.Plan(ctx, "c", menu("Dosya", "Yeni")); !errors.Is(err, ErrNeedsAsk) {
		t.Fatal("run with leave to look only:", err)
	}
	s.Grant("c", notes, Control)
	for path, ask := range map[string]bool{"Dosya/Yeni": false, "Dosya/Sil": true, "Dosya/Gönder/Mail": true, "Dosya/Tümünü Kapat": true, "Dosya/Close": true, "Dosya/Notlar'dan Çık": true} {
		if step, err := s.Plan(ctx, "c", menu(strings.Split(path, "/")...)); err != nil || step.Ask != ask {
			t.Errorf("%s: %+v %v", path, step, err)
		}
	}
	var no *RefusedError
	for _, path := range []string{"Apple/Uyut", "Dosya/Services/X", "Dosya/Hizmetler", "Yok/Yeni", "Dosya", "Dosya/ /x"} {
		if _, err := s.Plan(ctx, "c", menu(strings.Split(path, "/")...)); !errors.As(err, &no) {
			t.Errorf("%s: %v", path, err)
		}
		if _, _, err := s.Menu(ctx, "c", strings.Split(path, "/")); path != "Dosya" && !errors.As(err, &no) {
			t.Errorf("list %s: %v", path, err)
		}
	}
	n := len(d.did("invoke_menu"))
	step, err := s.Plan(ctx, "c", menu("Dosya", "Yeni"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(ctx, "c", menu("Dosya", "Yeni"), step); err != nil || len(d.did("invoke_menu")) != n+1 {
		t.Fatal(err)
	}
	if l := s.Live("c"); l.Doing != Menu || l.Name != "Dosya > Yeni" || !l.Done {
		t.Fatalf("%+v", l)
	}
}
