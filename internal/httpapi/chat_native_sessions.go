package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/harness"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/conversation"
	"amadeus/internal/harness/room"
)

// A native main chat (H3.1f) is a chat record like a CLI chat's, in the same
// store, with two differences. The gateway names the conversation itself
// (ProviderID, a random uuid it hands the client in the session event), since
// no CLI does; and the conversation the model has read lives in a store of the
// chat records' own (nativeChatConversationsDir), keyed by the record's bridge
// session id. The client's cli_session_id is only ever hashed into an alias
// key: a chat is found through its record, which pins its target, folder,
// account and endpoint, never by a name the client chose.

var (
	// errNativeChatNotFound: a resumed native chat has no record or no saved
	// conversation. Never answered by starting over with an empty one.
	errNativeChatNotFound = errors.New("Bu sohbetin model geçmişi bulunamadı, sohbet sürdürülemiyor. Yeni bir sohbet açın.")
	// errNativeChatAccountChanged: no account can serve the chat at its
	// endpoint on its model any more - its own is gone, disabled or now
	// sends requests elsewhere, and no compatible one is left (H3.2c).
	errNativeChatAccountChanged = errors.New("Bu sohbet başka bir hesapla ya da adresle başladı; hesap değiştiği için sürdürülemiyor. Yeni bir sohbet açın.")
	// errNativeChatUnsaved: the chat's last turn is not known to be in its
	// saved conversation (HistoryUnsaved: the save failed, or the gateway
	// stopped mid-turn). Going on from the saved conversation would hide what
	// that turn did and could run a tool again.
	errNativeChatUnsaved = errors.New("Bu sohbetin son turu model geçmişine eksiksiz kaydedilmedi, sohbet sürdürülemiyor. Yeni bir sohbet açın.")
	// errNativeChatNotMarked: the record could not be marked before a turn
	// (markNativeTurn), so the turn does not run.
	errNativeChatNotMarked = errors.New("Sohbet kaydı yazılamadı, tur başlatılmadı. Tekrar deneyin.")
)

// nativeChatConflict is errChatConflict (409) on a native main chat, said in
// the words the chat screen shows (H3.1f-2). A CLI chat keeps the bridge's own
// text.
type nativeChatConflict struct{ message string }

func (e nativeChatConflict) Error() string { return e.message }
func (e nativeChatConflict) Unwrap() error { return errChatConflict }

var (
	// errNativeChatBusy: the chat has a turn running (here or on another
	// path that took its session).
	errNativeChatBusy = nativeChatConflict{"Bu sohbette bir tur zaten sürüyor. Bitmesini bekleyin ya da durdurun."}
	// errNativeChatOtherAgent: the chat belongs to another agent.
	errNativeChatOtherAgent = nativeChatConflict{"Bu sohbet başka bir ajanla başladı; ajan değiştiği için sürdürülemiyor. Yeni bir sohbet açın."}
	// errNativeChatOtherFolder: the chat started in another folder.
	errNativeChatOtherFolder = nativeChatConflict{"Bu sohbet başka bir klasörde başladı; klasör değiştiği için sürdürülemiyor. Yeni bir sohbet açın."}
	// errNativeChatIDTaken: a fresh random id already had a record.
	errNativeChatIDTaken = nativeChatConflict{"Yeni sohbet açılamadı. Tekrar deneyin."}
)

// nativeChatConversationsDir is under the chat records' directory, apart from
// the harness conversations: a session id given to /v1/harness/stream or a
// room never reaches a main chat's conversation.
const nativeChatConversationsDir = "native-conversations"

// nativeChatSession is what acquireNative hands a native turn.
type nativeChatSession struct {
	rec *chatSession
	// resumed: the request named an existing chat.
	resumed bool
	// account is the account the turn runs on (H3.2c): a resumed chat's may
	// differ from its record's until the turn is built and marked.
	account accounts.Account
}

// newNativeChatProviderID is a random uuid (version 4): the shape a CLI's
// session id has, so clients treat it the same way.
func newNativeChatProviderID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], nil
}

func validNativeChatMetadata(meta chatMetadata, brand, providerID string) bool {
	return meta.Brand == brand && meta.ProviderID == providerID && room.IsChatBridgeSessionID(meta.ID) &&
		conversation.CheckSessionID(meta.ID) == nil
}

