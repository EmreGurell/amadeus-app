package sandbox

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfigureProbesInEveryModeAndKeepsTheAnswer(t *testing.T) {
	t.Cleanup(func() { Configure(Config{}) })
	calls := 0
	defer SetProbeForTest(func() (bool, string) { calls++; return false, "no cage here" })()

	Configure(Config{Mode: Off})
	if calls != 1 {
		t.Fatalf("off must probe once at start, probed %d times", calls)
	}
	if ok, why := Available(); ok || why != "no cage here" {
		t.Errorf("Available() = %v, %q; want false, the probe's reason", ok, why)
	}
	// Off still means no cage and no marks: the state stays off.
	if st, _ := Status(); st != StateOff {
		t.Errorf("off: state = %q", st)
	}
}

func TestSetModeSwitchesWithoutProbingAgain(t *testing.T) {
	t.Cleanup(func() { Configure(Config{}) })
	calls := 0
	defer SetProbeForTest(func() (bool, string) { calls++; return true, "" })()
	Configure(Config{Mode: Off, Keychain: KeychainAllow})

	SetMode(Auto)
	if st, _ := Status(); st != StateOn {
		t.Fatalf("after SetMode(auto): state = %q, want on", st)
	}
	if got := Current(); got.Mode != Auto || got.Keychain != KeychainAllow {
		t.Errorf("Current() = %+v: the mode changes, the keychain stays", got)
	}
	SetMode(Off)
	if st, _ := Status(); st != StateOff {
		t.Fatalf("after SetMode(off): state = %q, want off", st)
	}
	if calls != 1 {
		t.Errorf("the probe ran %d times, want 1 (once, at start)", calls)
	}
}

func TestSetModeAutoWhereTheCageCannotBeBuiltIsUnavailable(t *testing.T) {
	t.Cleanup(func() { Configure(Config{}) })
	defer SetProbeForTest(func() (bool, string) { return false, "nope" })()
	Configure(Config{Mode: Off})
	SetMode(Auto)
	if st, why := Status(); st != StateUnavailable || why != "nope" {
		t.Errorf("auto + no cage: %q, %q", st, why)
	}
}

func TestSourceDefaultsToDefaultAndIsSettable(t *testing.T) {
	t.Cleanup(func() { Configure(Config{}); SetSource(SourceDefault) })
	Configure(Config{})
	if Source() != SourceDefault {
		t.Errorf("source = %q, want default", Source())
	}
	SetSource(SourceSetting)
	if Source() != SourceSetting {
		t.Errorf("source = %q, want setting", Source())
	}
}

func TestSettingFileRoundTripsAtomicallyWithOwnerOnlyMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sandbox-setting.json")
	if _, found, err := LoadSetting(path); found || err != nil {
		t.Fatalf("missing file: found=%v err=%v", found, err)
	}
	if err := SaveSetting(path, Strict); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("setting file mode = %o, want 600", info.Mode().Perm())
	}
	got, found, err := LoadSetting(path)
	if err != nil || !found || got != Strict {
		t.Fatalf("LoadSetting = %q, %v, %v", got, found, err)
	}
	if err := SaveSetting(path, Off); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := LoadSetting(path); got != Off {
		t.Errorf("after overwrite: %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("a temporary file was left behind: %v", entries)
	}
}

func TestSettingFileRefusesGarbageInsteadOfGuessing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.json")
	for _, body := range []string{"", "not json", `{"mode":"sometimes"}`, `{"mode":""}`} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, found, err := LoadSetting(path); err == nil || found {
			t.Errorf("body %q: found=%v err=%v; want an error", body, found, err)
		}
	}
	if err := SaveSetting(path, Mode("sometimes")); err == nil {
		t.Error("SaveSetting accepted an unknown mode")
	}
}
