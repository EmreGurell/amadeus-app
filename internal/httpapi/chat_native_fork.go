package httpapi

import (
	"log"

	"amadeus/internal/accounts"
	"amadeus/internal/harness"
)

// A branch of a native main chat (H3.2b). The branch's first turn names the
// parent chat (fork.cli_session_id, the ProviderID the parent's session event
// carried) and a turn of it (fork.anchor, the registry id the turn's done
// event carried as fork_anchor). When the branch can be real, the new chat's
// conversation starts as a copy of the parent's up to the end of that turn
// (harness.ForkChatMessages: tool calls, results and image references
// included) and its first turn sends only the user's own message with its own
// attachments; the session event says fork_mode "session". Otherwise the turn
// runs exactly as before H3.2b, a new chat fed the client's rebuilt context,
// and fork_mode says "rebuilt": nothing is refused for a branch that could not
// be opened.
//
// Everything is decided before anything is made (resolveNativeFork reads
// only), so a refused or failed branch leaves what a refused first message
// leaves: nothing. The parent's record and conversation are only read.
//
// What a branch does not take from its parent, as on a harness session's
// branch (harness_fork.go): approvals and session grants, the read record,
// checkpoints and the context measurement all hang on the session id, and the
// branch has its own. The effort and model come with its own request. Spilled
// tool output ("tam çıktı:" paths in the copied results and summaries) stays
// in the parent's spill folder, which the branch's tools may not reach.

// nativeFork is a branch nativeTurn can open: the parent's record and the
// conversation the branch starts from.
type nativeFork struct {
	parent   chatMetadata
	messages []harness.Message
	// account is the account the branch starts on: its parent's, or one
	// compatible with it when the parent's cannot be used (H3.2c).
	account accounts.Account
	// rule is the rule account was chosen by.
	rule nativeAccountRule
	// reads are the parent's read attachments of the turns the branch copies
	// (H3.6e, nativeForkReads): the branch still reads the files the copied
	// messages point at, and none a later turn of the parent brought.
	reads []nativeReadAttachment
}

// resolveNativeFork returns the real branch body.Fork asks for, or nil (the
// turn runs on the rebuilt context). The branch runs at the parent's endpoint
// and in its folder, on the parent's account or - when that one is cooling
// down, disabled or gone (H3.2c) - on one compatible with it, as the parent's
// own next turn would; with no such account it is not opened. The parent
// must be a native chat of the same brand and agent, idle, with its last turn
// known to be saved; the anchor must be a completed turn of its conversation
// that the copy can end at without carrying anything from a later turn.
func (d chatStreamDeps) resolveNativeFork(body chatStreamRequest) *nativeFork {
	f := body.Fork
	if f == nil || body.CLISessionID != "" || body.compact() || !nativeForkAnchorPattern.MatchString(f.Anchor) ||
		!chatForkIDPattern.MatchString(f.CLISessionID) {
		return nil
	}
	parent, reason := d.sessions.nativeForkParent(body, d.roots)
	if reason != "" {
		logNativeForkRebuilt(reason)
		return nil
	}
	account, rule, err := d.resumedChatAccount(body, parent)
	if err != nil {
		logNativeForkRebuilt("ebeveynin ucunda uyumlu hesap yok")
		return nil
	}
	conversation, err := d.sessions.loadNativeConversation(&chatSession{chatMetadata: parent})
	if err != nil {
		logNativeForkRebuilt("ebeveyn konuşması okunamadı")
		return nil
	}
	messages, err := harness.ForkChatMessages(conversation, f.Anchor)
	if err != nil {
		logNativeForkRebuilt(err.Error())
		return nil
	}
	return &nativeFork{parent: parent, messages: messages, account: account, rule: rule,
		reads: nativeForkReads(parent.ReadAttachments, conversation, messages)}
}

// logNativeForkRebuilt says why a branch runs on the rebuilt context. The
// reason names a rule, never an id or a path.
func logNativeForkRebuilt(reason string) {
	log.Printf("chat: native dal açılamadı, yeniden kurulan bağlamla sürüyor: %s", reason)
}

// nativeForkParent reads the record of the chat body.Fork names and checks it
// may be branched by this request; reason is empty when it may. The record is
// only read: neither it nor the in-memory entry of a parent is touched.
func (s *ChatStreamSessions) nativeForkParent(body chatStreamRequest, roots []string) (chatMetadata, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := chatAlias(body.Fork.CLISessionID, body.Brand)
	meta, exists, err := s.readAliasLocked(key)
	switch {
	case err != nil:
		return chatMetadata{}, "ebeveyn kaydı okunamadı"
	case !exists:
		return chatMetadata{}, "ebeveyn kaydı yok"
	case !validNativeChatMetadata(meta, body.Brand, body.Fork.CLISessionID):
		return chatMetadata{}, "ebeveyn native sohbet değil"
	case meta.Target != chatTarget(body):
		return chatMetadata{}, "ebeveyn başka ajanın"
	case meta.HistoryUnsaved:
		return chatMetadata{}, "ebeveynin son turu kaydedilmedi"
	case meta.AccountID == "" || meta.Endpoint == "":
		return chatMetadata{}, "ebeveynin hesabı yok"
	case meta.WorkDir == "":
		return chatMetadata{}, "ebeveynin klasörü yok"
	}
	if rec := s.records[key]; rec != nil && rec.active {
		// A turn (or a compaction) of the parent is running: its conversation
		// is about to change. Not worth telling a consistent copy apart.
		return chatMetadata{}, "ebeveynde tur sürüyor"
	}
	// The branch runs in the parent's folder: a chat without one shares the
	// parent's scratch folder (as a CLI chat's branch does, chatStreamDeps.
	// turn); a named folder must be the parent's own.
	if body.WorkDir == "" {
		if !s.isScratchWorkdir(meta.WorkDir) {
			return chatMetadata{}, "klasör ebeveyninkiyle aynı değil"
		}
	} else {
		allowed := append(append([]string{}, roots...), s.workspace)
		if len(roots) == 0 {
			allowed = nil
		}
		canonical, err := validateWorkdir(body.WorkDir, allowed)
		if err != nil || canonical != meta.WorkDir {
			return chatMetadata{}, "klasör ebeveyninkiyle aynı değil"
		}
	}
	return meta, ""
}