// acquireNative is acquire for a native main chat. b.Brand is the agent's
// (an accounts.NativeOnlyBrand), or a local server's, with an agent or
// without. choose is the account the turn runs on, asked
// with the chat's record (nil for a new chat) once the chat may go on: a new
// chat gets its record, alias and ProviderID here, on that account; a resumed
// one must exist, be idle, have the same target and folder, and be served at
// the same endpoint (H3.2c: by its own account or a compatible one, chosen by
// choose). The record of a resumed chat is not written with another account
// here: that waits for the turn to succeed (clearNativeTurn).
func (s *ChatStreamSessions) acquireNative(b chatStreamRequest, roots []string, choose func(rec *chatMetadata) (accounts.Account, error)) (nativeChatSession, error) {
	if !accounts.LocalServerBrand(b.Brand) && (!accounts.NativeOnlyBrand(b.Brand) || b.AgentID == "") {
		return nativeChatSession{}, fmt.Errorf("chat: %q marka için native sohbet oturumu kullanılamaz", b.Brand)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var rec *chatSession
	key := ""
	resumed := b.CLISessionID != ""
	if resumed {
		// The id comes from the client: only one shaped like the ids this
		// store hands out can name a chat.
		if !chatForkIDPattern.MatchString(b.CLISessionID) {
			return nativeChatSession{}, errNativeChatNotFound
		}
		key = chatAlias(b.CLISessionID, b.Brand)
		rec = s.records[key]
		if rec == nil {
			data, err := os.ReadFile(filepath.Join(s.dir, key+".json"))
			if errors.Is(err, os.ErrNotExist) {
				return nativeChatSession{}, errNativeChatNotFound
			}
			if err != nil {
				return nativeChatSession{}, err
			}
			rec = &chatSession{}
			if err = json.Unmarshal(data, &rec.chatMetadata); err != nil {
				return nativeChatSession{}, err
			}
		}
		if !validNativeChatMetadata(rec.chatMetadata, b.Brand, b.CLISessionID) {
			return nativeChatSession{}, fmt.Errorf("chat: invalid session metadata")
		}
		if rec.active {
			return nativeChatSession{}, errNativeChatBusy
		}
		if rec.Target != chatTarget(b) {
			return nativeChatSession{}, errNativeChatOtherAgent
		}
		if rec.HistoryUnsaved {
			return nativeChatSession{}, errNativeChatUnsaved
		}
	}
	var meta *chatMetadata
	if rec != nil {
		meta = &rec.chatMetadata
	}
	account, err := choose(meta)
	if err != nil {
		return nativeChatSession{}, err
	}
	if rec != nil && rec.Endpoint != account.EndpointDigest() {
		return nativeChatSession{}, errNativeChatAccountChanged
	}
	allowed := append(append([]string{}, roots...), s.workspace)
	if len(roots) == 0 {
		allowed = nil
	}
	workdir := b.WorkDir
	if workdir == "" && rec != nil {
		workdir = rec.WorkDir
	}
	if workdir != "" {
		canonical, err := validateWorkdir(workdir, allowed)
		if err != nil {
			return nativeChatSession{}, err
		}
		workdir = canonical
	}
	if rec != nil && rec.WorkDir != workdir {
		return nativeChatSession{}, errNativeChatOtherFolder
	}
	if rec == nil {
		provider, err := newNativeChatProviderID()
		if err != nil {
			return nativeChatSession{}, err
		}
		key = chatAlias(provider, b.Brand)
		if _, err := os.Stat(filepath.Join(s.dir, key+".json")); !errors.Is(err, os.ErrNotExist) {
			// A fresh random id that already has a record: refuse rather than
			// take over someone's chat.
			return nativeChatSession{}, errNativeChatIDTaken
		}
		rec = &chatSession{chatMetadata: chatMetadata{
			ID:    room.NewChatBridgeSessionID(strings.TrimPrefix(approval.NewID(), "ap-")),
			Brand: b.Brand, Target: chatTarget(b), ProviderID: provider, HeartbeatID: b.SessionID,
			AccountID: account.ID, Endpoint: account.EndpointDigest(), WorkDir: workdir,
		}}
	}
	if err := s.makeRoom(key); err != nil {
		return nativeChatSession{}, err
	}
	// A new chat's scratch folder is made only once the chat has a place
	// among the records: a refused one leaves no folder behind.
	scratch := ""
	if rec.WorkDir == "" {
		scratch = filepath.Join(s.workspace, rec.ID)
		if err := os.Mkdir(scratch, 0700); err != nil {
			return nativeChatSession{}, err
		}
		rec.WorkDir = scratch
	}
	pinProjectSources(rec, b)
	if err := s.save(key, rec.chatMetadata); err != nil {
		if scratch != "" {
			_ = os.Remove(scratch)
		}
		return nativeChatSession{}, err
	}
	rec.active, rec.touched = true, time.Now()
	if rec.grants == nil {
		rec.grants = make(map[string]bool)
	}
	s.records[key] = rec
	return nativeChatSession{rec: rec, resumed: resumed, account: account}, nil
}

// nativeConversations is the store of native main chat conversations, made
// on first use.
func (s *ChatStreamSessions) nativeConversations() (*conversation.Store, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conversations == nil {
		store, err := conversation.NewStore(filepath.Join(s.dir, nativeChatConversationsDir))
		if err != nil {
			return nil, err
		}
		s.conversations = store
	}
	return s.conversations, nil
}

// createNativeConversation starts a new chat's conversation, once its first
// turn is sure to run: empty, or for a branch (H3.2b) the copy it starts from.
// Create never writes over an existing conversation.
func (s *ChatStreamSessions) createNativeConversation(rec *chatSession, messages []harness.Message) error {
	store, err := s.nativeConversations()
	if err != nil {
		return err
	}
	if messages == nil {
		messages = []harness.Message{}
	}
	return store.Create(rec.ID, messages)
}

// removeNativeConversation takes back createNativeConversation, for a new chat
// whose first turn never ran.
func (s *ChatStreamSessions) removeNativeConversation(rec *chatSession) error {
	store, err := s.nativeConversations()
	if err != nil {
		return err
	}
	return store.Remove(rec.ID)
}

// loadNativeConversation reads what the model of rec's chat (a resumed one)
// has read so far; a chat without one is errNativeChatNotFound.
func (s *ChatStreamSessions) loadNativeConversation(rec *chatSession) ([]harness.Message, error) {
	store, err := s.nativeConversations()
	if err != nil {
		return nil, err
	}
	messages, err := store.Load(rec.ID)
	if errors.Is(err, conversation.ErrNotFound) {
		return nil, errNativeChatNotFound
	}
	return messages, err
}

func (s *ChatStreamSessions) saveNativeConversation(rec *chatSession, messages []harness.Message) error {
	store, err := s.nativeConversations()
	if err != nil {
		return err
	}
	return store.Save(rec.ID, messages)
}

// markNativeTurn writes on rec's record, before its turn runs, that its
// conversation is about to change (HistoryUnsaved); clearNativeTurn takes the
// mark off once the turn's conversation is saved. A gateway that stops
// mid-turn, or a turn whose save fails, leaves the mark on disk: the chat is
// then refused (errNativeChatUnsaved) rather than resumed from a conversation
// that is not what the model did. Each write replaces the record whole (save:
// a temporary file renamed over it), and rec changes only once it is on disk.
//
// accountID, when not empty, is written with the mark's removal (H3.2c): the
// account that served a successful turn last. The mark itself never changes
// the account. The endpoint never changes: every account a chat may move to
// has the same.
//
// reads, when not nil, is written with the mark (H3.6e): the chat's read
// attachments as the turn about to run hands them out, its own new ones
// included. The turn's conversation will carry their notes however it ends,
// so the list is on disk before it runs; a refused turn writes nothing.
func (s *ChatStreamSessions) markNativeTurn(rec *chatSession, reads []nativeReadAttachment) error {
	return s.setNativeRecord(rec, true, "", &reads)
}

func (s *ChatStreamSessions) clearNativeTurn(rec *chatSession, accountID string) error {
	return s.setNativeRecord(rec, false, accountID, nil)
}

// unmarkNativeTurn takes the mark off a resumed chat whose turn never ran
// (notRun) and puts back the read attachments it had before (reads).
func (s *ChatStreamSessions) unmarkNativeTurn(rec *chatSession, reads []nativeReadAttachment) error {
	return s.setNativeRecord(rec, false, "", &reads)
}

// setNativeAccount writes accountID on rec's record and leaves its mark as it
// is: a compaction's account (it carries no mark).
func (s *ChatStreamSessions) setNativeAccount(rec *chatSession, accountID string) error {
	s.mu.Lock()
	unsaved := rec.HistoryUnsaved
	s.mu.Unlock()
	return s.setNativeRecord(rec, unsaved, accountID, nil)
}

func (s *ChatStreamSessions) setNativeRecord(rec *chatSession, unsaved bool, accountID string, reads *[]nativeReadAttachment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta := rec.chatMetadata
	meta.HistoryUnsaved = unsaved
	if accountID != "" {
		meta.AccountID = accountID
	}
	if reads != nil {
		meta.ReadAttachments = append([]nativeReadAttachment(nil), (*reads)...)
		if len(meta.ReadAttachments) == 0 {
			meta.ReadAttachments = nil
		}
	}
	if err := s.save(chatAlias(rec.ProviderID, rec.Brand), meta); err != nil {
		return err
	}
	rec.HistoryUnsaved, rec.AccountID, rec.ReadAttachments = unsaved, meta.AccountID, meta.ReadAttachments
	return nil
}

// readAttachmentsOf is a copy of rec's read attachments (H3.6e).
func (s *ChatStreamSessions) readAttachmentsOf(rec *chatSession) []nativeReadAttachment {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]nativeReadAttachment(nil), rec.ReadAttachments...)
}

// discardNative takes back what acquireNative made for a new chat whose first
// turn never ran: its record, its alias file and its scratch folder (only
// when still empty: nothing ran in it). Errors are logged; what is left is an
// alias no client ever got.
func (s *ChatStreamSessions) discardNative(rec *chatSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := chatAlias(rec.ProviderID, rec.Brand)
	if s.records[key] == rec {
		delete(s.records, key)
	}
	if err := os.Remove(filepath.Join(s.dir, key+".json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("chat: kullanılmayan native sohbet kaydı silinemedi: %v", err)
	}
	if scratch := filepath.Join(s.workspace, rec.ID); rec.WorkDir == scratch {
		if err := os.Remove(scratch); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("chat: kullanılmayan native sohbet klasörü silinemedi: %v", err)
		}
	}
}
