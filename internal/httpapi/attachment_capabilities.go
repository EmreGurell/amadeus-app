package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/agyacp"
	"amadeus/internal/harness"
	"amadeus/internal/harness/engine"
	ollamaprovider "amadeus/internal/harness/provider/ollama"
	"amadeus/internal/harness/tools"
	"amadeus/internal/modelcatalog"
	"amadeus/internal/redact"
	"amadeus/internal/router"
)

type chatAttachmentCapabilities struct {
	Brand  string `json:"brand"`
	Model  string `json:"model,omitempty"`
	Image  bool   `json:"image"`
	PDF    bool   `json:"pdf"`
	Text   bool   `json:"text"`
	Reason string `json:"reason,omitempty"`
}

func handleChatAttachmentCapabilities(w http.ResponseWriter, req *http.Request, roster *agents.Table, pool *accounts.Table, r *router.Router, native *engine.Deps) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	if capabilities, ok := nativeChatAttachmentCapabilities(req, roster, native); ok {
		writeJSON(w, http.StatusOK, capabilities)
		return
	}
	account, brand, model, err := resolveAttachmentTarget(req, roster, pool, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	capabilities := chatAttachmentCapabilities{Brand: brand, Model: model}
	switch brand {
	case "claude", "codex":
		capabilities.Image, capabilities.Text = true, true
		if brand == "claude" {
			capabilities.PDF = true
		} else {
			capabilities.Reason = codexBridgePDFUnsupportedReason
		}
	case agyacp.Brand:
		capabilities.Image, capabilities.Text = true, true
		capabilities.Reason = antigravityPDFUnsupportedReason
	case "ollama":
		if agentID := req.URL.Query().Get("agent_id"); agentID != "" && roster != nil {
			if agent, ok := roster.Resolve(agentID); ok && len(agent.ExtraArgs) > 0 {
				capabilities.Text = true
				capabilities.Reason = ollamaImageArgsUnsupportedReason
				break
			}
		}
		if model == "" {
			writeError(w, http.StatusBadRequest, "Ollama hedefi için model seçilmeli")
			return
		}
		vision, err := ollamaModelHasVision(req.Context(), account.BaseURL, model)
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		capabilities.Image, capabilities.Text = vision, true
	default:
		writeError(w, http.StatusBadRequest, "bu hedef ek kabul etmiyor: "+brand)
		return
	}
	writeJSON(w, http.StatusOK, capabilities)
}

