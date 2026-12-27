package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// A chat's task list (H2.9f) in the gateway's native main chat. With
// -task-tools (HarnessDeps.TaskTools) every turn of the chat has the Task
// tools (TaskCreate, TaskGet, TaskList, TaskUpdate) instead of TodoWrite; the
// board lives in rooms.db (room.Store, session_tasks) under the chat's
// session id. Every change the tools make reaches the chat's running turns
// as a tasks event (stream and journal notice), and the board is read here:
//
//	GET /v1/chat/tasks?session_id=…   {session_id, tasks}
//
// (cli_session_id= is taken too, as by GET /v1/chat/goal.) There is no write
// endpoint: the model keeps the list.

// chatEventTasks is the stream event of a chat's task list changing.
const chatEventTasks = "tasks"

// errChatTaskStore: the gateway has no session store to keep boards in.
var errChatTaskStore = errors.New("görev deposu yapılandırılmamış (oturum durumu deposu yok)")

// chatTaskHost is the Task tools' host for a turn of sessionID, nil when the
// gateway runs without -task-tools (TodoWrite stays). A chat without a store
// gets a host that refuses with the reason; the tools' definitions are the
// same.
func chatTaskHost(deps *HarnessDeps, sessionID string) *tools.TaskHost {
	if deps == nil || !deps.TaskTools {
		return nil
	}
	// With -shared-tasks too, this is the one set of Task tools the chat has
	// (the engine adds none): its descriptions say the board is shared with the
	// helpers it invites, and TodoWrite is not there to point to.
	host := &tools.TaskHost{BoardID: sessionID, Shared: deps.sharedTasksOn(), NoTodoWrite: true}
	if deps.Engine == nil || deps.Engine.Room == nil {
		host.StoreErr = errChatTaskStore
	} else {
		host.Store = deps.Engine.Room
	}
	host.Changed = func(_ context.Context, c tools.TaskChange) {
		deps.goals.notify(sessionID, tasksEvent(c))
	}
	return host
}

// tasksEvent is the stream event of a task list change: the board after it,
// what changed and the notice line.
func tasksEvent(c tools.TaskChange) router.StreamEvent {
	board := c.Tasks
	if board == nil {
		board = []tools.TaskSummary{}
	}
	data, err := json.Marshal(board)
	if err != nil {
		data = json.RawMessage("[]")
	}
	return router.StreamEvent{Type: chatEventTasks, TaskChange: c.Kind, Tasks: data, Message: c.Message}
}

// handleChatTasks is GET /v1/chat/tasks (H2.9f): a chat's board, read only.
func handleChatTasks(w http.ResponseWriter, req *http.Request, deps *HarnessDeps, sessions *ChatStreamSessions) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "Yalnız GET destekleniyor")
		return
	}
	id, ok := chatSessionParam(w, req, sessions)
	if !ok {
		return
	}
	out := map[string]any{"session_id": id, "tasks": []tools.TaskSummary{}}
	if !validChatPlanSession(id) {
		writeJSON(w, http.StatusOK, out)
		return
	}
	if deps == nil || deps.Engine == nil || deps.Engine.Room == nil {
		writeError(w, http.StatusServiceUnavailable, "Görevler okunamıyor: "+errChatTaskStore.Error())
		return
	}
	board, err := deps.Engine.Room.BoardTasks(req.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Görevler okunamadı")
		return
	}
	out["tasks"] = tools.NewTaskBoard(board)
	writeJSON(w, http.StatusOK, out)
}
