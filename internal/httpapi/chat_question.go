package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"sync/atomic"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// The model asking the person a question (AskUserQuestion, H2.9b). The
// question is a broker request like an approval - same card address, same
// stream, same withdrawal when the CLI drops the call or the turn ends - and
// is answered at its own endpoint with answers, never with a decision.

const (
	// approvalKindQuestion marks a question's approval_request (Kind) and its
	// entry in the turn listing's awaiting kinds.
	approvalKindQuestion = "question"
	// The approval.decided decisions of a question.
	questionAnswered  = "answered"
	questionDismissed = "dismissed"
	// approvalKindPluginInstall marks the approval_request of a plugin the model
	// suggests (RequestPluginInstall, H8.2-4). Its approval.decided decisions
	// are pluginInstalled and questionDismissed.
	approvalKindPluginInstall = "plugin_install"
	pluginInstalled           = "installed"
	// maxQuestionAnswerBody bounds the answer endpoint's body: four questions,
	// five answers of 2000 characters each, with room for JSON.
	maxQuestionAnswerBody = 256 << 10
)

// chatQuestioner asks the chat's client a question through the broker on the
// same terms as chatPlanApprover: it ends with the turn, and a reply that
// races the turn's end is no reply. Registered for the Claude main chat
// (prepareChatBridge) and the native main chat (nativeChatTurn, H3.1f-2), not
// for Codex: it drops a long MCP call on its own and spends a model request on
// every poll while it waits (measured, H2.9b probe).
//
// The card closes exactly once, by whoever won the question in the broker: a
// withdrawal (the call or the turn ended first) tells the stream itself, and
// an answer the broker took - the answer endpoint said 200 - is published
// here as answered even when the turn ended right after, before the answer
// reached the model. The turn's end still wins the call: the model gets no
// reply, so the tool call is closed unanswered as on any stopped turn.
func chatQuestioner(turnCtx context.Context, broker *approval.Broker, sessionID string, sink func(router.StreamEvent)) tools.Questioner {
	return tools.QuestionerFunc(func(callCtx context.Context, callID string, questions []tools.Question) (tools.QuestionAnswers, error) {
		linked, unlink := context.WithCancel(callCtx)
		stop := context.AfterFunc(turnCtx, unlink)
		defer stop()
		defer unlink()
		if err := turnCtx.Err(); err != nil {
			return tools.QuestionAnswers{}, err
		}
		input, err := json.Marshal(map[string]any{"questions": questions})
		if err != nil {
			return tools.QuestionAnswers{}, err
		}
		id := approval.NewID()
		reply, err := broker.AskQuestion(approval.WithTurn(linked, approval.TurnFrom(turnCtx)), approval.Request{
			ID: id, SessionID: sessionID, Tool: approval.ToolAskUserQuestion,
			Input: input, CallID: callID, Summary: questionSummary(questions),
		})
		if hook := testHookQuestionReplied.Load(); hook != nil {
			(*hook)()
		}
		answered := err == nil || errors.Is(err, approval.ErrAnswerNotDelivered)
		if answered {
			sink(questionDecidedEvent(id, reply))
		}
		if turnCtx.Err() != nil {
			return tools.QuestionAnswers{}, turnCtx.Err()
		}
		if err != nil {
			return tools.QuestionAnswers{}, err
		}
		return tools.QuestionAnswers{Answers: reply.Answers, Dismissed: reply.Dismissed}, nil
	})
}

// testHookQuestionReplied, when set (tests only), runs in chatQuestioner once
// the broker has ended the question, before the card is closed. Atomic: it
// is read on the turn's (or the bridge's MCP) goroutine.
var testHookQuestionReplied atomic.Pointer[func()]

// questionSummary is the line a listing shows for a pending question.
func questionSummary(questions []tools.Question) string {
	if len(questions) == 0 {
		return "Soru"
	}
	return questions[0].Question
}

func questionDecidedEvent(approvalID string, reply approval.QuestionReply) router.StreamEvent {
	ev := router.StreamEvent{Type: string(sessionlog.ApprovalDecided), ApprovalID: approvalID, Decision: questionAnswered, Answers: reply.Answers}
	if reply.Dismissed {
		ev.Decision, ev.Answers = questionDismissed, nil
	}
	return ev
}

type harnessAnswerRequest struct {
	Answers   map[string]json.RawMessage
	Dismissed bool
	// InstalledPluginID is set by {"installed": {"plugin_id": ...}} (H8.2-4).
	InstalledPluginID string
}

// pluginIDPattern is what a plugin id may look like in an answer: the
// backend's own ids, bounded.
var pluginIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

