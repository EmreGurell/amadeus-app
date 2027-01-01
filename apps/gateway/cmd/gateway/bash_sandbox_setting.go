package main

import (
	"fmt"
	"net"
	"runtime"
	"strings"
	"sync"
	"time"

	"amadeus/internal/envfilter"
	"amadeus/internal/guardproxy"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/sandbox"
	"amadeus/internal/harness/tools"
	"amadeus/internal/httpapi"
)

// bashSandboxSetting is the Bash cage's mode as a setting the person changes
// while the gateway runs (H5.2e): GET and PUT /v1/harness/sandbox. The mode in
// force is, in this order, the saved setting, then -bash-sandbox or its
// environment variable, then off. A change takes effect from the next command
// (every command reads the mode once); a command already running keeps what it
// started with.
type bashSandboxSetting struct {
	mu      sync.Mutex
	file    string // the saved setting; "" keeps it in memory only
	audit   string // the audit trail; "" writes none
	envMode envfilter.Mode
	netFile string // the internet of commands (H5.2c); "" keeps it in memory only
}

// startNetwork puts the saved choice about the commands' internet in force. A
// file that cannot be read limits them to the built-in list, with a log line.
func (s *bashSandboxSetting) startNetwork(file string, logf func(format string, args ...any)) {
	s.netFile = file
	saved := sandbox.NetworkSetting{}
	if file != "" {
		var err error
		if saved, err = sandbox.LoadNetwork(file); err != nil {
			logf("gateway: the saved internet setting of commands cannot be used, limiting them to the built-in sites: %v", err)
		}
	}
	sandbox.SetNetwork(saved)
}

// ApplyNetwork limits the commands to the list of sites or opens the internet.
func (s *bashSandboxSetting) ApplyNetwork(network, who string) (httpapi.SandboxSettingView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := sandbox.CurrentNetwork()
	old := next.Network
	next.Network = sandbox.Network(network)
	return s.saveNetwork(next, who, fmt.Sprintf("internet of commands: %s -> %s", old, network))
}

