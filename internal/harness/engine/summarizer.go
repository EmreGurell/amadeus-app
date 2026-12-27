package engine

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"

	"amadeus/internal/accounts"
	"amadeus/internal/harness"
	"amadeus/internal/harness/modelcaps"
	"amadeus/internal/harness/provider/registry"
)

// The compaction summarizer (H3.2a): a model chosen in the settings
// (taskmodels) writes the native loop's compaction summaries, with the
// session's own model as the fallback (harness.WithSummarizer). Nothing here
// may fail a turn: a setting that cannot be served is logged and the session's
// model summarizes, as it does with no setting.

// Window sources, as the settings endpoint reports them.
const (
	WindowFromSetting = "setting"
	WindowFromModel   = "model"
)

// TaskModelAccountProblem says, in one Turkish sentence, why account cannot
// write compaction summaries; "" when it can. It can when the native loop can
// drive it: an API key, a keyless local server, or a Codex subscription
// (whose token the OpenAI adapter reads). A Claude subscription cannot: its
// credential is honored only by Claude's own CLI.
func TaskModelAccountProblem(a accounts.Account) string {
	if !a.Active {
		return "Hesap devre dışı."
	}
	if _, ok := registry.AdapterForBrand(a.Brand); !ok {
		return "Bu hesabın markası için native adaptör yok."
	}
	if registry.DrivesNatively(a) {
		return ""
	}
	return "Bu hesap native döngüyle kullanılamıyor: abonelik girişi yalnız kendi CLI'ıyla çalışır."
}

// TaskModelLeavesMachine reports whether a request to account goes to another
// machine: anything but a local account whose endpoint is this machine's own
// loopback address. An unknown endpoint counts as leaving.
func TaskModelLeavesMachine(a accounts.Account) bool {
	if !a.Local {
		return true
	}
	endpoint := registry.Endpoint(a)
	if endpoint == "" && registry.DefaultsToThisMachine(a) {
		return false
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" {
		return true
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return false
	}
	ip := net.ParseIP(host)
	return ip == nil || !ip.IsLoopback()
}

// TaskModelWindow is the context window compaction would use for model on
// account, and where it came from: the stated one (> 0), else what the
// model's capability sources know - except on Ollama, whose model information
// names the longest context the model supports, not the one the server loads
// it with: there it is the num_ctx the requests carry (K1,
// registry.LoadedWindow), from the stated window or the gateway's setting
// (WindowFromSetting) or from the model (WindowFromModel). 0 and "" when
// unknown.
func (d *Deps) TaskModelWindow(ctx context.Context, account accounts.Account, model string, stated int) (int, string) {
	return d.taskModelWindow(ctx, account, model, stated, "")
}

// taskModelWindow is TaskModelWindow for session: on Ollama the session's
// fixed num_ctx (registry.LoadedWindow), the one its summary requests carry;
// "" none.
func (d *Deps) taskModelWindow(ctx context.Context, account accounts.Account, model string, stated int, session string) (int, string) {
	setting := stated
	if setting <= 0 {
		setting = d.OllamaNumCtx
	}
	if n, ok := registry.LoadedWindow(ctx, account, model, setting, session); ok {
		switch {
		case n <= 0:
			return 0, ""
		case setting > 0:
			return n, WindowFromSetting
		}
		return n, WindowFromModel
	}
	if stated > 0 {
		return stated, WindowFromSetting
	}
	adapter, ok := registry.AdapterForBrand(account.Brand)
	if !ok {
		return 0, ""
	}
	if n := d.modelCapsCtx(ctx, Request{}, account, adapter, model, modelcaps.FieldContextWindow, nil).ContextWindow; n > 0 {
		return n, WindowFromModel
	}
	return 0, ""
}

// compactionSummarizer is the summarizer the session's Loop gets, if any:
// none without a setting, when the setting names the session's own account
// and model (one path is enough), or when its account is gone, disabled,
// cannot be driven natively or its provider cannot be built - each logged
// once by the store, never an error. Built without the session's reasoning
// effort: a summary request carries none. sessionID is the session's: on
// Ollama the summaries carry, and are measured against, the num_ctx fixed
// for it (K1/K5 fix 3), whatever the setting says later.
func (d *Deps) compactionSummarizer(session accounts.Account, sessionModel, sessionID string) (harness.Summarizer, bool) {
	if d.TaskModels == nil {
		return harness.Summarizer{}, false
	}
	setting, ok := d.TaskModels.Compaction()
	if !ok {
		return harness.Summarizer{}, false
	}
	if setting.AccountID == session.ID && setting.Model == sessionModel {
		return harness.Summarizer{}, false
	}
	account, ok := d.Accounts.Resolve(setting.AccountID)
	if !ok {
		d.TaskModels.Warn(fmt.Sprintf("sıkıştırma modeli hesabı %q bulunamadı, sıkıştırma ana modelle yapılacak", setting.AccountID))
		return harness.Summarizer{}, false
	}
	if problem := TaskModelAccountProblem(account); problem != "" {
		d.TaskModels.Warn(fmt.Sprintf("sıkıştırma modeli hesabı %q kullanılamıyor (%s), sıkıştırma ana modelle yapılacak", setting.AccountID, problem))
		return harness.Summarizer{}, false
	}
	// The stated window reaches an Ollama server as num_ctx through
	// providerConfig, the same value a session on that model sends.
	prov, err := d.buildProvider(account, "", sessionID)
	if err != nil {
		d.TaskModels.Warn(fmt.Sprintf("sıkıştırma modeli kurulamadı, sıkıştırma ana modelle yapılacak: %v", err))
		return harness.Summarizer{}, false
	}
	return harness.Summarizer{
		Provider: prov, Model: setting.Model, AccountID: account.ID, Brand: account.Brand,
		ContextWindow: func() int {
			n, _ := d.taskModelWindow(context.Background(), account, setting.Model, setting.ContextWindow, sessionID)
			return n
		},
	}, true
}
