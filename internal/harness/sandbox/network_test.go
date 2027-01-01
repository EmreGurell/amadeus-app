package sandbox

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

func TestSitesOfTheList(t *testing.T) {
	t.Cleanup(func() { SetNetwork(NetworkSetting{}) })
	s, err := NetworkSetting{Network: NetworkSites}.WithSite("ornek.com", true)
	if err != nil {
		t.Fatal(err)
	}
	SetNetwork(s)
	for host, want := range map[string]bool{
		"ornek.com": true, "a.ornek.com": true, "ORNEK.com.": true, "kotuornek.com": false, "ornek.com.evil.net": false,
		"api.github.com": true, "registry.npmjs.org": true, "npmjs.org": false, "storage.googleapis.com": false, "127.0.0.1": false,
	} {
		if got := SiteAllowed(host); got != want {
			t.Errorf("%s: %v, want %v", host, got, want)
		}
	}
	// One that is always on the list is not kept twice.
	if s, _ = s.WithSite("api.github.com", true); len(s.Sites) != 1 {
		t.Errorf("sites %v", s.Sites)
	}
	for i := len(s.Sites); i < MaxSites; i++ {
		if s, err = s.WithSite(fmt.Sprintf("s%d.net", i), true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.WithSite("bir-fazla.net", true); !errors.Is(err, ErrSitesFull) {
		t.Errorf("over the limit: %v", err)
	}
	if _, err := s.WithSite("ornek.com", true); err != nil {
		t.Errorf("one already there, on a full list: %v", err)
	}
}

func TestNetworkFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "x", NetworkSettingFileName)
	if s, err := LoadNetwork(file); err != nil || s.Network != NetworkOpen {
		t.Fatalf("no file: %+v, %v", s, err)
	}
	if err := SaveNetwork(file, NetworkSetting{Network: NetworkSites, Sites: []string{"a.com"}}); err != nil {
		t.Fatal(err)
	}
	if s, err := LoadNetwork(file); err != nil || s.Network != NetworkSites || len(s.Sites) != 1 {
		t.Fatalf("saved: %+v, %v", s, err)
	}
	for _, broken := range []string{"", "[]", `{"network":"none"}`, `{"sites":["a.com"]}`, `{"network":"sites","sites":["com"]}`} {
		if err := writeSetting(file, []byte(broken)); err != nil {
			t.Fatal(err)
		}
		if s, err := LoadNetwork(file); err == nil || s.Network != NetworkSites || len(s.Sites) != 0 {
			t.Errorf("%q: %+v, %v", broken, s, err)
		}
	}
}