// ApplySite changes the person's own list.
func (s *bashSandboxSetting) ApplySite(raw string, allowed bool, who string) (httpapi.SandboxSettingView, error) {
	site, err := guardproxy.ParseSite(raw)
	if err == nil && net.ParseIP(site) != nil {
		err = guardproxy.ErrBadSite // names only: an address of the local network would not open anyway
	}
	if err != nil {
		return s.View(), &httpapi.SandboxSettingRefusal{Message: "Geçerli bir site yaz, örneğin ornek.com."}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next, err := sandbox.CurrentNetwork().WithSite(site, allowed)
	if err != nil {
		return s.View(), &httpapi.SandboxSettingRefusal{Message: "Liste dolu; önce kullanmadığın bir siteyi kaldır."}
	}
	view, err := s.saveNetwork(next, who, fmt.Sprintf("site for commands: %s, allowed: %t", site, allowed))
	if err == nil && !allowed {
		tools.CutCommandSites()
	}
	return view, err
}

// saveNetwork runs under s.mu.
func (s *bashSandboxSetting) saveNetwork(next sandbox.NetworkSetting, who, summary string) (httpapi.SandboxSettingView, error) {
	if s.netFile != "" {
		if err := sandbox.SaveNetwork(s.netFile, next); err != nil {
			return s.View(), fmt.Errorf("ayar kaydedilemedi: %w", err)
		}
	}
	sandbox.SetNetwork(next)
	approval.AppendAudit(s.audit, approval.Record{
		Time: time.Now(), Tool: "SandboxSetting", Decision: approval.DecisionAuto, Rule: "sandbox-setting",
		Reason: "changed by " + who, Summary: summary,
	})
	return s.View(), nil
}

// startBashSandboxSetting configures the cage from the flag, probes whether a
// cage can be built here (in every mode, off too), then lets a saved setting
// override the flag. A saved file the gateway cannot read, or one that would
// start it with the cage on over -bash-env=inherit, is ignored with one log
// line: a bad file must not stop the gateway or break the one forbidden
// combination. The mode in force is settled first and only that mode is checked
// against -bash-env=inherit, so a saved "off" lets a flag of auto start the
// gateway; the error is the refusal to start otherwise.
func startBashSandboxSetting(flagCfg sandbox.Config, flagGiven bool, file, audit string, envMode envfilter.Mode, logf func(format string, args ...any)) (*bashSandboxSetting, error) {
	sandbox.Configure(flagCfg)
	if flagGiven {
		sandbox.SetSource(sandbox.SourceFlag)
	} else {
		sandbox.SetSource(sandbox.SourceDefault)
	}
	if file != "" {
		saved, found, err := sandbox.LoadSetting(file)
		switch {
		case err != nil:
			logf("gateway: the saved bash sandbox setting cannot be used, ignoring it: %v", err)
		case found && saved != sandbox.Off && envMode == envfilter.Inherit:
			logf("gateway: the saved bash sandbox setting (%s) is ignored: it cannot be combined with -bash-env=inherit", saved)
		case found:
			sandbox.SetMode(saved)
			sandbox.SetSource(sandbox.SourceSetting)
		}
	}
	if err := checkBashSandboxEnv(sandbox.Current(), envMode); err != nil {
		return nil, err
	}
	return &bashSandboxSetting{file: file, audit: audit, envMode: envMode}, nil
}

// View is the setting as GET answers it.
func (s *bashSandboxSetting) View() httpapi.SandboxSettingView {
	snap := sandbox.Snapshot()
	ok, why := sandbox.Available()
	v := httpapi.SandboxSettingView{
		Mode: string(snap.Config.Mode), Available: ok, Platform: runtime.GOOS,
		Keychain: keychainName(snap.Config.Keychain), Source: string(sandbox.Source()),
	}
	network := sandbox.CurrentNetwork()
	v.Network, v.DefaultSites = string(network.Network), sandbox.DefaultSites
	v.Sites = make([]string, len(network.Sites))
	for i, site := range network.Sites {
		v.Sites[i] = guardproxy.ShownSite(site)
	}
	if !ok {
		v.UnavailableReason = plainUnavailableReason(runtime.GOOS, why)
	}
	return v
}

// Apply saves mode and puts it in force. who is the kind of caller, written to
// the audit trail with the old and the new mode.
func (s *bashSandboxSetting) Apply(mode, who string) (httpapi.SandboxSettingView, error) {
	next, err := sandbox.ParseMode(mode)
	if err != nil || mode == "" {
		return s.View(), &httpapi.SandboxSettingRefusal{Message: "Geçersiz kip."}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if next != sandbox.Off && s.envMode == envfilter.Inherit {
		return s.View(), &httpapi.SandboxSettingRefusal{Message: "Güvenlik kafesi açılamıyor: Amadeus, komutlara tüm gizli bilgilerini verecek şekilde başlatılmış (-bash-env=inherit). Önce o ayar kaldırılmalı."}
	}
	if ok, why := sandbox.Available(); next == sandbox.Strict && !ok {
		return s.View(), &httpapi.SandboxSettingRefusal{Message: "Bu bilgisayarda güvenlik kafesi kurulamıyor, bu yüzden \"Sıkı\" seçilemez: " + plainUnavailableReason(runtime.GOOS, why)}
	}
	old := sandbox.Current().Mode
	if s.file != "" {
		if err := sandbox.SaveSetting(s.file, next); err != nil {
			return s.View(), fmt.Errorf("ayar kaydedilemedi: %w", err)
		}
	}
	sandbox.SetMode(next)
	sandbox.SetSource(sandbox.SourceSetting)
	if old != next {
		approval.AppendAudit(s.audit, approval.Record{
			Time: time.Now(), Tool: "SandboxSetting", Decision: approval.DecisionAuto, Rule: "sandbox-setting",
			Reason:  "changed by " + who,
			Summary: fmt.Sprintf("sandbox mode: %s -> %s", old, next),
		})
	}
	return s.View(), nil
}

// plainUnavailableReason says in plain Turkish why no cage can be built, from
// the probe's technical reason.
func plainUnavailableReason(goos, raw string) string {
	switch {
	case goos == "linux":
		if strings.Contains(raw, "TMPDIR") {
			return "Amadeus'un geçici klasörü komutların yazdığı yerde; TMPDIR ayrı bir klasör olmalı."
		}
		return "Bu sunucunun Linux sürümü eski; Linux 6.2 ya da yenisi gerekiyor."
	case goos != "darwin":
		return "Bu işletim sisteminde henüz desteklenmiyor."
	case strings.Contains(raw, "inside a sandbox"):
		return "Amadeus başka bir güvenlik kafesinin içinde çalışıyor; kafes iç içe kurulamıyor."
	}
	return "Sistemin kafes aracı bu bilgisayarda çalışmıyor."
}
