package httpapi

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/conversation"
	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/provider/openaicompat/preset"
	"amadeus/internal/harness/room"
)

const maxChatSessions = 256

// errPlanModeBrand is a client input error: plan mode is Claude's bridge's
// and the native main chat's (H3.6g).
var errPlanModeBrand = errors.New("plan modu yalnız Claude ve API sağlayıcılı sohbetlerde var")

// errEffortAgent is a client input error: an agent's chat takes an effort
// only on the native main chat (H3.6d). The text is the one every agent was
// refused with before.
var errEffortAgent = errors.New("effort cannot be used with agent_id")
var errCompactBrand = errors.New("sıkıştırma bu hedefin sohbetlerinde yok")

var errChatConflict = errors.New("chat: conversation is active or its target, workdir or account changed")

// ChatStreamSessions stores provider references on disk. Session permissions
// are deliberately lost on restart or cache eviction.
type ChatStreamSessions struct {
	mu             sync.Mutex
	dir, workspace string
	records        map[string]*chatSession
	// revoked mirrors HarnessDeps.revokedGrants for chat sessions.
	revoked map[string]struct{}
	// conversations holds native main chats' conversations
	// (nativeConversations); nil until the first native chat.
	conversations *conversation.Store
	// Test seams, nil in the gateway. failSave, under mu, can fail a record
	// write before it happens; beforeNativeRun runs at the start of a native
	// turn's run, before anything is sent. nativeRunReturned runs once a
	// native turn's loop has returned, before its input closes;
	// nativeInputClosed right after it closed, before the save (H3.6c).
	// beforeNativeBuild runs once a native turn's account is chosen, before
	// Build; nativeFailoverListed once a failover listed its candidates,
	// before it uses one (H3.2c).
	failSave func(chatMetadata) error
	// failRebindStep, under mu, can fail a step of a rebind (bind, H3.2d:
	// "canonical", "alias", "remove") before it happens; afterRebindStep runs
	// once one is done.
	failRebindStep       func(step string) error
	afterRebindStep      func(step string)
	beforeNativeRun      func(turnID string)
	nativeRunReturned    func(turnID string)
	nativeInputClosed    func(turnID string)
	beforeNativeBuild    func()
	nativeFailoverListed func()
	// readAttachmentLookup runs before an earlier turn's read attachment is
	// looked up in the store (priorReadView, H3.6e).
	readAttachmentLookup func(id string)
}
type chatMetadata struct {
	ID               string `json:"id"`
	Brand            string `json:"brand"`
	Target           string `json:"target"`
	WorkDir          string `json:"workdir"`
	AccountID        string `json:"account_id,omitempty"`
	ProviderID       string `json:"provider_id,omitempty"`
	HeartbeatID      string `json:"first_heartbeat_id,omitempty"`
	RoomDeliveredSeq int    `json:"room_delivered_seq,omitempty"`
	// ProjectID and ProjectSourceIndex pin the project source index this
	// chat's CLI session started with (H2.2c). The index is part of the
	// identity text, which sits in the provider's cached prefix; taking the
	// live index every turn would rewrite the whole history whenever a source
	// is added, removed or summarized. Zero ProjectID means nothing is pinned.
	ProjectID          int    `json:"project_id,omitempty"`
	ProjectSourceIndex string `json:"project_source_index,omitempty"`
	// Memory pins the memory block at the end of a CLI chat's identity text,
	// with the layer digests the chat knows (H4.1e, chatTurn.applyMemory).
	// Same reason as the source index: the block sits in the cached prefix,
	// so a later turn sends these bytes and is told of a change in its user
	// message instead. Nil: nothing pinned (a new chat, a record from before
	// H4.1e, a compaction seen); the next turn pins from the disk. Never
	// changed in place: an update replaces the pointer, under mu.
	Memory *memory.CLIPin `json:"memory,omitempty"`
	// MemoryRev counts the pins the record has held: it moves whenever the
	// pin is replaced or cleared (pinMemory, clearMemory), never for an
	// update or an own write over the same pin (H4.1e fix2). A turn reads it
	// with the pin, and what it commits later is applied only while it is
	// still the record's: an old turn's late commit never lands on a newer
	// turn's pin.
	MemoryRev uint64 `json:"memory_rev,omitempty"`
	// Endpoint pins where a native main chat's account sends its requests
	// (accounts.Account.EndpointDigest, H3.1f). Empty on every CLI chat.
	Endpoint string `json:"endpoint,omitempty"`
	// HistoryUnsaved marks a native main chat whose conversation may not hold
	// its last turn: set before each turn, cleared once the turn is saved
	// (markNativeTurn). A marked chat is not resumed (errNativeChatUnsaved).
	// False on every CLI chat.
	HistoryUnsaved bool `json:"history_unsaved,omitempty"`
	// ReadAttachments are the attachments a native main chat's model reads
	// with Read rather than in its prompt (H3.6e: a text too large to embed,
	// a PDF), oldest first: ids, never paths. Every turn hands them out again
	// as read-only roots (nativeReadRoots), so a later turn still reads an
	// earlier turn's file. Absent on every CLI chat and on older records.
	ReadAttachments []nativeReadAttachment `json:"read_attachments,omitempty"`
}
type chatSession struct {
	chatMetadata
	active  bool
	touched time.Time
	grants  map[string]bool
	// rebind is the provider session a new chat's running turn may replace
	// (markRebind, H3.2d): its attempt on that session hit a usage limit
	// before any content, so the retry's session, on another account or the
	// same one after a wait, takes its place once it is named (bind). Until
	// then the record stays bound to it: its alias still finds this running
	// chat, and a retry that never names a session leaves the chat on it.
	// Memory only, under mu; cleared by bind and when the turn ends (release).
	rebind string
}