// nativeChatAttachmentCapabilities answers for an agent whose brand has no
// CLI (H3.1f-2): its main chat turn runs on the native loop, which takes text
// attachments embedded in the prompt (H3.6a), images in the user message
// when the turn's model sees them (H3.6b, nativeTurn) and, for an agent with
// file tools, a text too large to embed and a PDF as a file its model reads
// with Read (H3.6e; a PDF only where Read finds poppler). The model is the one the turn would run: the request's model parameter (the
// model the client has picked), else the agent's or its account's, as Build
// picks it; its image support is decided by the same layers the turn uses
// (engine.Deps.PromptImagesOf), from the provider's cached model list, so an
// answer here is what a send gets. Not knowing, or a list that cannot be
// read, is image off with the reason, never an error. Only agent_id (with an
// optional model): a brand or an account of such a provider is still no main
// chat target and keeps the router's refusal. A local server's model
// (accounts.LocalServerBrand, H3.6o) is one, by agent or by account, where its
// turns run natively (nativeLocalTarget).
func nativeChatAttachmentCapabilities(req *http.Request, roster *agents.Table, native *engine.Deps) (chatAttachmentCapabilities, bool) {
	query := req.URL.Query()
	target := engine.Request{AgentID: query.Get("agent_id"), AccountID: query.Get("account_id"), Model: query.Get("model")}
	agent, ok := nativeLocalTarget(&target, strings.ToLower(query.Get("brand")), native)
	if !ok {
		if target.AgentID == "" || target.AccountID != "" || roster == nil {
			return chatAttachmentCapabilities{}, false
		}
		agent, ok = roster.Resolve(target.AgentID)
		if !ok || agent.Disabled || !accounts.NativeOnlyBrand(agent.Brand) {
			return chatAttachmentCapabilities{}, false
		}
	}
	brand := strings.ToLower(agent.Brand)
	if requested := strings.ToLower(query.Get("brand")); requested != "" && requested != brand {
		return chatAttachmentCapabilities{}, false
	}
	out := chatAttachmentCapabilities{Brand: brand, Text: true}
	// H3.6e: a large text and a PDF are read with Read, so only an agent
	// with file tools takes them; a PDF also needs poppler where Read looks
	// for it, asked on every request.
	files := native != nil && agent.FilesystemAccess != agents.FilesystemAccessNone
	out.PDF = files && tools.PDFReadAvailable()
	if native == nil {
		out.Reason = nativeChatAttachmentReason(nativeImageUnknownNote, out.PDF, files)
		return out, true
	}
	images, err := native.PromptImagesOf(req.Context(), target)
	if err != nil {
		log.Printf("chat: native ajanın görsel desteği çözülemedi: %v", redact.Text(err.Error()))
		out.Reason = nativeChatAttachmentReason(nativeImageUnresolvedNote, out.PDF, files)
		return out, true
	}
	out.Model = images.Model
	imageNote := ""
	switch images.Support {
	case harness.ImageInputYes:
		out.Image = true
	case harness.ImageInputNo:
		imageNote = nativeImageNoNote
	default:
		imageNote = nativeImageUnknownNote
		if images.SourceFailed {
			imageNote = nativeImageListUnreadableNote
		}
	}
	out.Reason = nativeChatAttachmentReason(imageNote, out.PDF, files)
	return out, true
}

// nativeLocalTarget is the agent of a target whose turns run natively on a
// local server's model (chatStreamDeps.nativeChatTarget): an agent, or an
// account of such a brand itself, whose reserved agent id target then gets.
func nativeLocalTarget(target *engine.Request, brand string, native *engine.Deps) (agents.Agent, bool) {
	if native == nil || native.Accounts == nil || (target.AgentID != "" && target.AccountID != "") {
		return agents.Agent{}, false
	}
	req := *target
	if req.AgentID == "" {
		if account, ok := native.Accounts.Resolve(req.AccountID); ok && brand == "" {
			brand = account.Brand
		}
		req.AgentID = engine.BrandAgentID(brand)
	}
	agent, _, mode, err := native.Resolve(req)
	if err != nil || mode != agents.EngineNative || !accounts.LocalServerBrand(agent.Brand) {
		return agents.Agent{}, false
	}
	*target = req
	return agent, true
}

// What a native main chat says about the images it does not take.
const (
	nativeImageNoNote             = "Bu model görsel kabul etmiyor"
	nativeImageUnknownNote        = "Bu modelin görsel desteği bilinmiyor"
	nativeImageListUnreadableNote = "Bu modelin görsel desteği bilinmiyor (sağlayıcının model listesi okunamadı)"
	nativeImageUnresolvedNote     = "Bu ajanın görsel desteği çözülemedi"
)

// nativeChatAttachmentReason is a native main chat's reason: what it does not
// take and why (imageNote, "" when images are on; the PDF when pdf is false),
// then what it takes. Empty when it takes every kind. files: the agent has
// file tools, so a text too large to embed is read with Read.
func nativeChatAttachmentReason(imageNote string, pdf, files bool) string {
	var parts []string
	if imageNote != "" {
		parts = append(parts, imageNote)
	}
	if !pdf {
		if files {
			parts = append(parts, "PDF eki için gateway'in makinesinde poppler gerekli ("+tools.PopplerInstallAdvice+")")
		} else {
			parts = append(parts, "PDF eki bu ajanda eklenemez: dosya erişimi kapalı")
		}
	}
	if len(parts) == 0 {
		return ""
	}
	limit := " (bir mesajda toplam en çok 256 KiB)"
	if files {
		limit = " (bir mesajda toplam 256 KiB'a kadarı isteme gömülür, daha büyüğünü model Read ile okur)"
	}
	takes := "Metin dosyaları eklenebilir" + limit
	if imageNote == "" {
		takes = "Görsel ve metin dosyaları eklenebilir" + limit
	}
	return strings.Join(append(parts, takes), ". ")
}

