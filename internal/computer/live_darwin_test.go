package computer

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Live, with the installed CuaDriver and its macOS permissions, on an app of
// the test's own whose window nobody sees (a Dock icon shows for a moment).
// It takes that window's picture, which macOS may ask the person about.
func TestComputerLive(t *testing.T) {
	if os.Getenv("COMPUTER_LIVE") != "1" {
		t.Skip("COMPUTER_LIVE is not set")
	}
	tmp := t.TempDir()
	const bundle = "local.amadeus.cuprobe"
	probe := App{Bundle: bundle, Name: "CUProbe", Path: filepath.Join(tmp, "CUProbe.app")}
	bin := filepath.Join(probe.Path, "Contents", "MacOS")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	plist := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>` + bundle + `</string><key>CFBundleExecutable</key><string>Probe</string><key>CFBundleName</key><string>CUProbe</string><key>CFBundlePackageType</key><string>APPL</string></dict></plist>`
	if err := os.WriteFile(filepath.Join(probe.Path, "Contents", "Info.plist"), []byte(plist), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][]string{{"swiftc", "-O", "testdata/probe.swift", "-o", filepath.Join(bin, "Probe")}, {"codesign", "-s", "-", "--force", probe.Path}} {
		if out, err := exec.Command(c[0], c[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	dir, err := os.MkdirTemp("/private/tmp", "cu-") // a socket's path is short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	s := New(Config{Dir: dir})
	t.Cleanup(func() {
		s.Close()
		if left, _ := filepath.Glob(filepath.Join(dir, "run-*")); len(left) > 0 {
			t.Error("left behind:", left)
		}
		if pid, _ := (System{}).PID(context.Background(), bundle); pid > 0 {
			_ = exec.Command("kill", strconv.Itoa(pid)).Run()
		}
	})
	if err := s.AllowAgent("hera", true); err != nil {
		t.Fatal(err)
	}
	s.Bind("c", "hera")
	s.Grant("c", probe, Control)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	// It never comes in front of what the person is doing.
	stop, took := make(chan struct{}), make(chan bool, 1)
	go func() {
		for front := false; ; {
			select {
			case <-stop:
				took <- front
				return
			case <-time.After(50 * time.Millisecond):
				asn, _ := exec.Command("lsappinfo", "front").Output()
				who, _ := exec.Command("lsappinfo", "info", "-only", "bundleid", strings.TrimSpace(string(asn))).Output()
				front = front || strings.Contains(string(who), bundle)
			}
		}
	}()
	began := time.Now()
	v, err := s.Open(ctx, "c", probe)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("open %s\n%s", time.Since(began).Round(time.Millisecond), v.Text)
	if !strings.Contains(v.Text, "CU-LABEL-41") || strings.Contains(v.Text, "SECRET-99") || strings.Contains(v.Text, "Kayıt") {
		t.Fatal("text")
	}
	number := func(v Sight, what string) int {
		t.Helper()
		m := regexp.MustCompile(`\{(\d+)\} ` + what).FindStringSubmatch(v.Text)
		if m == nil {
			t.Fatalf("no %s in\n%s", what, v.Text)
		}
		n, _ := strconv.Atoi(m[1])
		return n
	}
	do := func(a Act, ask bool) Sight {
		t.Helper()
		at := time.Now()
		step, err := s.Plan(ctx, "c", a)
		if err != nil || step.Ask != ask {
			t.Fatalf("plan %+v: %+v %v", a, step, err)
		}
		v, err := s.Do(ctx, "c", a, step)
		if err != nil {
			t.Fatalf("do %+v: %v", a, err)
		}
		t.Logf("%s %s", a.Kind, time.Since(at).Round(time.Millisecond))
		return v
	}
	if v = do(Act{Kind: Press, Element: number(v, `Button "Say"`)}, false); !strings.Contains(v.Text, "BASILDI-1") {
		t.Fatal(v.Text)
	}
	if v = do(Act{Kind: Press, Element: number(v, `Button "Sil"`)}, true); !strings.Contains(v.Text, "BASILDI-2") {
		t.Fatal(v.Text)
	}
	if v = do(Act{Kind: Fill, Fields: []Field{{number(v, `TextField = "ilk"`), "yeni ışık {3}"}}}, false); !strings.Contains(v.Text, "yeni ışık (3)") {
		t.Fatal(v.Text)
	}
	var no *RefusedError
	if _, err := s.Plan(ctx, "c", Act{Kind: Fill, Fields: []Field{{number(v, `TextField = ""`), "x"}}}); !errors.As(err, &no) {
		t.Fatal("wrote in a password field:", err)
	}
	// The app's menus: read without running anything, and run behind.
	if _, items, err := s.Menu(ctx, "c", []string{"Dosya"}); err != nil || !strings.Contains(items, "Yeni Kayıt") {
		t.Fatal(items, err)
	}
	if _, items, err := s.Menu(ctx, "c", []string{"Dosya", "Yeni Kayıt"}); err != nil || items != "" {
		t.Fatal(items, err)
	}
	if v = do(Act{Kind: Menu, Element: -1, Path: []string{"Dosya", "Yeni Kayıt"}}, false); !strings.Contains(v.Text, "MENU-3") {
		t.Fatal(v.Text)
	}
	// A place in the picture: pressed once, where it was, in a picture made
	// smaller too.
	for i, edge := range []int{1568, 420} {
		longEdge = edge
		shot, err := s.Look(ctx, "c", probe, 0, true)
		if err != nil {
			t.Fatal(err)
		}
		k := float64(shot.W) / 420
		v = do(Act{Kind: Point, Element: -1, X: 370 * k, Y: 182 * k}, true)
		if want := "NOKTA-" + strconv.Itoa(4+i) + "-40-110"; !strings.Contains(v.Text, want) {
			t.Fatal(shot.W, shot.H, v.Text)
		}
	}
	longEdge = 1568
	do(Act{Kind: Key, Key: "Escape", Element: -1}, false)
	do(Act{Kind: Scroll, Element: -1, Screens: 1, Down: true}, false)
	if live := s.Live("c"); !live.Open || !live.Done || live.App != "CUProbe" || live.Doing != Scroll {
		t.Fatalf("%+v", live)
	}
	if err := s.Take(ctx, "c"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Look(ctx, "c", probe, 0, false); !errors.Is(err, ErrHuman) {
		t.Fatal("read after it was stopped:", err)
	}
	if err := s.Release(ctx, "c"); err != nil {
		t.Fatal(err)
	}
	if v, err = s.Look(ctx, "c", probe, 0, false); err != nil {
		t.Fatal(err)
	}
	if front, idle, err := (System{}).Person(ctx); err != nil || front == "" || idle <= 0 {
		t.Fatal("the person:", front != "", idle, err)
	}
	// Where Stage Manager is on, the window goes small to the side: said, not shown.
	do(Act{Kind: Menu, Element: -1, Path: []string{"Dosya", "Kenara Al"}}, false)
	time.Sleep(2 * time.Second)
	if _, err := s.Look(ctx, "c", probe, 0, true); err != nil && !errors.Is(err, ErrShrunk) {
		t.Fatal(err)
	} else {
		t.Log("beside:", err)
	}
	close(stop)
	if <-took {
		t.Fatal("the app came to the front")
	}
	// The driver's own second wall: an app outside the manifest, asked for past
	// the service's checks.
	if finder, _ := (System{}).PID(ctx, "com.apple.finder"); finder > 0 {
		if r, err := s.driver.Call(ctx, "list_windows", map[string]any{"pid": finder}); err != nil || r.Refused != "bounded_resource_outside_manifest" {
			t.Fatal("the manifest let another app through:", r.Refused, err)
		}
		if r, err := s.driver.Call(ctx, "list_windows", map[string]any{}); err != nil || r.Refused == "" {
			t.Fatal("the manifest let every window through:", err)
		}
	}
}
