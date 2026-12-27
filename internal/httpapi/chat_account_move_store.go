package httpapi

import (
	"errors"
	"log"
)

// The record side of moving a CLI chat to another account (H8.5b). The chat's
// provider session id stays; only the account it is bound to changes, after
// its session file is in the new account's config directory
// (claudesessions.Lister.Move).

// errMoveNoRecord: the store has no chat for the session id.
var errMoveNoRecord = errors.New("chat: no record for this session")

// committedAccountLocked is meta (read from an alias file) with the account
// its chat's canonical record commits to. A move writes the canonical record
// first and the alias after it (commitMove), like a rebind (bind): a move that
// stopped between them leaves an alias naming the old account next to a
// canonical record naming the new one, and the canonical record wins: the
// move's file is already in place, so the chat is on the new account. Only a
// canonical record of the same session that names an account speaks: every
// other chat's canonical record was written before it had one. Under mu.
func (s *ChatStreamSessions) committedAccountLocked(meta chatMetadata) chatMetadata {
	if !validChatBrand(meta.Brand) || meta.ProviderID == "" {
		return meta
	}
	canonical, ok, err := s.readCanonicalLocked(meta.ID)
	if err != nil || !ok || canonical.ProviderID != meta.ProviderID || canonical.AccountID == "" {
		return meta
	}
	meta.AccountID = canonical.AccountID
	return meta
}

// holdForMove finds the chat the session id names (claude brand only) and holds
// it as active, so no turn runs with it while its file is copied: a turn that
// comes meanwhile is refused as for any running chat. A running turn makes this
// errChatConflict. The caller releases it (release) however the move ends. The
// returned key is the one the record is held under.
func (s *ChatStreamSessions) holdForMove(providerID string) (*chatSession, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key, rec, err := s.loadRecordLocked(providerID, "claude")
	if err != nil {
		return nil, "", err
	}
	if rec == nil {
		return nil, "", errMoveNoRecord
	}
	if rec.active {
		return nil, "", errChatConflict
	}
	if err := s.makeRoom(key); err != nil {
		return nil, "", err
	}
	rec.active = true
	if rec.grants == nil {
		rec.grants = make(map[string]bool)
	}
	s.records[key] = rec
	return rec, key, nil
}

// commitMove binds the held chat to account. On disk the canonical record is
// written first with the new account (and the session it is bound to): that one
// atomic write is the commit, and a failure leaves the chat where it was. Then
// the alias is written, best effort: a failure is logged, the record in memory
// takes the account, and the canonical record already decides (committedAccountLocked,
// recoverRebinds). Wherever it stops, one binding holds. The steps run through
// the same test seams as a rebind's.
func (s *ChatStreamSessions) commitMove(rec *chatSession, key, account string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta := rec.chatMetadata
	meta.AccountID = account
	if err := s.rebindStep("canonical", func() error { return s.save(rec.ID, meta) }); err != nil {
		return err
	}
	if err := s.rebindStep("alias", func() error { return s.save(key, meta) }); err != nil {
		log.Printf("chat: account move %s: alias not written (the canonical record decides): %v", rec.ID, err)
	}
	rec.chatMetadata = meta
	return nil
}
