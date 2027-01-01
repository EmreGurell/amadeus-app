package main

import (
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"amadeus/internal/envfilter"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/sandbox"
	"amadeus/internal/httpapi"
)

// H5.2e part A: the cage's mode is a setting that changes while the gateway
// runs. Order of precedence: saved setting, then flag or environment, then off.

type settingEnv struct {
	dir, file, audit string
	logs             []string
}

func newSettingEnv(t *testing.T, probeOK bool, envMode envfilter.Mode) (*settingEnv, func(flagCfg sandbox.Config, flagGiven bool) *bashSandboxSetting) {
	t.Helper()
	e := &settingEnv{dir: t.TempDir()}
	e.file = filepath.Join(e.dir, sandbox.SettingFileName)
	e.audit = filepath.Join(e.dir, "approvals.jsonl")
	restore := sandbox.SetProbeForTest(func() (bool, string) {
		if probeOK {
			return true, ""
		}
		return false, "sandbox-exec is missing"
	})
	t.Cleanup(func() { sandbox.Configure(sandbox.Config{}); sandbox.SetSource(sandbox.SourceDefault); restore() })
	return e, func(flagCfg sandbox.Config, flagGiven bool) *bashSandboxSetting {
		s, err := startBashSandboxSetting(flagCfg, flagGiven, e.file, e.audit, envMode, func(f string, a ...any) { e.logs = append(e.logs, f) })
		if err != nil {
			t.Fatalf("start: %v", err)
		}
		return s
	}
}

func TestSettingDefaultIsOffFromTheDefaultSource(t *testing.T) {
	_, start := newSettingEnv(t, true, envfilter.Scrub)
	s := start(sandbox.Config{Mode: sandbox.Off}, false)
	v := s.View()
	if v.Mode != "off" || v.Source != "default" || !v.Available || v.Keychain != "deny" || v.Platform != runtime.GOOS {
		t.Fatalf("view %+v", v)
	}
}

func TestSettingPrecedenceSavedBeatsFlagBeatsDefault(t *testing.T) {
	e, start := newSettingEnv(t, true, envfilter.Scrub)
	// flag only
	if v := start(sandbox.Config{Mode: sandbox.Auto}, true).View(); v.Mode != "auto" || v.Source != "flag" {
		t.Fatalf("flag: %+v", v)
	}
	// saved beats the flag, in either direction
	if err := sandbox.SaveSetting(e.file, sandbox.Off); err != nil {
		t.Fatal(err)
	}
	if v := start(sandbox.Config{Mode: sandbox.Strict}, true).View(); v.Mode != "off" || v.Source != "setting" {
		t.Fatalf("saved off over flag strict: %+v", v)
	}
	if err := sandbox.SaveSetting(e.file, sandbox.Strict); err != nil {
		t.Fatal(err)
	}
	if v := start(sandbox.Config{Mode: sandbox.Off}, false).View(); v.Mode != "strict" || v.Source != "setting" {
		t.Fatalf("saved strict over the default: %+v", v)
	}
	if st, _ := sandbox.Status(); st != sandbox.StateOn {
		t.Fatalf("the saved mode is not in force: %q", st)
	}
}

func TestSettingPutPersistsAndSurvivesARestart(t *testing.T) {
	e, start := newSettingEnv(t, true, envfilter.Scrub)
	s := start(sandbox.Config{Mode: sandbox.Off, Keychain: sandbox.KeychainAllow}, false)
	v, err := s.Apply("auto", "owner")
	if err != nil || v.Mode != "auto" || v.Source != "setting" || v.Keychain != "allow" {
		t.Fatalf("apply: %+v, %v", v, err)
	}
	if st, _ := sandbox.Status(); st != sandbox.StateOn {
		t.Fatalf("in force from the next command: %q", st)
	}
	info, err := os.Stat(e.file)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("setting file: %v, %v", info, err)
	}
	// "Restart": a fresh start with the old flag value finds the saved one.
	sandbox.Configure(sandbox.Config{})
	again := start(sandbox.Config{Mode: sandbox.Off}, false)
	if v := again.View(); v.Mode != "auto" || v.Source != "setting" {
		t.Fatalf("after restart: %+v", v)
	}
}

