package httpapi

import (
	"context"
	"net/http"
	"strconv"

	"amadeus/internal/callerenv"
	"amadeus/internal/harness/room"
	"amadeus/internal/systemresources"
)

func WithSystemResources(service *systemresources.Service) HandlerOption {
	return func(config *handlerConfig) { config.resources = service }
}
func handleSystemResources(w http.ResponseWriter, req *http.Request, service *systemresources.Service) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	if service == nil {
		writeError(w, http.StatusServiceUnavailable, "resource collection unavailable")
		return
	}
	snapshot, err := service.Snapshot(req.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "resource collection unavailable")
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}
func handleSystemResourceStop(w http.ResponseWriter, req *http.Request, service *systemresources.Service) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	raw := req.PathValue("pid")
	pid, err := strconv.Atoi(raw)
	if err != nil || pid <= 0 || strconv.Itoa(pid) != raw {
		writeError(w, http.StatusBadRequest, "invalid process id")
		return
	}
	if service == nil || !service.Registry.Stop(pid) {
		writeError(w, http.StatusNotFound, "owned CLI process group not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pid": pid, "status": "cancel_requested"})
}

func resourceOwner(ctx context.Context, store *room.Store, sessionID, turnID string) systemresources.Owner {
	owner := systemresources.Owner{SessionID: sessionID, TurnID: turnID}
	if store != nil && sessionID != "" {
		if id, found, err := store.RoomForSession(ctx, sessionID); err == nil && found {
			owner.RoomID = id
		}
	}
	return owner
}
func (d *HarnessDeps) resourceContext(ctx context.Context, sessionID, turnID string) context.Context {
	var store *room.Store
	if d.Engine != nil {
		store = d.Engine.Room
	}
	// Every run goes through here, so the processes it starts know whose they are (callerenv).
	ctx = callerenv.WithSession(ctx, sessionID)
	return systemresources.WithOwner(ctx, resourceOwner(ctx, store, sessionID, turnID), func() bool { return d.interruptTurn(turnID) })
}