func NewChatStreamSessions(stateDir string) (*ChatStreamSessions, error) {
	if stateDir == "" {
		return nil, fmt.Errorf("chat: state directory is required")
	}
	dir := filepath.Join(stateDir, "chat-stream")
	workspace := filepath.Join(dir, "workspaces")
	if err := os.MkdirAll(workspace, 0700); err != nil {
		return nil, err
	}
	root, err := validateWorkdir(workspace, nil)
	if err != nil {
		return nil, err
	}
	s := &ChatStreamSessions{dir: dir, workspace: root, records: make(map[string]*chatSession)}
	s.recoverRebinds()
	return s, nil
}

func chatAlias(provider string, brands ...string) string {
	brand := "claude"
	if len(brands) > 0 && brands[0] != "" {
		brand = brands[0]
	}
	// Both providers use the established brand-NUL-provider hash shape. For
	// Claude this deliberately matches aliases written before brand-aware
	// sessions; Codex gets its own namespace.
	key := brand + "\x00" + provider
	return fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
}
func chatTarget(b chatStreamRequest) string {
	if b.AgentID != "" {
		return "agent:" + b.AgentID
	}
	brand := b.Brand
	if brand == "" {
		brand = "claude"
	}
	return "brand:" + brand
}

func validChatBrand(brand string) bool { return accounts.BridgeCLIBrand(brand) }

// compactChatBrand: the CLI can compact its own conversation. agy offers it as
// a slash command only, whose outcome its protocol does not report.
func compactChatBrand(brand string) bool { return brand == "claude" || brand == "codex" }

func validChatMetadata(meta chatMetadata, brand, providerID string) bool {
	return meta.Brand == brand && meta.ProviderID == providerID && room.IsChatBridgeSessionID(meta.ID)
}

// chatLookupBrands are the brands a provider session id (a client's
// cli_session_id) is looked up under: the CLI chats' own, then every brand a
// native main chat runs on (H3.1f-2). The id is only ever hashed into an alias
// key, never a path; a record is found under its own brand only.
func chatLookupBrands() []string {
	brands := accounts.BridgeCLIBrands()
	for _, p := range preset.All() {
		brands = append(brands, p.Name)
	}
	return append(brands, accounts.LocalServerBrands()...)
}

// validLookupMetadata checks a record found by chatLookupBrands against the
// brand it was found under: a CLI chat's as before, a native chat's with the
// stricter rule acquireNative applies.
func validLookupMetadata(meta chatMetadata, brand, providerID string) bool {
	if validChatBrand(brand) {
		return validChatMetadata(meta, brand, providerID)
	}
	return validNativeChatMetadata(meta, brand, providerID)
}

