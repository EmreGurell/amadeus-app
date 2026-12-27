package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"amadeus/internal/harness/engine"
	"amadeus/internal/taskmodels"
)

// The compaction model setting (H3.2a): which account and model write the
// native loop's compaction summaries. GET says what is set and whether a
// turn can use it, and lists the accounts that can serve it; PUT sets it;
// PUT with an empty account and model, or DELETE, clears it. Same bearer
// auth as every other endpoint (withAuth), the error shape of
// /v1/sources/summary-model.

const (
	maxTaskModelRequestBytes = 4 << 10
	// taskModelWindowTimeout bounds asking a model list about a window.
	taskModelWindowTimeout = 3 * time.Second
)

// Compaction setting states.
const (
	taskModelUnset    = "unset"
	taskModelReady    = "ready"
	taskModelUnusable = "unusable"
)

type taskModelAccount struct {
	ID    string `json:"id"`
	Brand string `json:"brand"`
	// Model is the account's own model, when it names one.
	Model string `json:"model,omitempty"`
	// LeavesMachine: a summary request to it sends the whole conversation
	// (system prompt and memory included) off this machine.
	LeavesMachine bool `json:"leaves_machine"`
}

type compactionModelResponse struct {
	// Available is false when this gateway keeps no setting (no harness
	// state directory); a PUT then fails.
	Available  bool                   `json:"available"`
	Configured *taskmodels.Compaction `json:"configured"`
	// Status is unset, ready (turns use it) or unusable (turns fall back to
	// the session's model; Problem says why).
	Status  string `json:"status"`
	Problem string `json:"problem,omitempty"`
	// ContextWindow is the window compaction will use for it, WindowSource
	// where it came from (setting, model); both empty when unknown.
	ContextWindow int    `json:"context_window,omitempty"`
	WindowSource  string `json:"window_source,omitempty"`
	LeavesMachine bool   `json:"leaves_machine,omitempty"`
	// Accounts are the ones that can serve it.
	Accounts []taskModelAccount `json:"accounts"`
}

var errTaskModelBody = errors.New("Hesap ve model metin alanları olarak birlikte belirtilmeli; bağlam penceresi isteğe bağlı bir sayıdır.")

func handleCompactionModel(w http.ResponseWriter, req *http.Request, deps *engine.Deps) {
	switch req.Method {
	case http.MethodGet, http.MethodPut, http.MethodDelete:
	default:
		writeError(w, http.StatusMethodNotAllowed, "Yalnız GET, PUT ve DELETE destekleniyor.")
		return
	}
	var store *taskmodels.Store
	if deps != nil {
		store = deps.TaskModels
	}
	if req.Method != http.MethodGet {
		if store == nil || deps.Accounts == nil {
			writeError(w, http.StatusServiceUnavailable, "Yan iş modeli ayar deposu yapılandırılmadı.")
			return
		}
		var err error
		if req.Method == http.MethodDelete {
			err = store.ClearCompaction()
		} else {
			err = putCompactionModel(w, req, deps)
		}
		if err != nil {
			var bad taskModelBadRequest
			if errors.As(err, &bad) {
				writeError(w, http.StatusBadRequest, bad.Error())
			} else {
				writeError(w, http.StatusInternalServerError, "Sıkıştırma modeli ayarı kaydedilemedi.")
			}
			return
		}
	}
	writeJSON(w, http.StatusOK, compactionModelState(req.Context(), deps))
}

// taskModelBadRequest is the caller's mistake, said in its message.
type taskModelBadRequest struct{ msg string }

func (e taskModelBadRequest) Error() string { return e.msg }

func putCompactionModel(w http.ResponseWriter, req *http.Request, deps *engine.Deps) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, req.Body, maxTaskModelRequestBytes))
	decoder.DisallowUnknownFields()
	var body struct {
		AccountID     *string `json:"account_id"`
		Model         *string `json:"model"`
		ContextWindow *int    `json:"context_window"`
	}
	if err := decoder.Decode(&body); err != nil || body.AccountID == nil || body.Model == nil {
		return taskModelBadRequest{errTaskModelBody.Error()}
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return taskModelBadRequest{errTaskModelBody.Error()}
	}
	setting := taskmodels.Compaction{AccountID: strings.TrimSpace(*body.AccountID), Model: strings.TrimSpace(*body.Model)}
	if body.ContextWindow != nil {
		setting.ContextWindow = *body.ContextWindow
	}
	if setting.AccountID == "" && setting.Model == "" {
		return deps.TaskModels.ClearCompaction()
	}
	if err := setting.Validate(); err != nil {
		return taskModelBadRequest{capitalize(err.Error()) + "."}
	}
	account, ok := deps.Accounts.Resolve(setting.AccountID)
	if !ok {
		return taskModelBadRequest{"Bilinmeyen hesap."}
	}
	if problem := engine.TaskModelAccountProblem(account); problem != "" {
		return taskModelBadRequest{problem}
	}
	return deps.TaskModels.SetCompaction(setting)
}

// compactionModelState is the GET answer: never an error, a broken or stale
// setting is a Problem (turns already fall back on it).
func compactionModelState(ctx context.Context, deps *engine.Deps) compactionModelResponse {
	out := compactionModelResponse{Status: taskModelUnset, Accounts: []taskModelAccount{}}
	if deps == nil || deps.Accounts == nil {
		return out
	}
	for _, a := range deps.Accounts.List() {
		if engine.TaskModelAccountProblem(a) != "" {
			continue
		}
		out.Accounts = append(out.Accounts, taskModelAccount{ID: a.ID, Brand: a.Brand, Model: a.Model, LeavesMachine: engine.TaskModelLeavesMachine(a)})
	}
	if deps.TaskModels == nil {
		return out
	}
	out.Available = true
	setting, ok, err := deps.TaskModels.Load()
	if err != nil {
		out.Problem = "Ayar dosyası okunamadı; sıkıştırma ana modelle yapılıyor. Yeni bir seçim dosyayı düzeltir."
		return out
	}
	if !ok {
		return out
	}
	out.Configured = &setting
	out.Status = taskModelUnusable
	account, found := deps.Accounts.Resolve(setting.AccountID)
	if !found {
		out.Problem = "Seçili hesap artık yok; sıkıştırma ana modelle yapılıyor."
		return out
	}
	if problem := engine.TaskModelAccountProblem(account); problem != "" {
		out.Problem = problem + " Sıkıştırma ana modelle yapılıyor."
		return out
	}
	out.LeavesMachine = engine.TaskModelLeavesMachine(account)
	windowCtx, cancel := context.WithTimeout(ctx, taskModelWindowTimeout)
	defer cancel()
	out.ContextWindow, out.WindowSource = deps.TaskModelWindow(windowCtx, account, setting.Model, setting.ContextWindow)
	if out.ContextWindow <= 0 {
		out.Problem = "Modelin bağlam penceresi bilinmiyor; pencereyi girin. Girilmezse sıkıştırma ana modelle yapılır."
		return out
	}
	out.Status = taskModelReady
	return out
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	return strings.ToUpper(string(r[0])) + string(r[1:])
}