func TestSettingStrictWhereTheCageCannotBeBuiltIs409ButAutoIsAllowed(t *testing.T) {
	e, start := newSettingEnv(t, false, envfilter.Scrub)
	s := start(sandbox.Config{Mode: sandbox.Off}, false)
	if v := s.View(); v.Available || v.UnavailableReason == "" {
		t.Fatalf("view must say why: %+v", v)
	}
	_, err := s.Apply("strict", "owner")
	var refusal *httpapi.SandboxSettingRefusal
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "Sıkı") {
		t.Fatalf("strict with no cage: %v", err)
	}
	if _, statErr := os.Stat(e.file); statErr == nil {
		t.Fatal("a refused mode was saved")
	}
	if v, err := s.Apply("auto", "owner"); err != nil || v.Mode != "auto" {
		t.Fatalf("auto with no cage is allowed (with a warning): %+v, %v", v, err)
	}
	if st, _ := sandbox.Status(); st != sandbox.StateUnavailable {
		t.Fatalf("state %q", st)
	}
}

func TestSettingCageCannotBeSwitchedOnWhileTheEnvironmentIsInherited(t *testing.T) {
	_, start := newSettingEnv(t, true, envfilter.Inherit)
	s := start(sandbox.Config{Mode: sandbox.Off}, false)
	for _, mode := range []string{"auto", "strict"} {
		_, err := s.Apply(mode, "owner")
		var refusal *httpapi.SandboxSettingRefusal
		if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "inherit") {
			t.Fatalf("%s with inherit: %v", mode, err)
		}
	}
	if v, err := s.Apply("off", "owner"); err != nil || v.Mode != "off" {
		t.Fatalf("off is always fine: %+v, %v", v, err)
	}
}

func TestSettingSavedCageIsIgnoredWhenTheGatewayNowInheritsTheEnvironment(t *testing.T) {
	e, start := newSettingEnv(t, true, envfilter.Inherit)
	if err := sandbox.SaveSetting(e.file, sandbox.Auto); err != nil {
		t.Fatal(err)
	}
	v := start(sandbox.Config{Mode: sandbox.Off}, false).View()
	if v.Mode != "off" || v.Source == "setting" {
		t.Fatalf("a saved cage must not start the gateway into the forbidden combination: %+v", v)
	}
	if len(e.logs) == 0 {
		t.Fatal("ignoring the saved setting must be said in the log")
	}
}