// harnessEngine is deps' engine, nil without one.
func harnessEngine(deps *HarnessDeps) *engine.Deps {
	if deps == nil {
		return nil
	}
	return deps.Engine
}

func resolveAttachmentTarget(req *http.Request, roster *agents.Table, pool *accounts.Table, r *router.Router) (accounts.Account, string, string, error) {
	query := req.URL.Query()
	model := query.Get("model")
	account, brand, err := resolveAttachmentAccount(query.Get("account_id"), query.Get("agent_id"), query.Get("brand"), model, roster, pool, r)
	if err != nil {
		return accounts.Account{}, "", "", err
	}
	if model == "" {
		model = account.Model
	}
	return account, brand, model, nil
}

func resolveAttachmentAccount(accountID, agentID, requestedBrand, model string, roster *agents.Table, pool *accounts.Table, r *router.Router) (accounts.Account, string, error) {
	requestedBrand = strings.ToLower(requestedBrand)
	if accountID != "" && agentID != "" {
		return accounts.Account{}, "", errors.New("account_id and agent_id cannot be used together")
	}
	if accountID != "" {
		return resolveAccountID(accountID, requestedBrand, pool)
	}
	if agentID != "" {
		return resolveAgentID(agentID, requestedBrand, model, roster, r)
	}
	if requestedBrand == "" {
		return accounts.Account{}, "", errors.New("agent_id, account_id, or brand is required")
	}
	return resolveBrandAccount(requestedBrand, model, r)
}

func resolveAccountID(id, requestedBrand string, pool *accounts.Table) (accounts.Account, string, error) {
	if pool == nil {
		return accounts.Account{}, "", errors.New("accounts are not configured")
	}
	account, ok := pool.Resolve(id)
	if !ok || !account.Active {
		return account, "", fmt.Errorf("active account not found: %s", id)
	}
	brand := strings.ToLower(account.Brand)
	if requestedBrand != "" && requestedBrand != brand {
		return account, "", errors.New("brand does not match account_id")
	}
	return account, brand, nil
}

func resolveAgentID(id, requestedBrand, model string, roster *agents.Table, r *router.Router) (accounts.Account, string, error) {
	if roster == nil {
		return accounts.Account{}, "", errors.New("agents are not configured")
	}
	agent, ok := roster.Resolve(id)
	if !ok || agent.Disabled {
		return accounts.Account{}, "", fmt.Errorf("unknown or disabled agent_id: %s", id)
	}
	brand := strings.ToLower(agent.Brand)
	if requestedBrand != "" && requestedBrand != brand {
		return accounts.Account{}, "", errors.New("brand does not match agent_id")
	}
	return resolveRouterCandidate(r, router.Request{AgentID: id, Model: model})
}

func resolveBrandAccount(brand, model string, r *router.Router) (accounts.Account, string, error) {
	return resolveRouterCandidate(r, router.Request{Brand: brand, Model: model})
}

func resolveRouterCandidate(r *router.Router, request router.Request) (accounts.Account, string, error) {
	if r == nil {
		return accounts.Account{}, "", errors.New("router is not configured")
	}
	account, err := r.ResolveCandidate(request)
	if err != nil {
		return accounts.Account{}, "", err
	}
	return account, strings.ToLower(account.Brand), nil
}

func ollamaModelHasVision(ctx context.Context, baseURL, model string) (bool, error) {
	return ollamaModelHasVisionWithClient(ctx, baseURL, model, http.DefaultClient)
}

func ollamaModelHasVisionWithClient(ctx context.Context, baseURL, model string, client *http.Client) (bool, error) {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = ollamaprovider.DefaultBaseURL
	}
	// One /api/show reading shared with the native engine (H2.9a-2).
	return modelcatalog.OllamaImageInput(ctx, client, baseURL, model)
}