// chatMetadataForCLI resolves a provider alias without acquiring or touching a chat.
func (s *ChatStreamSessions) chatMetadataForCLI(providerID string) (chatMetadata, error) {
	if s == nil || providerID == "" {
		return chatMetadata{}, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	var found *chatMetadata
	for _, brand := range chatLookupBrands() {
		key := chatAlias(providerID, brand)
		meta, exists, err := s.readAliasLocked(key)
		if err != nil {
			return chatMetadata{}, err
		}
		if !exists {
			continue
		}
		if meta.Brand == "" && brand == "claude" {
			meta.Brand = brand
		}
		if !validLookupMetadata(meta, brand, providerID) {
			return chatMetadata{}, fmt.Errorf("chat: invalid session metadata")
		}
		if found != nil {
			return chatMetadata{}, fmt.Errorf("chat: provider session ID is ambiguous across brands")
		}
		copy := meta
		found = &copy
	}
	if found == nil {
		return chatMetadata{}, nil
	}
	return *found, nil
}

func (s *ChatStreamSessions) readAliasLocked(key string) (chatMetadata, bool, error) {
	if rec := s.records[key]; rec != nil {
		return rec.chatMetadata, true, nil
	}
	data, err := os.ReadFile(filepath.Join(s.dir, key+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return chatMetadata{}, false, nil
	}
	if err != nil {
		return chatMetadata{}, false, err
	}
	var meta chatMetadata
	if err = json.Unmarshal(data, &meta); err != nil {
		return chatMetadata{}, false, err
	}
	if stale, err := s.staleAliasLocked(key, meta); err != nil || stale {
		return chatMetadata{}, false, err
	}
	return s.committedAccountLocked(meta), true, nil
}

// chatMetadataForHeartbeat resolves only an in-memory first turn; heartbeat
// identifiers are deliberately not persisted as a session lookup key.
func (s *ChatStreamSessions) chatMetadataForHeartbeat(heartbeatID string) (chatMetadata, bool) {
	if s == nil || heartbeatID == "" {
		return chatMetadata{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rec := range s.records {
		if rec.active && rec.HeartbeatID == heartbeatID {
			return rec.chatMetadata, true
		}
	}
	return chatMetadata{}, false
}

func (s *ChatStreamSessions) roomDeliveryTarget(providerID, heartbeatID string) (chatMetadata, bool, error) {
	if s == nil {
		return chatMetadata{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	meta, _, _, found, err := s.roomDeliveryTargetLocked(providerID, heartbeatID)
	return meta, found, err
}

func (s *ChatStreamSessions) roomDeliveryTargetLocked(providerID, heartbeatID string) (chatMetadata, *chatSession, string, bool, error) {
	var meta chatMetadata
	var rec *chatSession
	var key string
	found := false
	if providerID != "" {
		for _, brand := range chatLookupBrands() {
			candidateKey := chatAlias(providerID, brand)
			candidate, exists, err := s.readAliasLocked(candidateKey)
			if err != nil {
				return chatMetadata{}, nil, "", false, err
			}
			if !exists {
				continue
			}
			if candidate.Brand == "" && brand == "claude" {
				candidate.Brand = brand
			}
			if !validLookupMetadata(candidate, brand, providerID) {
				return chatMetadata{}, nil, "", false, fmt.Errorf("chat: invalid session metadata")
			}
			if found {
				return chatMetadata{}, nil, "", false, fmt.Errorf("chat: provider session ID is ambiguous across brands")
			}
			key, meta, found = candidateKey, candidate, true
			rec = s.records[candidateKey]
		}
	}
	if !found && heartbeatID != "" {
		for recordKey, candidate := range s.records {
			if candidate.HeartbeatID == heartbeatID {
				key, rec, meta, found = recordKey, candidate, candidate.chatMetadata, true
				break
			}
		}
	}
	if !found || (!strings.HasPrefix(meta.Target, "agent:") && !strings.HasPrefix(meta.Target, "brand:")) {
		return chatMetadata{}, nil, "", false, nil
	}
	return meta, rec, key, true, nil
}

// acknowledgeRoomDelivery updates chat metadata directly. It intentionally
// shares only the metadata mutex and never calls acquire, so active turns can
// record a client delivery without conflicting with their stream.
func (s *ChatStreamSessions) acknowledgeRoomDelivery(providerID, heartbeatID string, seq, maxSeq int) (int, bool, error) {
	if s == nil {
		return 0, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	meta, rec, key, found, err := s.roomDeliveryTargetLocked(providerID, heartbeatID)
	if err != nil {
		return 0, false, err
	}
	if !found {
		return 0, false, nil
	}
	previousSeq := meta.RoomDeliveredSeq
	if seq > maxSeq {
		seq = maxSeq
	}
	if meta.RoomDeliveredSeq > maxSeq {
		meta.RoomDeliveredSeq = maxSeq
	}
	if seq > meta.RoomDeliveredSeq {
		meta.RoomDeliveredSeq = seq
	}
	if meta.RoomDeliveredSeq != previousSeq {
		if err := s.save(key, meta); err != nil {
			return 0, false, err
		}
		if rec != nil {
			// ACK owns only the sequence field; rewriting the embedded struct races
			// active turns reading their immutable workdir/account fields.
			rec.RoomDeliveredSeq = meta.RoomDeliveredSeq
		}
	}
	return meta.RoomDeliveredSeq, true, nil
}

// loadRecordLocked finds the record a provider session id of brand names: in
// memory, or read from its alias file (a stale alias is redirected to the
// session its chat is bound to now). A nil record is no chat. key is the one
// the record is held under, or the alias a new one would be ("" without an
// id). Under mu. acquire and the account move (holdForMove) share it.
func (s *ChatStreamSessions) loadRecordLocked(providerID, brand string) (string, *chatSession, error) {
	key := ""
	if providerID != "" {
		key = chatAlias(providerID, brand)
	}
	rec := s.records[key]
	if rec == nil && key != "" {
		data, err := os.ReadFile(filepath.Join(s.dir, key+".json"))
		if err == nil {
			rec = &chatSession{}
			if err = json.Unmarshal(data, &rec.chatMetadata); err != nil {
				return "", nil, err
			}
			if rec.Brand == "" && brand == "claude" {
				rec.Brand = brand
			}
			if !validChatBrand(brand) || !validChatMetadata(rec.chatMetadata, brand, providerID) {
				return "", nil, fmt.Errorf("chat: invalid session metadata")
			}
			// An alias a rebind left behind still knows its chat: the request
			// is that chat's and runs on the session it is bound to now
			// (H3.2d fix 3). The id it came with goes nowhere.
			stale, err := s.staleAliasLocked(key, rec.chatMetadata)
			if err != nil {
				return "", nil, err
			}
			if stale {
				if key, rec, err = s.redirectStaleLocked(rec.ID, brand); err != nil {
					return "", nil, err
				}
			} else {
				rec.chatMetadata = s.committedAccountLocked(rec.chatMetadata)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", nil, err
		}
	}
	return key, rec, nil
}

func (s *ChatStreamSessions) acquire(b chatStreamRequest, roots []string) (*chatSession, error) {
	if b.Brand == "" {
		b.Brand = "claude"
	}
	if !validChatBrand(b.Brand) {
		return nil, fmt.Errorf("chat: %q marka için harness oturumu kullanılamaz", b.Brand)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key, rec, err := s.loadRecordLocked(b.CLISessionID, b.Brand)
	if err != nil {
		return nil, err
	}
	if rec != nil && (rec.active || rec.Target != chatTarget(b)) {
		return nil, errChatConflict
	}
	allowed := append(append([]string{}, roots...), s.workspace)
	// Empty global roots preserve validateWorkdir's existing unrestricted policy.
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
			return nil, err
		}
		workdir = canonical
	}
	if rec != nil && rec.WorkDir != workdir {
		return nil, errChatConflict
	}
	if rec == nil {
		rec = &chatSession{chatMetadata: chatMetadata{ID: room.NewChatBridgeSessionID(strings.TrimPrefix(approval.NewID(), "ap-")), Brand: b.Brand, Target: chatTarget(b), ProviderID: b.CLISessionID, HeartbeatID: b.SessionID}}
		if workdir == "" {
			workdir = filepath.Join(s.workspace, rec.ID)
			if err := os.Mkdir(workdir, 0700); err != nil {
				return nil, err
			}
		}
		rec.WorkDir = workdir
	}
	if key == "" {
		key = rec.ID
	}
	if err := s.makeRoom(key); err != nil {
		return nil, err
	}
	pinProjectSources(rec, b)
	if err := s.save(key, rec.chatMetadata); err != nil {
		return nil, err
	}
	rec.active, rec.touched = true, time.Now()
	if rec.grants == nil {
		rec.grants = make(map[string]bool)
	}
	s.records[key] = rec
	return rec, nil
}

// forkParent returns the gateway chat whose CLI session a branch request names
// (H2.8c), when this turn may branch it. The id comes from the client, so the
// only sessions it can name are ones this gateway's chats own (an alias in
// this store - never another CLI session in the account's config, a room's or
// a sub-agent's): a Claude or Codex chat of the request's brand, with the same
// target, that has run a turn on an account. Anyone who may resume a chat may
// branch it; branching reads the parent and never writes it. Account and
// folder are matched per candidate (chatTurn.streamFork). Anything else
// returns nil and the turn runs on the rebuilt context.
//
// The branch is a new chat record (the request has no CLISessionID): its own
// bridge session id, and its own alias once the CLI names the new session
// (bind). Nothing ties it to the parent's record afterwards. A Claude
// branch's CLI transcript is a copy (seen live: it resumes with the parent's
// file gone); a Codex branch's rollout points into the parent's by byte
// offset (cliexec/codex_fork.go), so it needs the parent's rollout file, which
// removing the parent chat does not touch: neither the gateway nor the backend
// deletes CLI session files.
func (s *ChatStreamSessions) forkParent(b chatStreamRequest) *chatMetadata {
	if s == nil || b.Fork == nil || !chatForkBrand(b.Brand) {
		return nil
	}
	meta, err := s.chatMetadataForCLI(b.Fork.CLISessionID)
	if err != nil || meta.ID == "" || meta.Brand != b.Brand || meta.Target != chatTarget(b) ||
		meta.AccountID == "" || meta.WorkDir == "" || meta.ProviderID != b.Fork.CLISessionID {
		return nil
	}
	return &meta
}

// chatForkBrand: the CLI can branch its own session at a given turn. Claude
// does it with --fork-session --resume-session-at, Codex with app-server's
// thread/fork (cliexec.RunForkStream).
func chatForkBrand(brand string) bool {
	return brand == "claude" || brand == "codex"
}

// isScratchWorkdir: dir is the folder the store made for a chat started
// without one.
func (s *ChatStreamSessions) isScratchWorkdir(dir string) bool {
	return dir != "" && filepath.Dir(dir) == s.workspace
}

// pinProjectSources keeps the pinned source index while the chat stays on the
// same project and CLI session. It is taken again when the project changes or
// is removed from the chat, on a new CLI session (first turn, fork: no
// CLISessionID), and for a record written before pinning existed (one rewrite).
func pinProjectSources(rec *chatSession, b chatStreamRequest) {
	if b.ChatProjectID == nil {
		rec.ProjectID, rec.ProjectSourceIndex = 0, ""
		return
	}
	if b.CLISessionID == "" || rec.ProjectID != *b.ChatProjectID {
		rec.ProjectID, rec.ProjectSourceIndex = *b.ChatProjectID, b.ProjectSourceIndex
	}
}

// memoryPin is rec's pinned memory state (zero: nothing pinned).
func (s *ChatStreamSessions) memoryPin(rec *chatSession) memory.CLIPin {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec.Memory == nil {
		return memory.CLIPin{}
	}
	return *rec.Memory
}

// memoryState is rec's pinned memory state (zero: nothing pinned) and the
// record's MemoryRev, read together.
func (s *ChatStreamSessions) memoryState(rec *chatSession) (memory.CLIPin, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec.Memory == nil {
		return memory.CLIPin{}, rec.MemoryRev
	}
	return *rec.Memory, rec.MemoryRev
}

// errMemoryPinMoved: the record's pin is no longer the one the turn read.
var errMemoryPinMoved = errors.New("chat: memory pin changed meanwhile")

// errMemoryRecordGone: the record is no longer the store's (evicted by
// makeRoom, or replaced): nothing is written through it.
var errMemoryRecordGone = errors.New("chat: record no longer held by the store")

// pinMemory makes pin rec's new pin (MemoryRev moves on) and saves the
// record, when rec still holds the pin of rev (errMemoryPinMoved
// otherwise). A turn that pins a new block calls it before its prompt goes
// out (chatTurn.applyMemory, H4.1e fix2): the block a CLI session gets is
// always the one its record holds, whatever happens to the turn afterwards.
// A save that fails puts the record back as it was and returns the error:
// the block must not be sent. The record's MemoryRev is returned.
//
// A record the store no longer holds (heldKeyLocked) is not written:
// errMemoryRecordGone, and the turn goes without a block. A turn's own record
// is active until release, so makeRoom does not evict it meanwhile.
func (s *ChatStreamSessions) pinMemory(rec *chatSession, rev uint64, pin memory.CLIPin) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key, ok := s.heldKeyLocked(rec)
	if !ok {
		return rec.MemoryRev, errMemoryRecordGone
	}
	if rec.MemoryRev != rev {
		return rec.MemoryRev, errMemoryPinMoved
	}
	old := rec.Memory
	held := pin
	rec.Memory, rec.MemoryRev = &held, rev+1
	if err := s.save(key, rec.chatMetadata); err != nil {
		rec.Memory, rec.MemoryRev = old, rev
		return rev, err
	}
	return rec.MemoryRev, nil
}

// commitMemory is updateMemory for a turn's commit once its prompt reached
// the CLI (chatTurn.deliverMemory): applied only while the record still holds
// the pin of rev, the one the turn read. A newer turn's pin (another view,
// a compaction's clear) is left as it is (H4.1e fix2): the old turn's update
// is then at most reported again.
func (s *ChatStreamSessions) commitMemory(rec *chatSession, rev uint64, next func(memory.CLIPin) memory.CLIPin) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec.MemoryRev != rev {
		return
	}
	s.setMemoryLocked(rec, next)
}

// clearMemory drops rec's pin (a compaction the gateway saw): the next turn
// pins again from the disk. MemoryRev moves on, so nothing an earlier turn
// still commits lands on it.
func (s *ChatStreamSessions) clearMemory(rec *chatSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key, ok := s.heldKeyLocked(rec)
	if !ok || rec.Memory == nil {
		return
	}
	rec.Memory = nil
	rec.MemoryRev++
	s.saveMemoryLocked(key, rec)
}

// updateMemory sets rec's pinned memory state to next(current), whatever its
// MemoryRev: the chat's own Memory write (an MCP call on its own goroutine,
// an earlier turn's late one too), which memory.CLIPin.OwnWrite applies to
// the pin the record holds now, within that pin's view alone.
func (s *ChatStreamSessions) updateMemory(rec *chatSession, next func(memory.CLIPin) memory.CLIPin) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setMemoryLocked(rec, next)
}

// setMemoryLocked sets rec's pin to next(current) and saves the record when
// it changed, under mu. The pin itself (view, block) is never replaced here:
// that is pinMemory's and clearMemory's.
//
// A record the store no longer holds is left as it is (H4.1e fix3): makeRoom
// evicted it and the chat may have been opened again from the disk as a new
// record, whose file a write through the old one would overwrite with an old
// pin. The write is dropped; the next turn reads the disk's change as an
// update.
func (s *ChatStreamSessions) setMemoryLocked(rec *chatSession, next func(memory.CLIPin) memory.CLIPin) {
	key, ok := s.heldKeyLocked(rec)
	if !ok {
		return
	}
	current := memory.CLIPin{}
	if rec.Memory != nil {
		current = *rec.Memory
	}
	updated := next(current)
	if reflect.DeepEqual(updated, current) {
		return
	}
	if updated.View != current.View || updated.Block != current.Block {
		log.Printf("chat: %s: memory pin not replaced outside pinMemory", rec.ID)
		return
	}
	rec.Memory = &updated
	s.saveMemoryLocked(key, rec)
}

// saveMemoryLocked saves rec under key, the one it is held by
// (heldKeyLocked). A failed save is logged: the state in memory still holds
// for this process, and a lost one costs at most an update sent again or one
// repin; the block itself is saved before it is sent (pinMemory).
func (s *ChatStreamSessions) saveMemoryLocked(key string, rec *chatSession) {
	if err := s.save(key, rec.chatMetadata); err != nil {
		log.Printf("chat: %s: memory pin not saved: %v", rec.ID, err)
	}
}

// heldKeyLocked is the key rec is held by in the store (an alias once bound,
// its own id before), and false when the store no longer holds this very
// record: evicted (makeRoom), or replaced by a record read again from the
// disk. A memory pin is written only through a held record (H4.1e fix3).
// Under mu.
func (s *ChatStreamSessions) heldKeyLocked(rec *chatSession) (string, bool) {
	for key, held := range s.records {
		if held == rec {
			return key, true
		}
	}
	return "", false
}

func (s *ChatStreamSessions) makeRoom(key string) error {
	if s.records[key] != nil || len(s.records) < maxChatSessions {
		return nil
	}
	oldestKey := ""
	var oldest time.Time
	for k, r := range s.records {
		if !r.active && (oldestKey == "" || r.touched.Before(oldest)) {
			oldestKey, oldest = k, r.touched
		}
	}
	if oldestKey == "" {
		return fmt.Errorf("chat: too many active conversations")
	}
	delete(s.records, oldestKey)
	return nil
}

// bind persists the provider alias before session/done is observable by the client.
//
// A record marked for a rebind (markRebind, H3.2d) takes a new provider
// session, and its account, in place of the marked one, under mu. On disk the
// chat's canonical record (the file under its own id, written when the chat
// was opened) is the one truth of which session it is bound to: it is written
// first, with the new session and account, and that one atomic write is the
// commit. A failure there leaves everything on the old session and ends the
// turn with the error. After it the move goes forward whatever happens: the
// new alias is written and the old one removed, both best effort (a failure is
// logged, not the turn's), and the record in memory takes the new session.
// An old alias left behind is stale (staleAliasLocked) and finds nothing; a
// new alias never written is written again when the store is next opened
// (recoverRebinds) and on the chat's next save. Wherever it stops, one
// binding holds.
func (s *ChatStreamSessions) bind(rec *chatSession, provider, account string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if provider == "" {
		return fmt.Errorf("chat: Claude returned no provider session ID")
	}
	replaced := ""
	if rec.ProviderID != "" && rec.ProviderID != provider {
		if rec.rebind == "" || rec.rebind != rec.ProviderID {
			return errChatConflict
		}
		replaced = rec.ProviderID
	}
	key := chatAlias(provider, rec.Brand)
	if other := s.records[key]; other != nil && other != rec {
		return errChatConflict
	}
	// An existing disk alias must never be silently reassigned to a new chat.
	path := filepath.Join(s.dir, key+".json")
	if data, err := os.ReadFile(path); err == nil {
		var previous chatMetadata
		if err = json.Unmarshal(data, &previous); err != nil {
			return err
		}
		if previous.ID != rec.ID {
			// A stale alias names nothing (an unknown id): it may be taken.
			stale, err := s.staleAliasLocked(key, previous)
			if err != nil {
				return err
			}
			if !stale {
				return errChatConflict
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	meta := rec.chatMetadata
	meta.ProviderID, meta.AccountID = provider, account
	if replaced == "" {
		if err := s.save(key, meta); err != nil {
			return err
		}
	} else {
		// The commit: the canonical record names the new session.
		if err := s.rebindStep("canonical", func() error { return s.save(rec.ID, meta) }); err != nil {
			return err
		}
		if err := s.rebindStep("alias", func() error { return s.save(key, meta) }); err != nil {
			log.Printf("chat: rebind %s: new alias not written (written again on the next open): %v", rec.ID, err)
		}
		oldKey := chatAlias(replaced, rec.Brand)
		if err := s.rebindStep("remove", func() error { return s.removeAlias(oldKey) }); err != nil {
			log.Printf("chat: rebind %s: old alias not removed (stale, finds nothing): %v", rec.ID, err)
		}
		delete(s.records, oldKey)
	}
	rec.chatMetadata = meta
	rec.rebind = ""
	delete(s.records, rec.ID)
	s.records[key] = rec
	return nil
}

// rebindStep runs one step of a rebind (bind) through the test seams. Under mu.
func (s *ChatStreamSessions) rebindStep(step string, run func() error) error {
	if s.failRebindStep != nil {
		if err := s.failRebindStep(step); err != nil {
			return err
		}
	}
	err := run()
	if err == nil && s.afterRebindStep != nil {
		s.afterRebindStep(step)
	}
	return err
}

// removeAlias removes the record file of the alias a rebind replaced. Under mu.
func (s *ChatStreamSessions) removeAlias(key string) error {
	if err := os.Remove(filepath.Join(s.dir, key+".json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// readCanonicalLocked reads the canonical record of the chat id names: the
// file under its own id (bind). Missing, or not a chat's id, is not found.
// Under mu.
func (s *ChatStreamSessions) readCanonicalLocked(id string) (chatMetadata, bool, error) {
	if !room.IsChatBridgeSessionID(id) || filepath.Base(id) != id || strings.HasPrefix(id, ".") {
		return chatMetadata{}, false, nil
	}
	data, err := os.ReadFile(filepath.Join(s.dir, id+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return chatMetadata{}, false, nil
	}
	if err != nil {
		return chatMetadata{}, false, err
	}
	var meta chatMetadata
	if err := json.Unmarshal(data, &meta); err != nil {
		return chatMetadata{}, false, err
	}
	if meta.ID != id {
		return chatMetadata{}, false, nil
	}
	return meta, true, nil
}

// hasChat reports whether id is the session of a main chat this gateway opened
// (H7.3e-1a fix 1): one it holds in memory, or one with a record on disk - its
// canonical record, or an alias naming it, the only one a native chat has. These
// are written by the gateway alone, the id its own, before a turn of the chat
// can open a room. The aliases are looked through only when neither of the
// others knows the id; one that cannot be read is an error only if none does.
func (s *ChatStreamSessions) hasChat(id string) (bool, error) {
	if s == nil || !room.IsChatBridgeSessionID(id) {
		return false, nil
	}
	s.mu.Lock()
	for _, rec := range s.records {
		if rec.ID == id {
			s.mu.Unlock()
			return true, nil
		}
	}
	_, found, unread := s.readCanonicalLocked(id)
	s.mu.Unlock()
	if found {
		return true, nil
	}
	// Not under mu: a record is replaced whole (save).
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, entry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			unread = errors.Join(unread, err)
			continue
		}
		var meta chatMetadata
		// A file that is no record names no chat.
		if json.Unmarshal(data, &meta) == nil && meta.ID == id {
			return true, nil
		}
	}
	return false, unread
}

// staleAliasLocked: meta, read from the alias file key, is left behind by a
// rebind (bind, H3.2d): its chat's canonical record names another session.
// Such an alias names no session of its own: nothing is made of its record.
// Its file is kept, as the one pointer from the old id to its chat: a request
// with that id is redirected to the session the chat is bound to now
// (acquire, redirectStaleLocked), every time it comes (H3.2d fix 3). A
// canonical record that names no session (every chat a rebind never moved,
// and every record an earlier version wrote) or is missing leaves the alias as
// it is. Under mu.
func (s *ChatStreamSessions) staleAliasLocked(key string, meta chatMetadata) (bool, error) {
	if meta.ID == key {
		return false, nil
	}
	canonical, ok, err := s.readCanonicalLocked(meta.ID)
	if err != nil || !ok || canonical.ProviderID == "" || canonical.ProviderID == meta.ProviderID {
		return false, err
	}
	return true, nil
}

// redirectStaleLocked finds, for a stale alias of chat id (staleAliasLocked),
// the record that chat is bound to now: the alias of the session its
// canonical record names, in memory or on disk, or the canonical record itself
// when that alias was never written (a rebind recoverRebinds has not finished
// yet). acquire then checks it like any other. Anything that does not agree
// with the canonical record (an alias of another chat, another session or
// brand, or a canonical record gone since staleAliasLocked read it) is
// refused (errChatConflict): no record is opened for the stale id. (An alias
// whose canonical record is missing is not stale and is not redirected.)
// Under mu.
func (s *ChatStreamSessions) redirectStaleLocked(id, brand string) (string, *chatSession, error) {
	canonical, ok, err := s.readCanonicalLocked(id)
	if err != nil {
		return "", nil, err
	}
	if !ok || canonical.ProviderID == "" {
		// staleAliasLocked saw it a moment ago under mu: only a file removed
		// from outside gets here. Nothing is known of the chat now.
		return "", nil, errChatConflict
	}
	if !validChatMetadata(canonical, brand, canonical.ProviderID) {
		return "", nil, errChatConflict
	}
	key := chatAlias(canonical.ProviderID, brand)
	if rec := s.records[key]; rec != nil {
		if rec.ID != id || rec.ProviderID != canonical.ProviderID {
			return "", nil, errChatConflict
		}
		return key, rec, nil
	}
	rec := &chatSession{chatMetadata: canonical}
	data, err := os.ReadFile(filepath.Join(s.dir, key+".json"))
	if err == nil {
		var meta chatMetadata
		if err = json.Unmarshal(data, &meta); err != nil {
			return "", nil, err
		}
		if meta.Brand == "" && brand == "claude" {
			meta.Brand = brand
		}
		if meta.ID != id || !validChatMetadata(meta, brand, canonical.ProviderID) {
			return "", nil, errChatConflict
		}
		// The alias is the one later turns saved to; the canonical record
		// only holds what the rebind wrote.
		rec.chatMetadata = meta
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", nil, err
	}
	return key, rec, nil
}

// recoverRebinds finishes, when the store is opened, a rebind that committed
// (its canonical record names the new session, bind) but stopped before the
// new alias was written: the alias is written from the canonical record. Best
// effort; a failure is logged and the chat is left as it is.
func (s *ChatStreamSessions) recoverRebinds() {
	paths, err := filepath.Glob(filepath.Join(s.dir, "*.json"))
	if err != nil {
		log.Printf("chat: rebind recovery: %v", err)
		return
	}
	for _, path := range paths {
		id := strings.TrimSuffix(filepath.Base(path), ".json")
		canonical, ok, err := s.readCanonicalLocked(id)
		if err != nil {
			log.Printf("chat: rebind recovery of %s: %v", id, err)
			continue
		}
		if !ok || canonical.ProviderID == "" || !validChatBrand(canonical.Brand) {
			continue
		}
		key := chatAlias(canonical.ProviderID, canonical.Brand)
		if _, err := os.Stat(filepath.Join(s.dir, key+".json")); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				log.Printf("chat: rebind recovery of %s: %v", id, err)
				continue
			}
			s.recoverMove(key, canonical)
			continue
		}
		if err := s.save(key, canonical); err != nil {
			log.Printf("chat: rebind recovery of %s: %v", id, err)
		}
	}
}

// recoverMove finishes a chat account move (commitMove) that committed its
// canonical record but stopped before the alias: an alias of the same session
// that names another account is written again with the canonical record's
// account, keeping everything else the alias holds. Best effort.
func (s *ChatStreamSessions) recoverMove(key string, canonical chatMetadata) {
	meta, ok, err := s.readAliasLocked(key)
	if err != nil || !ok || meta.ID != canonical.ID || meta.ProviderID != canonical.ProviderID || canonical.AccountID == "" {
		return
	}
	// readAliasLocked already answers with the canonical account; the file may not.
	data, err := os.ReadFile(filepath.Join(s.dir, key+".json"))
	if err != nil {
		return
	}
	var onDisk chatMetadata
	if json.Unmarshal(data, &onDisk) != nil || onDisk.AccountID == canonical.AccountID {
		return
	}
	// An alias from before the brand was written is a Claude chat's (as in
	// loadRecordLocked); readAliasLocked leaves such a one as it is.
	if meta.Brand == "" {
		meta.Brand = canonical.Brand
	}
	meta.AccountID = canonical.AccountID
	if err := s.save(key, meta); err != nil {
		log.Printf("chat: account move recovery of %s: %v", canonical.ID, err)
	}
}

// markRebind sets, for the candidate a new chat's running turn is about to
// run, whether it may replace the session the record is bound to (H3.2d):
// only when the attempt before it hit a usage limit (limitedAccount, empty
// otherwise) and that session is a limited attempt's: bound to limitedAccount,
// or chain, every attempt of the call so far a limit (the record, new this
// turn, was then bound by one of them). The retry's session takes its place
// once it is named (bind). Anything else clears the mark an earlier candidate
// got: a record bound to nothing, or to another account after a failure that
// was not a limit, is left as it is.
func (s *ChatStreamSessions) markRebind(rec *chatSession, limitedAccount string, chain bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec.rebind = ""
	if limitedAccount != "" && rec.active && rec.ProviderID != "" && (rec.AccountID == limitedAccount || chain) {
		rec.rebind = rec.ProviderID
	}
}

// accountAllowed: a turn of rec may run on account. A record bound to another
// account takes it only while marked for a rebind of the session it is bound
// to (markRebind).
func (s *ChatStreamSessions) accountAllowed(rec *chatSession, account string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return rec.AccountID == "" || rec.AccountID == account || (rec.rebind != "" && rec.rebind == rec.ProviderID)
}

func (s *ChatStreamSessions) save(key string, meta chatMetadata) error {
	if s.failSave != nil {
		if err := s.failSave(meta); err != nil {
			return err
		}
	}
	data, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir, ".metadata-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(s.dir, key+".json"))
}

// snapshot is a copy of rec's record as it is now (bind and setNativeRecord
// change it under mu).
func (s *ChatStreamSessions) snapshot(rec *chatSession) chatMetadata {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta := rec.chatMetadata
	meta.ReadAttachments = append([]nativeReadAttachment(nil), rec.ReadAttachments...)
	return meta
}

// resumeTarget finds, without acquiring it, the chat record a provider
// session id of brand names now (an alias in memory or on disk; a stale alias
// finds nothing), and whether a turn holds it. The automatic resume checks it
// before it sends anything (chat_resume.go); acquire checks it all again.
func (s *ChatStreamSessions) resumeTarget(brand, providerID string) (meta chatMetadata, active, found bool, err error) {
	if s == nil || providerID == "" || brand == "" {
		return chatMetadata{}, false, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := chatAlias(providerID, brand)
	if rec := s.records[key]; rec != nil {
		return rec.chatMetadata, rec.active, true, nil
	}
	meta, found, err = s.readAliasLocked(key)
	if err != nil || !found {
		return chatMetadata{}, false, false, err
	}
	if meta.Brand == "" && brand == "claude" {
		meta.Brand = brand
	}
	if !validLookupMetadata(meta, brand, providerID) {
		return chatMetadata{}, false, false, nil
	}
	return meta, false, true, nil
}

func (s *ChatStreamSessions) release(rec *chatSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec.active = false
	rec.rebind = ""
	rec.touched = time.Now()
}

// forgetGrant removes signature from every chat session's carried grants and
// keeps a turn that is still running from handing it back when it ends.
func (s *ChatStreamSessions) forgetGrant(signature string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revoked == nil {
		s.revoked = make(map[string]struct{})
	}
	s.revoked[signature] = struct{}{}
	for _, rec := range s.records {
		delete(rec.grants, signature)
	}
}

func (s *ChatStreamSessions) grants(rec *chatSession, added []string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, g := range added {
		if _, revoked := s.revoked[g]; revoked {
			continue
		}
		rec.grants[g] = true
	}
	out := make([]string, 0, len(rec.grants))
	for g := range rec.grants {
		out = append(out, g)
	}
	return out
}
