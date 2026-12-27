package httpapi

import (
	"context"
	"errors"
	"net/http"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// The model suggesting a plugin (RequestPluginInstall, H8.2-4). The card is a
// broker request like a question's: same card address, same stream, same
// withdrawal when the CLI drops the call or the turn ends, answered at the
// answer endpoint with {"installed": {"plugin_id"}} or {"dismissed": true}.
// Nothing here fetches the plugin's address: the gateway only reads the plugin
// store (tools.PluginBackend), before the card to see whether the source is
// already installed and after the answer to tell the model what the store
// says, never what the client says.

const pluginRequestSummary = "Eklenti kurulum isteği"

// pluginCard is what a waiting card keeps for checking its answer.
type pluginCard struct {
	source tools.PluginSource
	// listed (H8.2-5b) is set instead of source on the card of a list entry.
	listed  *tools.ListedRef
	agentID string
}

// chatPluginRequestHost is RequestPluginInstall's host for a turn of the
// session sessionID, or nil (the tool is not registered)
// without -plugin-request. With it on, EVERY turn of the main chat has the
// tool, the same definition each time (N4); what differs is Person, and
// nobody reading the turn is refused without a card. Ask is bound by the
// caller to the running turn (chatPluginAsker).
func chatPluginRequestHost(deps *HarnessDeps, sessionID string, person bool) *tools.PluginRequestHost {
	if deps == nil || deps.PluginRequests == nil {
		return nil
	}
	h := &tools.PluginRequestHost{
		Person:       person,
		Installed:    deps.PluginRequests.ListPlugins,
		Marketplaces: deps.PluginRequests.ListMarketplaces,
	}
	if m := deps.pluginDenied; m != nil {
		scope := sessionID + "\x00"
		h.Denied = func(key string) bool { _, ok := m.Get(scope + key); return ok }
		h.Deny = func(key string) { m.Put(scope+key, struct{}{}) }
	}
	return h
}

// chatPluginAsker opens a plugin install card on the turn's stream and waits
// for the person, on the same terms as chatQuestioner: it ends with the turn,
// and an answer the broker took is published as decided even when the turn
// ended right after, while the model gets no reply.
func chatPluginAsker(turnCtx context.Context, deps *HarnessDeps, sessionID, agentID string, sink func(router.StreamEvent)) func(context.Context, string, tools.PluginInstallCard) (tools.PluginInstallReply, error) {
	return func(callCtx context.Context, callID string, card tools.PluginInstallCard) (tools.PluginInstallReply, error) {
		linked, unlink := context.WithCancel(callCtx)
		stop := context.AfterFunc(turnCtx, unlink)
		defer stop()
		defer unlink()
		if err := turnCtx.Err(); err != nil {
			return tools.PluginInstallReply{}, err
		}
		id := approval.NewID()
		deps.pluginCards.Store(id, &pluginCard{source: card.Source, listed: card.Listed, agentID: agentID})
		defer deps.pluginCards.Delete(id)
		reply, err := deps.Broker.AskPluginInstall(approval.WithTurn(linked, approval.TurnFrom(turnCtx)), approval.Request{
			ID: id, SessionID: sessionID, Tool: approval.ToolRequestPluginInstall,
			Input: tools.PluginRequestCardInput(card), CallID: callID, Summary: pluginRequestSummary,
		})
		answered := err == nil || errors.Is(err, approval.ErrAnswerNotDelivered)
		if answered {
			sink(pluginDecidedEvent(id, reply))
		}
		if turnCtx.Err() != nil {
			return tools.PluginInstallReply{}, turnCtx.Err()
		}
		if err != nil {
			return tools.PluginInstallReply{}, err
		}
		return tools.PluginInstallReply{Dismissed: reply.Dismissed, Installed: reply.Installed}, nil
	}
}

func pluginDecidedEvent(approvalID string, reply approval.QuestionReply) router.StreamEvent {
	decision := questionDismissed
	if reply.Installed != nil && !reply.Dismissed {
		decision = pluginInstalled
	}
	return router.StreamEvent{Type: string(sessionlog.ApprovalDecided), ApprovalID: approvalID, Decision: decision}
}

// nativePluginAsker is the plugin card of a native main chat turn: Build is
// given it before the turn runs, run binds it to the turn.
type nativePluginAsker struct {
	bound func(context.Context, string, tools.PluginInstallCard) (tools.PluginInstallReply, error)
}

func (a *nativePluginAsker) ask(ctx context.Context, callID string, card tools.PluginInstallCard) (tools.PluginInstallReply, error) {
	if a.bound == nil {
		return tools.PluginInstallReply{}, errors.New("chat: eklenti isteği turdan önce soruldu")
	}
	return a.bound(ctx, callID, card)
}

// verifyPluginAnswer checks an install answer against the waiting card: the
// plugin is read from the plugin store by id, and its source must be the
// card's. It returns what the model is told, or the HTTP refusal; the
// messages quote nothing from the request.
func (d *HarnessDeps) verifyPluginAnswer(ctx context.Context, approvalID, pluginID string) (tools.PluginInstalled, int, string) {
	v, ok := d.pluginCards.Load(approvalID)
	card, _ := v.(*pluginCard)
	if !ok || card == nil || d.PluginRequests == nil {
		return tools.PluginInstalled{}, http.StatusServiceUnavailable, "eklenti isteği doğrulanamıyor"
	}
	sum, err := d.PluginRequests.PluginSummary(ctx, pluginID)
	switch {
	case errors.Is(err, tools.ErrPluginNotFound):
		return tools.PluginInstalled{}, http.StatusBadRequest, "böyle bir eklenti kurulu değil"
	case err != nil:
		return tools.PluginInstalled{}, http.StatusBadGateway, "eklenti deposuna ulaşılamadı; kart bekliyor"
	}
	var installed tools.PluginInstalled
	if card.listed != nil {
		// A list card: the entry is read again, and only the plugin the backend
		// says this entry was installed as closes the card.
		lists, lerr := d.PluginRequests.ListMarketplaces(ctx)
		if lerr != nil {
			return tools.PluginInstalled{}, http.StatusBadGateway, "eklenti deposuna ulaşılamadı; kart bekliyor"
		}
		_, entry, found := tools.FindListed(lists, card.listed.MarketplaceID, card.listed.Plugin)
		if !found {
			return tools.PluginInstalled{}, http.StatusBadRequest, tools.ErrListedMismatch.Error()
		}
		installed, err = tools.VerifyListedPluginInstalled(entry, pluginID, sum, card.agentID)
	} else {
		installed, err = tools.VerifyPluginInstalled(card.source, sum, card.agentID)
	}
	if err != nil {
		return tools.PluginInstalled{}, http.StatusBadRequest, err.Error()
	}
	return installed, 0, ""
}
