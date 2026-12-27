package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRoutineResultCannotResumeProviderSession(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(`{"prompt":"continue","cli_session_id":"routine-result:42"}`))
	w := httptest.NewRecorder()
	handleChatStream(w, req, nil, chatStreamDeps{})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
}