// readQuestionAnswerBody reads the answer endpoint's body whole and accepts
// exactly three shapes: {"answers": {...}} (with "dismissed" absent or false),
// {"dismissed": true}, or {"installed": {"plugin_id": "..."}} (alone). One JSON object and nothing after it; keys matched
// exactly (encoding/json's case folding would let through spellings the
// backend proxy refuses). A non-zero status means refused, with a message
// that quotes nothing from the body. Nothing here touches the broker, so a
// refused body leaves the question waiting.
func readQuestionAnswerBody(w http.ResponseWriter, req *http.Request) (harnessAnswerRequest, int, string) {
	data, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxQuestionAnswerBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return harnessAnswerRequest{}, http.StatusRequestEntityTooLarge, "answer body exceeds the size limit"
		}
		return harnessAnswerRequest{}, http.StatusBadRequest, "answer body could not be read"
	}
	const notOneObject = "answer body must be a single JSON object"
	dec := json.NewDecoder(bytes.NewReader(data))
	var fields map[string]json.RawMessage
	if err := dec.Decode(&fields); err != nil || fields == nil {
		return harnessAnswerRequest{}, http.StatusBadRequest, notOneObject
	}
	if _, err := dec.Token(); err != io.EOF {
		return harnessAnswerRequest{}, http.StatusBadRequest, notOneObject
	}
	const shape = `answer body must be {"answers": {...}}, {"dismissed": true} or {"installed": {"plugin_id": "..."}}`
	var body harnessAnswerRequest
	for key, value := range fields {
		switch key {
		case "answers":
			// null decodes to a nil map: refused below like a missing key.
			if json.Unmarshal(value, &body.Answers) != nil || body.Answers == nil {
				return harnessAnswerRequest{}, http.StatusBadRequest, shape
			}
		case "installed":
			var installed map[string]json.RawMessage
			if json.Unmarshal(value, &installed) != nil || len(installed) != 1 {
				return harnessAnswerRequest{}, http.StatusBadRequest, shape
			}
			raw, ok := installed["plugin_id"]
			var id string
			if !ok || json.Unmarshal(raw, &id) != nil || !pluginIDPattern.MatchString(id) {
				return harnessAnswerRequest{}, http.StatusBadRequest, shape
			}
			body.InstalledPluginID = id
		case "dismissed":
			var dismissed *bool
			if json.Unmarshal(value, &dismissed) != nil || dismissed == nil {
				return harnessAnswerRequest{}, http.StatusBadRequest, shape
			}
			body.Dismissed = *dismissed
		default:
			return harnessAnswerRequest{}, http.StatusBadRequest, "answer body has an unknown field"
		}
	}
	shapes := 0
	for _, present := range []bool{body.Answers != nil, body.Dismissed, body.InstalledPluginID != ""} {
		if present {
			shapes++
		}
	}
	if shapes != 1 {
		return harnessAnswerRequest{}, http.StatusBadRequest, shape
	}
	return body, 0, ""
}

type harnessAnswerResponse struct {
	ApprovalID string `json:"approval_id"`
	Decision   string `json:"decision"`
}

// handleHarnessQuestionAnswer answers a question: POST
// /v1/harness/approvals/{approval_id}/answer with {"answers": {<question>:
// <label or text, or a list for multi-select>}} or {"dismissed": true}. The
// sibling of the decision endpoint, under the same address and the same
// authorization. Only a question waiting in this process can be answered: a
// question is never kept on disk (the bridge's wait is the CLI's open call,
// and `amadeus chat` asks on its own terminal).
func handleHarnessQuestionAnswer(w http.ResponseWriter, req *http.Request, deps *HarnessDeps) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	if deps == nil || deps.Broker == nil {
		writeError(w, http.StatusServiceUnavailable, "harness yapılandırılmamış")
		return
	}
	approvalID := req.PathValue("approval_id")
	if approvalID == "" {
		writeError(w, http.StatusBadRequest, "approval_id is required")
		return
	}
	body, status, msg := readQuestionAnswerBody(w, req)
	if status != 0 {
		writeError(w, status, msg)
		return
	}

	var asked *approval.Request
	for _, p := range deps.Broker.Pending() {
		if p.ID == approvalID {
			r := p.Request
			asked = &r
			break
		}
	}
	if asked == nil {
		writeError(w, http.StatusNotFound, "bekleyen böyle bir soru yok: "+approvalID)
		return
	}
	if !approval.IsAnswerable(*asked) {
		writeError(w, http.StatusBadRequest, "bu bir onay isteği; karar /v1/harness/approvals/{id} ucundan verilir")
		return
	}
	// Answers belong to a question, an install to a plugin request: a body of
	// the other kind is refused here and the card keeps waiting.
	if (approval.IsPluginInstall(*asked) && body.Answers != nil) || (approval.IsQuestion(*asked) && body.InstalledPluginID != "") {
		writeError(w, http.StatusBadRequest, "bu istek bu türde bir cevap kabul etmiyor")
		return
	}
	reply := approval.QuestionReply{Dismissed: body.Dismissed}
	if body.InstalledPluginID != "" {
		installed, status, msg := deps.verifyPluginAnswer(req.Context(), approvalID, body.InstalledPluginID)
		if status != 0 {
			writeError(w, status, msg)
			return
		}
		reply.Installed = &installed
	} else if !body.Dismissed {
		questions, err := tools.ParseQuestions(asked.Input)
		if err != nil {
			// The parse error may quote the stored question; it stays out.
			writeError(w, http.StatusInternalServerError, "soru okunamadı")
			return
		}
		answers, err := tools.ValidateQuestionAnswers(questions, body.Answers)
		if err != nil {
			writeError(w, http.StatusBadRequest, "geçersiz cevap: "+err.Error())
			return
		}
		reply.Answers = answers
	}
	switch err := deps.Broker.Answer(approvalID, reply); {
	case errors.Is(err, approval.ErrUnknownApproval):
		writeError(w, http.StatusNotFound, "bekleyen böyle bir soru yok: "+approvalID)
		return
	case errors.Is(err, approval.ErrNotQuestion), errors.Is(err, approval.ErrWrongAnswerKind):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	decision := questionAnswered
	switch {
	case body.Dismissed:
		decision = questionDismissed
	case body.InstalledPluginID != "":
		decision = pluginInstalled
	}
	writeJSON(w, http.StatusOK, harnessAnswerResponse{ApprovalID: approvalID, Decision: decision})
}