func TestSettingGarbageFileIsIgnoredWithALogLineNotAFatal(t *testing.T) {
	e, start := newSettingEnv(t, true, envfilter.Scrub)
	if err := os.WriteFile(e.file, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	v := start(sandbox.Config{Mode: sandbox.Auto}, true).View()
	if v.Mode != "auto" || v.Source != "flag" || len(e.logs) == 0 {
		t.Fatalf("%+v, logs %v", v, e.logs)
	}
}

func TestSettingChangeIsWrittenToTheAuditTrail(t *testing.T) {
	e, start := newSettingEnv(t, true, envfilter.Scrub)
	s := start(sandbox.Config{Mode: sandbox.Off}, false)
	if _, err := s.Apply("auto", "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply("off", "owner"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(e.audit)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("audit lines: %q", lines)
	}
	var rec approval.Record
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Tool != "SandboxSetting" || rec.Rule != "sandbox-setting" || !strings.Contains(rec.Summary, "off -> auto") || !strings.Contains(rec.Reason, "owner") {
		t.Fatalf("audit record %+v", rec)
	}
	// Applying the mode already in force is no change and no line.
	if _, err := s.Apply("off", "owner"); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(e.audit)
	if n := len(strings.Split(strings.TrimSpace(string(data)), "\n")); n != 2 {
		t.Fatalf("a no-op change was audited: %d lines", n)
	}
}

func TestSettingFileIsInTheCagesClosedPathsWhateverTheMode(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.String("harness-dir", "harness", "")
	if err := fs.Parse([]string{"-harness-dir", "/srv/state"}); err != nil {
		t.Fatal(err)
	}
	prot := gatewayProtection(fs, nil, func(string) string { return "" }, "", "/cwd")
	want := filepath.Join("/srv/state", sandbox.SettingFileName)
	found := false
	for _, p := range prot.All {
		found = found || p == want
	}
	if !found {
		t.Fatalf("the setting file %s is not closed to reads and writes: %+v", want, prot)
	}
}

// The mode in force is settled first (saved setting, then flag, then off) and
// only that mode is checked against -bash-env=inherit.
func TestSavedOffLetsAFlagAutoWithInheritStartTheGateway(t *testing.T) {
	e, start := newSettingEnv(t, true, envfilter.Inherit)
	if err := sandbox.SaveSetting(e.file, sandbox.Off); err != nil {
		t.Fatal(err)
	}
	v := start(sandbox.Config{Mode: sandbox.Auto}, true).View()
	if v.Mode != "off" || v.Source != "setting" {
		t.Fatalf("saved off must win over the flag and let the gateway start: %+v", v)
	}
}

func TestFlagAutoWithInheritStillStopsTheGatewayWhenNothingIsSaved(t *testing.T) {
	e := &settingEnv{dir: t.TempDir()}
	restore := sandbox.SetProbeForTest(func() (bool, string) { return true, "" })
	t.Cleanup(func() { sandbox.Configure(sandbox.Config{}); sandbox.SetSource(sandbox.SourceDefault); restore() })
	for _, mode := range []sandbox.Mode{sandbox.Auto, sandbox.Strict} {
		_, err := startBashSandboxSetting(sandbox.Config{Mode: mode}, true, filepath.Join(e.dir, sandbox.SettingFileName), "", envfilter.Inherit, func(string, ...any) {})
		if err == nil || !strings.Contains(err.Error(), "inherit") {
			t.Fatalf("%s + inherit with no saved setting must be refused at start: %v", mode, err)
		}
	}
	// A saved cage that cannot be used with inherit is ignored, and then the
	// flag decides: auto + inherit is refused, off + inherit starts.
	f := filepath.Join(e.dir, sandbox.SettingFileName)
	if err := sandbox.SaveSetting(f, sandbox.Auto); err != nil {
		t.Fatal(err)
	}
	if _, err := startBashSandboxSetting(sandbox.Config{Mode: sandbox.Auto}, true, f, "", envfilter.Inherit, func(string, ...any) {}); err == nil {
		t.Fatal("an ignored saved setting must not let flag auto + inherit through")
	}
	if _, err := startBashSandboxSetting(sandbox.Config{Mode: sandbox.Off}, false, f, "", envfilter.Inherit, func(string, ...any) {}); err != nil {
		t.Fatalf("flag off + inherit: %v", err)
	}
}

// H5.2c: the internet of commands is a second choice, in a file of its own.
func TestSettingKeepsTheSitesOfCommands(t *testing.T) {
	e, start := newSettingEnv(t, true, envfilter.Scrub)
	t.Cleanup(func() { sandbox.SetNetwork(sandbox.NetworkSetting{}) })
	file := filepath.Join(e.dir, sandbox.NetworkSettingFileName)
	logf := func(f string, a ...any) { e.logs = append(e.logs, f) }
	s := start(sandbox.Config{Mode: sandbox.Off}, false)
	s.startNetwork(file, logf)
	if v := s.View(); v.Network != "open" || v.Sites == nil || len(v.Sites) != 0 || len(v.DefaultSites) == 0 {
		t.Fatalf("default: %+v", v)
	}
	if _, err := s.ApplyNetwork("sites", "owner"); err != nil {
		t.Fatal(err)
	}
	v, err := s.ApplySite("https://www.Örnek.com/yol", true, "owner")
	if err != nil || len(v.Sites) != 1 || v.Sites[0] != "örnek.com" {
		t.Fatalf("add: %+v, %v", v, err)
	}
	for _, bad := range []string{"", "com.tr", "192.168.1.1", "[::1]", "yok"} {
		var refusal *httpapi.SandboxSettingRefusal
		if _, err := s.ApplySite(bad, true, "owner"); !errors.As(err, &refusal) {
			t.Errorf("%q: %v, want a refusal", bad, err)
		}
	}
	sandbox.SetNetwork(sandbox.NetworkSetting{})
	s = start(sandbox.Config{Mode: sandbox.Off}, false)
	s.startNetwork(file, logf)
	if v := s.View(); v.Network != "sites" || len(v.Sites) != 1 {
		t.Fatalf("after a restart: %+v", v)
	}
	// The form shown is the form it is taken off with.
	if v, err := s.ApplySite("örnek.com", false, "owner"); err != nil || len(v.Sites) != 0 {
		t.Fatalf("remove: %+v, %v", v, err)
	}
	if audit, _ := os.ReadFile(e.audit); strings.Count(string(audit), "SandboxSetting") != 3 {
		t.Fatalf("audit: %s", audit)
	}
	// A broken file must not open what the person closed.
	e.logs = nil
	if err := os.WriteFile(file, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.startNetwork(file, logf)
	if v := s.View(); v.Network != "sites" || len(e.logs) != 1 {
		t.Fatalf("broken file: %+v, logs %v", v, e.logs)
	}
}
