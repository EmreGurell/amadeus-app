package harness

import "strings"

// An empty answer (H3.3 finding): the model ends its turn with no text and no
// tool call. A small local model does it when the server drops a call it could
// not parse. Without this the chat just ends, with nothing said.

// WithEmptyAnswerRetry asks the model once more, once a Run, when its answer
// is empty, and says so in a notice when it stays empty. For a conversation a
// person reads: a sub-agent that delivered its work through a tool may end
// silently.
func WithEmptyAnswerRetry() Option { return func(l *Loop) { l.emptyRetry = true } }

const (
	emptyRetryTR = "Model boş yanıt verdi, bir kez daha soruluyor."
	// emptyAnswerNote goes with the second request only (withEmptyAnswerNote).
	emptyAnswerNote = "(Amadeus notu, kullanıcı yazmadı: son yanıtın boş geldi. Kullanıcının isteğini yanıtla; gerekiyorsa yalnız sana verilen araçlardan birini çağır, işin bittiyse sonucu kısaca yaz.)"
	emptyAnswerTR   = "Model boş yanıt verdi. Soruyu yeniden yazabilir ya da başka bir model seçebilirsin."
	emptyCutTR      = "Model yanıt yazmadan uzunluk sınırına ulaştı. Daha kısa bir istek dene ya da başka bir model seç."
)

// emptyAnswer: neither text nor a tool call. Reasoning alone is no answer.
func emptyAnswer(r ProviderResult) bool {
	return strings.TrimSpace(r.Content) == "" && len(r.ToolCalls) == 0
}

func emptyAnswerNotice(stop string) string {
	if stop == StopMaxTokens {
		return emptyCutTR
	}
	return emptyAnswerTR
}

// withEmptyAnswerNote is messages with the note at the end, as the user's side
// speaking. The request alone carries it; the stored conversation does not.
func withEmptyAnswerNote(messages []Message) []Message {
	out := append([]Message(nil), messages...)
	if n := len(out); n > 0 && out[n-1].Role == RoleUser {
		out[n-1].Content = strings.TrimSpace(out[n-1].Content + "\n\n" + emptyAnswerNote)
		return out
	}
	return append(out, Message{Role: RoleUser, Content: emptyAnswerNote})
}
