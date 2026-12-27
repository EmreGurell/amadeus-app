package httpapi

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxAttachmentBytes                  int64 = 20 << 20
	maxGeneratedImagePixels             int64 = 64_000_000
	generatedImageFileWait                    = 5 * time.Second
	generatedImageStabilityInterval           = 200 * time.Millisecond
	maxPendingAttachmentBytes           int64 = 500 << 20
	maxAttachmentNameBytes                    = 240
	maxChatAttachments                        = 10
	maxPendingAttachmentFiles                 = 200
	maxConcurrentAttachmentUploads            = 8
	attachmentSniffBytes                      = 512
	textAttachmentValidationBufferBytes       = 32 << 10
	attachmentRetention                       = 24 * time.Hour
	attachmentCleanupPeriod                   = time.Hour
	maxOllamaTextBytes                        = 1 << 20
	// One paired device cannot fill the shared pending quota on its own.
	// attachmentOwnerServer marks a file the server made (a generated image). No
	// device id can equal it (deviceIDPattern has no "~"), so only reads see it.
	attachmentOwnerServer          = "~server"
	maxDeviceAttachmentFiles       = 20
	maxDeviceAttachmentBytes int64 = 200 << 20
)

var (
	errAttachmentNotFound    = errors.New("attachment not found")
	errAttachmentBound       = errors.New("attachment is already attached to a message")
	errAttachmentNotBound    = errors.New("attachment is not attached to a message")
	errAttachmentQuota       = errors.New("pending attachment storage quota exceeded")
	errAttachmentUploadLimit = errors.New("too many concurrent attachment uploads")
)

type attachmentKind string

const (
	attachmentImage attachmentKind = "image"
	attachmentPDF   attachmentKind = "pdf"
	attachmentText  attachmentKind = "text"
)

type Attachment struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Kind      attachmentKind `json:"kind"`
	MIME      string         `json:"mime"`
	Size      int64          `json:"size"`
	Width     int            `json:"width,omitempty"`
	Height    int            `json:"height,omitempty"`
	Path      string         `json:"-"`
	CreatedAt time.Time      `json:"-"`
	Attached  bool           `json:"-"`
	// Owner is the paired device that uploaded the file; empty for the owner's
	// own uploads and server-made files. Only that device may attach it.
	Owner string `json:"-"`
	// Sent is set on a file the model handed to the person, and only there.
	Sent *sentFileMetadata `json:"-"`
}

// sentFileMetadata marks a file SendFileToUser put in the store (H7.3c-1 fix
// 1): the chat it was sent in - the id the dashboard keeps it under, when the
// turn had one, and the gateway's session - and when it was last opened, by
// which the store lets it go (attachments_sent.go).
type sentFileMetadata struct {
	ConversationID string    `json:"conversation_id,omitempty"`
	SessionID      string    `json:"session_id,omitempty"`
	LastAccess     time.Time `json:"last_access"`
	// Artifact is set on a version of an artifact (attachments_artifact.go).
	Artifact *artifactMetadata `json:"artifact,omitempty"`
}

type attachmentMetadata struct {
	Name      string         `json:"name"`
	Kind      attachmentKind `json:"kind"`
	MIME      string         `json:"mime"`
	Size      int64          `json:"size"`
	Width     int            `json:"width,omitempty"`
	Height    int            `json:"height,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	Attached  bool           `json:"attached"`
	Owner     string         `json:"owner,omitempty"`

	Sent *sentFileMetadata `json:"sent,omitempty"`
}

type AttachmentStore struct {
	root          string
	mu            sync.Mutex
	activeUploads int
	reservedBytes int64
	reservations  map[string]int64
	// reservationOwners names the device behind each reservation that has one,
	// so a device's quota counts its uploads still being read.
	reservationOwners map[string]string
	// views is the read views root (attachment_read_views.go, H3.6e), "" when
	// there is none. Set once by useReadViews; under mu.
	views string
	// sent are the sent files by id (attachments_sent.go, scanSentLocked) and
	// artifacts the artifacts' records (attachments_artifact.go), as they are
	// on disk; under mu.
	sent      map[string]sentFile
	artifacts map[string]artifactRecord
	// now, sentMax and sentMaxFiles, set by tests, are the sent files' clock
	// (time.Now) and their bounds (sentFilesMaxBytes, sentFilesMaxCount).
	now          func() time.Time
	sentMax      int64
	sentMaxFiles int
}

func NewAttachmentStore(root string) (*AttachmentStore, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("attachment storage directory is required")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("attachment storage path: %w", err)
	}
	if err := os.MkdirAll(absRoot, 0700); err != nil {
		return nil, fmt.Errorf("create attachment storage: %w", err)
	}
	if err := os.Chmod(absRoot, 0700); err != nil {
		return nil, fmt.Errorf("secure attachment storage: %w", err)
	}
	store := &AttachmentStore{root: absRoot, reservations: make(map[string]int64)}
	if err := store.loadArtifacts(); err != nil {
		return nil, fmt.Errorf("read artifact records: %w", err)
	}
	if err := store.CleanupExpired(time.Now()); err != nil {
		return nil, fmt.Errorf("clean old attachments: %w", err)
	}
	return store, nil
}

// Dir is the store's directory (absolute): the gateway protects it from the
// file tools (engine.Deps.AttachmentsRoot).
func (s *AttachmentStore) Dir() string { return s.root }

func (s *AttachmentStore) Upload(name, declaredMIME string, body io.Reader) (Attachment, error) {
	return s.upload(name, declaredMIME, body, -1, "")
}

func (s *AttachmentStore) upload(name, declaredMIME string, body io.Reader, declaredSize int64, owner string) (Attachment, error) {
	if body == nil {
		return Attachment{}, errors.New("attachment body is required")
	}
	if !s.acquireUploadSlot() {
		return Attachment{}, errAttachmentUploadLimit
	}
	defer s.releaseUploadSlot()

	id, err := newAttachmentID()
	if err != nil {
		return Attachment{}, fmt.Errorf("generate attachment id: %w", err)
	}
	attachmentDir, err := s.reserveUpload(id, declaredSize, owner)
	if err != nil {
		return Attachment{}, err
	}

	attachment, uploadErr := writeAttachmentUpload(attachmentDir, id, name, declaredMIME, body, false, image.Config{}, owner, nil)
	if uploadErr == nil {
		uploadErr = s.adjustUploadReservation(id, attachment.Size)
	}
	if uploadErr == nil {
		uploadErr = s.completeUploadReservation(id)
	}
	if uploadErr != nil {
		cleanupErr := s.cleanupUploadReservation(id, attachmentDir)
		if cleanupErr != nil {
			uploadErr = errors.Join(uploadErr, fmt.Errorf("remove incomplete attachment: %w", cleanupErr))
		}
		return Attachment{}, uploadErr
	}
	return attachment, nil
}

func (s *AttachmentStore) acquireUploadSlot() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeUploads >= maxConcurrentAttachmentUploads {
		return false
	}
	s.activeUploads++
	return true
}

func (s *AttachmentStore) releaseUploadSlot() {
	s.mu.Lock()
	s.activeUploads--
	s.mu.Unlock()
}

func (s *AttachmentStore) reserveUpload(id string, declaredSize int64, owner string) (string, error) {
	if declaredSize > maxAttachmentBytes {
		return "", &http.MaxBytesError{Limit: maxAttachmentBytes}
	}
	reservedSize := declaredSize
	if reservedSize < 0 {
		reservedSize = maxAttachmentBytes
	}
	attachmentDir := filepath.Join(s.root, id)
	s.mu.Lock()
	defer s.mu.Unlock()
	pendingBytes, pendingFiles, err := s.pendingUsageLocked()
	if err != nil {
		return "", fmt.Errorf("calculate pending attachment usage: %w", err)
	}
	reservedFiles := len(s.reservations)
	if pendingFiles+reservedFiles >= maxPendingAttachmentFiles || pendingBytes > maxPendingAttachmentBytes ||
		s.reservedBytes > maxPendingAttachmentBytes-pendingBytes || reservedSize > maxPendingAttachmentBytes-pendingBytes-s.reservedBytes {
		return "", errAttachmentQuota
	}
	if owner != "" {
		ownerBytes, ownerFiles, err := s.pendingOwnerUsageLocked(owner, "")
		if err != nil {
			return "", fmt.Errorf("calculate pending attachment usage: %w", err)
		}
		if ownerFiles >= maxDeviceAttachmentFiles || reservedSize > maxDeviceAttachmentBytes-ownerBytes {
			return "", errAttachmentQuota
		}
	}
	if err := os.Mkdir(attachmentDir, 0700); err != nil {
		return "", fmt.Errorf("create attachment directory: %w", err)
	}
	if s.reservations == nil {
		s.reservations = make(map[string]int64)
	}
	s.reservations[id] = reservedSize
	s.reservedBytes += reservedSize
	if owner != "" {
		if s.reservationOwners == nil {
			s.reservationOwners = make(map[string]string)
		}
		s.reservationOwners[id] = owner
	}
	return attachmentDir, nil
}

func (s *AttachmentStore) adjustUploadReservation(id string, actualSize int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	reservedSize, ok := s.reservations[id]
	if !ok {
		return errors.New("attachment upload reservation is missing")
	}
	if actualSize > maxAttachmentBytes {
		return &http.MaxBytesError{Limit: maxAttachmentBytes}
	}
	pendingBytes, pendingFiles, err := s.pendingUsageLocked()
	if err != nil {
		return fmt.Errorf("calculate pending attachment usage: %w", err)
	}
	otherReservedBytes := s.reservedBytes - reservedSize
	otherReservedFiles := len(s.reservations) - 1
	if pendingFiles+otherReservedFiles+1 > maxPendingAttachmentFiles || pendingBytes > maxPendingAttachmentBytes ||
		otherReservedBytes > maxPendingAttachmentBytes-pendingBytes || actualSize > maxPendingAttachmentBytes-pendingBytes-otherReservedBytes {
		return errAttachmentQuota
	}
	if owner := s.reservationOwners[id]; owner != "" {
		ownerBytes, ownerFiles, err := s.pendingOwnerUsageLocked(owner, id)
		if err != nil {
			return fmt.Errorf("calculate pending attachment usage: %w", err)
		}
		if ownerFiles+1 > maxDeviceAttachmentFiles || actualSize > maxDeviceAttachmentBytes-ownerBytes {
			return errAttachmentQuota
		}
	}
	s.reservations[id] = actualSize
	s.reservedBytes = otherReservedBytes + actualSize
	return nil
}

func (s *AttachmentStore) completeUploadReservation(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	reservedSize, ok := s.reservations[id]
	if !ok {
		return errors.New("attachment upload reservation is missing")
	}
	delete(s.reservations, id)
	delete(s.reservationOwners, id)
	s.reservedBytes -= reservedSize
	return nil
}

func (s *AttachmentStore) cleanupUploadReservation(id, attachmentDir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	removeErr := os.RemoveAll(attachmentDir)
	if reservedSize, ok := s.reservations[id]; ok {
		delete(s.reservations, id)
		delete(s.reservationOwners, id)
		s.reservedBytes -= reservedSize
	}
	return removeErr
}

func writeAttachmentUpload(dir, id, name, declaredMIME string, body io.Reader, attached bool, dimensions image.Config, owner string, sent *sentFileMetadata) (Attachment, error) {
	safeName := safeAttachmentName(name)
	temp, err := os.CreateTemp(dir, ".tmp-upload-*")
	if err != nil {
		return Attachment{}, fmt.Errorf("create temporary attachment: %w", err)
	}
	tempPath := temp.Name()
	defer func() {
		_ = temp.Close()
		_ = os.Remove(tempPath)
	}()
	if err := temp.Chmod(0600); err != nil {
		return Attachment{}, fmt.Errorf("secure temporary attachment: %w", err)
	}
	size, err := io.Copy(temp, io.LimitReader(body, maxAttachmentBytes+1))
	if err != nil {
		return Attachment{}, fmt.Errorf("read attachment: %w", err)
	}
	if size > maxAttachmentBytes {
		return Attachment{}, &http.MaxBytesError{Limit: maxAttachmentBytes}
	}
	info, err := temp.Stat()
	if err != nil {
		return Attachment{}, fmt.Errorf("stat temporary attachment: %w", err)
	}
	size = info.Size()
	classify := classifyAttachmentFile
	if sent != nil {
		classify = classifyHandedFile
	}
	kind, detectedMIME, err := classify(safeName, declaredMIME, temp)
	if err != nil {
		return Attachment{}, attachmentInputError{message: err.Error()}
	}
	if err := temp.Sync(); err != nil {
		return Attachment{}, fmt.Errorf("sync temporary attachment: %w", err)
	}
	if err := temp.Close(); err != nil {
		return Attachment{}, fmt.Errorf("close temporary attachment: %w", err)
	}
	createdAt := time.Now().UTC()
	finalPath := filepath.Join(dir, safeName)
	if err := os.Rename(tempPath, finalPath); err != nil {
		return Attachment{}, fmt.Errorf("store attachment: %w", err)
	}
	if err := writeStoredAttachmentMetadata(dir, safeName, kind, detectedMIME, size, createdAt, attached, dimensions, owner, sent); err != nil {
		return Attachment{}, err
	}
	return Attachment{
		ID: id, Name: safeName, Kind: kind, MIME: detectedMIME, Size: size,
		Width: dimensions.Width, Height: dimensions.Height, Path: finalPath,
		CreatedAt: createdAt, Attached: attached, Owner: owner, Sent: sent,
	}, nil
}

// ImportGeneratedImage copies a Codex-generated PNG into the attachment
// store as an already-attached chat artifact. Holding the store lock until
// its metadata exists keeps the transient copy out of pending-attachment
// quota calculations.
func (s *AttachmentStore) ImportGeneratedImage(sourcePath string) (Attachment, error) {
	data, dimensions, err := openGeneratedPNG(sourcePath)
	if err != nil {
		return Attachment{}, err
	}
	if !s.acquireUploadSlot() {
		return Attachment{}, errAttachmentUploadLimit
	}
	defer s.releaseUploadSlot()
	return s.storeAttached(func(id string) string { return "generated-" + id[:8] + ".png" }, "image/png", bytes.NewReader(data), dimensions, nil)
}

func openGeneratedPNG(sourcePath string) ([]byte, image.Config, error) {
	deadline := time.Now().Add(generatedImageFileWait)
	var previousSize int64
	var havePreviousSize bool
	var lastErr error
	for {
		if !time.Now().Before(deadline) {
			if lastErr != nil {
				return nil, image.Config{}, lastErr
			}
			return nil, image.Config{}, attachmentInputError{message: "generated image did not become ready in time"}
		}
		info, err := os.Stat(sourcePath)
		if err != nil {
			lastErr = fmt.Errorf("stat generated image: %w", err)
			havePreviousSize = false
		} else if !info.Mode().IsRegular() {
			return nil, image.Config{}, errors.New("generated image is not a regular file")
		} else if info.Size() > maxAttachmentBytes {
			return nil, image.Config{}, &http.MaxBytesError{Limit: maxAttachmentBytes}
		} else {
			if havePreviousSize && info.Size() == previousSize {
				data, readErr := readGeneratedPNGBytes(sourcePath, info.Size())
				if readErr != nil {
					lastErr = readErr
				} else if dimensions, decodeErr := validateGeneratedPNG(data); decodeErr != nil {
					lastErr = decodeErr
				} else if time.Now().Before(deadline) {
					return data, dimensions, nil
				} else {
					lastErr = attachmentInputError{message: "generated image did not become ready in time"}
				}
			}
			previousSize = info.Size()
			havePreviousSize = true
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			if lastErr != nil {
				return nil, image.Config{}, lastErr
			}
			return nil, image.Config{}, attachmentInputError{message: "generated image did not become ready in time"}
		}
		wait := generatedImageStabilityInterval
		if remaining < wait {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		<-timer.C
	}
}

func readGeneratedPNGBytes(sourcePath string, expectedSize int64) ([]byte, error) {
	source, err := os.Open(sourcePath)
	if err != nil {
		return nil, fmt.Errorf("open generated image: %w", err)
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat generated image: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("generated image is not a regular file")
	}
	if info.Size() > maxAttachmentBytes {
		return nil, &http.MaxBytesError{Limit: maxAttachmentBytes}
	}
	if info.Size() != expectedSize {
		return nil, errors.New("generated image changed while being read")
	}
	data, err := io.ReadAll(io.LimitReader(source, maxAttachmentBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read generated image: %w", err)
	}
	if int64(len(data)) > maxAttachmentBytes {
		return nil, &http.MaxBytesError{Limit: maxAttachmentBytes}
	}
	latestInfo, err := source.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat generated image after read: %w", err)
	}
	if int64(len(data)) != expectedSize || latestInfo.Size() != expectedSize {
		return nil, errors.New("generated image changed while being read")
	}
	return data, nil
}

func validateGeneratedPNG(data []byte) (image.Config, error) {
	dimensions, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || format != "png" {
		return image.Config{}, attachmentInputError{message: "generated image is not a valid PNG"}
	}
	if dimensions.Width <= 0 || dimensions.Height <= 0 || int64(dimensions.Width) > maxGeneratedImagePixels/int64(dimensions.Height) {
		return image.Config{}, attachmentInputError{message: "generated image dimensions exceed the allowed limit"}
	}
	decoded, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return image.Config{}, attachmentInputError{message: "generated image is not a valid PNG"}
	}
	if bounds := decoded.Bounds(); bounds.Dx() != dimensions.Width || bounds.Dy() != dimensions.Height {
		return image.Config{}, attachmentInputError{message: "generated image is not a valid PNG"}
	}
	return dimensions, nil
}

// storeAttached stores source as a file of the server's, bound to a chat from
// the start, under the name nameOf gives its id. declaredMIME and dimensions
// are as in an upload (both may be empty). sent is set for a file the model
// hands to the person: the ones sent before make room for it.
func (s *AttachmentStore) storeAttached(nameOf func(id string) string, declaredMIME string, source io.Reader, dimensions image.Config, sent *sentFileMetadata) (Attachment, error) {
	id, err := newAttachmentID()
	if err != nil {
		return Attachment{}, fmt.Errorf("generate attachment id: %w", err)
	}
	attachmentDir := filepath.Join(s.root, id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if sent != nil && sent.Artifact != nil {
		if err := s.numberArtifactLocked(sent); err != nil {
			return Attachment{}, err
		}
	}
	if err := os.Mkdir(attachmentDir, 0700); err != nil {
		return Attachment{}, fmt.Errorf("create server attachment directory: %w", err)
	}
	ended := false
	defer func() {
		// A panic on the way (a body that cannot be read) leaves nothing
		// either.
		if !ended {
			_ = os.RemoveAll(attachmentDir)
		}
	}()
	attachment, err := writeAttachmentUpload(attachmentDir, id, nameOf(id), declaredMIME, source, true, dimensions, attachmentOwnerServer, sent)
	if err == nil && sent != nil {
		s.sent[id] = sentFile{id, attachment.Size, sent.LastAccess, sent}
		if sent.Artifact != nil {
			err = s.recordArtifactLocked(sent)
		}
		if err == nil {
			err = s.boundSentFilesLocked(id)
		}
	}
	ended = true
	if err != nil {
		delete(s.sent, id)
		if sent != nil && sent.Artifact != nil {
			err = errors.Join(err, s.takeBackArtifactLocked(sent.Artifact))
		}
		if cleanupErr := os.RemoveAll(attachmentDir); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("remove incomplete server attachment: %w", cleanupErr))
		}
		return Attachment{}, err
	}
	return attachment, nil
}

// pendingUsageLocked totals only unbound attachment payloads. Sent files are
// part of chat history and retain their separate lifecycle.
func (s *AttachmentStore) pendingUsageLocked() (int64, int, error) {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return 0, 0, err
	}
	var totalBytes int64
	var totalFiles int
	for _, entry := range entries {
		if !entry.IsDir() || !validAttachmentID(entry.Name()) {
			continue
		}
		if _, uploading := s.reservations[entry.Name()]; uploading {
			continue
		}
		dir := filepath.Join(s.root, entry.Name())
		meta, err := readAttachmentMetadata(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, 0, fmt.Errorf("read metadata for %s: %w", entry.Name(), err)
		}
		if err == nil && meta.Attached {
			continue
		}
		size, err := attachmentPayloadSize(dir)
		if err != nil {
			return 0, 0, fmt.Errorf("read payload size for %s: %w", entry.Name(), err)
		}
		totalBytes += size
		totalFiles++
	}
	return totalBytes, totalFiles, nil
}

// pendingOwnerUsageLocked totals one device's unbound uploads: the stored ones
// and the ones still being read (at their reserved size), leaving out
// excludeID, the reservation being checked.
func (s *AttachmentStore) pendingOwnerUsageLocked(owner, excludeID string) (int64, int, error) {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return 0, 0, err
	}
	var totalBytes int64
	var totalFiles int
	for _, entry := range entries {
		if !entry.IsDir() || !validAttachmentID(entry.Name()) {
			continue
		}
		if _, uploading := s.reservations[entry.Name()]; uploading {
			continue
		}
		meta, err := readAttachmentMetadata(filepath.Join(s.root, entry.Name()))
		if err != nil || meta.Attached || meta.Owner != owner {
			continue
		}
		totalBytes += meta.Size
		totalFiles++
	}
	for id, reservedOwner := range s.reservationOwners {
		if reservedOwner == owner && id != excludeID {
			totalBytes += s.reservations[id]
			totalFiles++
		}
	}
	return totalBytes, totalFiles, nil
}

func attachmentPayloadSize(dir string) (int64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	var size int64
	for _, entry := range entries {
		if entry.Name() == ".metadata.json" || entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return 0, err
		}
		if info.Mode().IsRegular() {
			size += info.Size()
		}
	}
	return size, nil
}

func writeStoredAttachmentMetadata(dir, name string, kind attachmentKind, detectedMIME string, size int64, createdAt time.Time, attached bool, dimensions image.Config, owner string, sent *sentFileMetadata) error {
	meta := attachmentMetadata{
		Name: name, Kind: kind, MIME: detectedMIME, Size: size,
		Width: dimensions.Width, Height: dimensions.Height, CreatedAt: createdAt, Attached: attached, Owner: owner, Sent: sent,
	}
	encoded, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("encode attachment metadata: %w", err)
	}
	if err := writeAtomicFile(dir, filepath.Join(dir, ".metadata.json"), encoded, 0600); err != nil {
		return fmt.Errorf("store attachment metadata: %w", err)
	}
	return nil
}

func (s *AttachmentStore) Resolve(ids []string) ([]Attachment, error) {
	if len(ids) > maxChatAttachments {
		return nil, fmt.Errorf("en fazla %d dosya eklenebilir", maxChatAttachments)
	}
	seen := make(map[string]struct{}, len(ids))
	out := make([]Attachment, 0, len(ids))
	for _, id := range ids {
		if !validAttachmentID(id) {
			return nil, fmt.Errorf("bilinmeyen veya silinmiş ek: %q", id)
		}
		if _, exists := seen[id]; exists {
			return nil, fmt.Errorf("aynı ek birden fazla kez gönderilemez: %s", id)
		}
		seen[id] = struct{}{}
		attachment, err := s.load(id)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, errAttachmentNotFound) {
				return nil, fmt.Errorf("bilinmeyen veya silinmiş ek: %s", id)
			}
			return nil, err
		}
		out = append(out, attachment)
	}
	return out, nil
}

var legacyGeneratedName = regexp.MustCompile(`^generated-[A-Za-z0-9_-]{8}\.png$`)

// ReadableBy reports whether a paired device may read the file: one it
// uploaded, or an image the server generated. Images generated before files
// carried a server mark are told by their name and by having been sent.
func (a Attachment) ReadableBy(deviceID string) bool {
	switch {
	case a.Owner == deviceID:
		return true
	case a.Owner == attachmentOwnerServer:
		return true
	}
	return a.Owner == "" && a.Attached && a.Kind == attachmentImage && legacyGeneratedName.MatchString(a.Name)
}

// unknownDeviceAttachmentMessage is all a paired device is told about a file
// it may not attach.
const unknownDeviceAttachmentMessage = "bilinmeyen veya silinmiş ek"

// ResolveFor is Resolve for a paired device: it may attach only files it
// uploaded itself. A file that is missing, the owner's or another device's
// fails the same way, with an answer that does not name the id, and each id is
// checked on its own before the next is looked at, so neither the message nor
// the order says which of them exists.
func (s *AttachmentStore) ResolveFor(ids []string, deviceID string) ([]Attachment, error) {
	if len(ids) > maxChatAttachments {
		return nil, fmt.Errorf("en fazla %d dosya eklenebilir", maxChatAttachments)
	}
	unknown := errors.New(unknownDeviceAttachmentMessage)
	seen := make(map[string]struct{}, len(ids))
	out := make([]Attachment, 0, len(ids))
	for _, id := range ids {
		if !validAttachmentID(id) {
			return nil, unknown
		}
		attachment, err := s.load(id)
		if errors.Is(err, errAttachmentNotFound) || errors.Is(err, os.ErrNotExist) || (err == nil && attachment.Owner != deviceID) {
			return nil, unknown
		}
		if err != nil {
			return nil, err
		}
		if _, exists := seen[id]; exists {
			return nil, fmt.Errorf("aynı ek birden fazla kez gönderilemez: %s", id)
		}
		seen[id] = struct{}{}
		out = append(out, attachment)
	}
	return out, nil
}

func (s *AttachmentStore) Get(id string) (Attachment, error) {
	if !validAttachmentID(id) {
		return Attachment{}, errAttachmentNotFound
	}
	return s.load(id)
}

func (s *AttachmentStore) Delete(id string) error { return s.DeleteFor(id, "") }

// DeleteFor is Delete on behalf of a paired device when deviceID is set: it may
// remove only an unsent file it uploaded itself, and anyone else's file answers
// as not found. An empty deviceID is the owner, who may remove any unsent file.
func (s *AttachmentStore) DeleteFor(id, deviceID string) error {
	if !validAttachmentID(id) {
		return errAttachmentNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	attachment, err := s.load(id)
	if err != nil {
		return err
	}
	if deviceID != "" && attachment.Owner != deviceID {
		return errAttachmentNotFound
	}
	if attachment.Attached {
		return errAttachmentBound
	}
	if err := os.RemoveAll(filepath.Join(s.root, id)); err != nil {
		return fmt.Errorf("delete attachment: %w", err)
	}
	return s.removeReadViewLocked(id)
}

// Release is separate from Delete because only an orphaned sent file may bypass the bound check.
func (s *AttachmentStore) Release(ids []string) error {
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if !validAttachmentID(id) {
			return errAttachmentNotFound
		}
		seen[id] = struct{}{}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	directories := make([]string, 0, len(seen))
	for id := range seen {
		attachment, err := s.load(id)
		if errors.Is(err, errAttachmentNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if !attachment.Attached {
			return errAttachmentNotBound
		}
		directories = append(directories, filepath.Join(s.root, id))
	}
	for _, directory := range directories {
		if err := os.RemoveAll(directory); err != nil {
			return fmt.Errorf("release attachment: %w", err)
		}
		delete(s.sent, filepath.Base(directory))
		if err := s.removeReadViewLocked(filepath.Base(directory)); err != nil {
			return err
		}
	}
	return nil
}

func (s *AttachmentStore) MarkAttached(ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		attachment, err := s.load(id)
		if err != nil {
			return err
		}
		if attachment.Attached {
			continue
		}
		meta := attachmentMetadata{
			Name: attachment.Name, Kind: attachment.Kind, MIME: attachment.MIME,
			Size: attachment.Size, Width: attachment.Width, Height: attachment.Height,
			CreatedAt: attachment.CreatedAt, Attached: true, Owner: attachment.Owner,
		}
		encoded, err := json.Marshal(meta)
		if err != nil {
			return fmt.Errorf("encode attachment metadata: %w", err)
		}
		if err := writeAtomicFile(filepath.Dir(attachment.Path), filepath.Join(filepath.Dir(attachment.Path), ".metadata.json"), encoded, 0600); err != nil {
			return fmt.Errorf("mark attachment as sent: %w", err)
		}
	}
	return nil
}

func (s *AttachmentStore) CleanupExpired(now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return err
	}
	s.scanSentLocked(entries)
	if err := s.reconcileArtifactsLocked(); err != nil {
		return err
	}
	lastAccess := make(map[string]time.Time, len(s.sent))
	for _, f := range s.sentFilesLocked() {
		lastAccess[f.id] = f.at
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), sentSnapshotPrefix) {
			s.cleanupSnapshot(entry, now)
			continue
		}
		if !entry.IsDir() || !validAttachmentID(entry.Name()) {
			continue
		}
		if _, uploading := s.reservations[entry.Name()]; uploading {
			continue
		}
		dir := filepath.Join(s.root, entry.Name())
		meta, err := readAttachmentMetadata(dir)
		if errors.Is(err, os.ErrNotExist) {
			info, statErr := entry.Info()
			if statErr == nil && now.Sub(info.ModTime()) >= attachmentRetention {
				if removeErr := os.RemoveAll(dir); removeErr != nil {
					return fmt.Errorf("remove incomplete attachment %s: %w", entry.Name(), removeErr)
				}
			}
			continue
		}
		if err != nil {
			continue
		}
		expired := !meta.Attached && !meta.CreatedAt.IsZero() && now.Sub(meta.CreatedAt) >= attachmentRetention
		if meta.Sent != nil {
			at, ok := lastAccess[entry.Name()]
			expired = ok && now.Sub(at) >= sentFileRetention
		}
		if expired {
			if err := os.RemoveAll(dir); err != nil {
				return fmt.Errorf("remove expired attachment %s: %w", entry.Name(), err)
			}
			delete(s.sent, entry.Name())
		}
	}
	if err := s.expireArtifactsLocked(now); err != nil {
		return err
	}
	if err := s.boundSentFilesLocked(""); err != nil {
		return err
	}
	// After the attachments: a view whose attachment this pass removed goes
	// with it.
	return s.cleanupReadViewsLocked(now)
}

func (s *AttachmentStore) RunCleanup(ctxDone <-chan struct{}, report func(error)) {
	ticker := time.NewTicker(attachmentCleanupPeriod)
	defer ticker.Stop()
	for {
		select {
		case <-ctxDone:
			return
		case now := <-ticker.C:
			if err := s.CleanupExpired(now); err != nil && report != nil {
				report(err)
			}
		}
	}
}

func (s *AttachmentStore) load(id string) (Attachment, error) {
	dir := filepath.Join(s.root, id)
	meta, err := readAttachmentMetadata(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Attachment{}, errAttachmentNotFound
		}
		return Attachment{}, fmt.Errorf("read attachment metadata: %w", err)
	}
	if meta.Name == "" || filepath.Base(meta.Name) != meta.Name || strings.Contains(meta.Name, "..") {
		return Attachment{}, errAttachmentNotFound
	}
	path := filepath.Join(dir, meta.Name)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return Attachment{}, errAttachmentNotFound
	}
	return Attachment{ID: id, Name: meta.Name, Kind: meta.Kind, MIME: meta.MIME, Size: meta.Size,
		Width: meta.Width, Height: meta.Height, Path: path,
		CreatedAt: meta.CreatedAt, Attached: meta.Attached, Owner: meta.Owner, Sent: meta.Sent}, nil
}

func readAttachmentMetadata(dir string) (attachmentMetadata, error) {
	data, err := os.ReadFile(filepath.Join(dir, ".metadata.json"))
	if err != nil {
		return attachmentMetadata{}, err
	}
	var meta attachmentMetadata
	if err := json.Unmarshal(data, &meta); err != nil {
		return attachmentMetadata{}, err
	}
	return meta, nil
}

func writeAtomicFile(dir, target string, data []byte, mode os.FileMode) error {
	temp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()
	if err := temp.Chmod(mode); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(tempName, target)
}

func newAttachmentID() (string, error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func validAttachmentID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func safeAttachmentName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(name)
	var clean strings.Builder
	for _, r := range name {
		if unicode.IsControl(r) || r == '/' || r == '\\' {
			clean.WriteByte('_')
			continue
		}
		clean.WriteRune(r)
	}
	name = strings.ReplaceAll(strings.TrimSpace(clean.String()), "..", "_")
	if _, knownTextName := textAttachmentNames[strings.ToLower(name)]; knownTextName {
		name = strings.TrimRight(name, " ")
	} else {
		name = strings.Trim(name, ". ")
	}
	if name == "" || name == "." || name == ".." {
		return "attachment.txt"
	}
	if name == ".metadata.json" || strings.HasPrefix(name, ".tmp-") {
		name = "_" + name
	}
	return truncateAttachmentName(name)
}

func truncateAttachmentName(name string) string {
	if len(name) <= maxAttachmentNameBytes {
		return name
	}
	ext := filepath.Ext(name)
	if len(ext) >= maxAttachmentNameBytes {
		return truncateUTF8Bytes(name, maxAttachmentNameBytes)
	}
	stem := strings.TrimSuffix(name, ext)
	return truncateUTF8Bytes(stem, maxAttachmentNameBytes-len(ext)) + ext
}

func truncateUTF8Bytes(value string, maxBytes int) string {
	if len(value) <= maxBytes {
		return value
	}
	for maxBytes > 0 && !utf8.RuneStart(value[maxBytes]) {
		maxBytes--
	}
	return value[:maxBytes]
}

func classifyAttachmentFile(name, declaredMIME string, file *os.File) (attachmentKind, string, error) {
	ext := strings.ToLower(filepath.Ext(name))
	textExt := attachmentTextExtension(name)
	mediaType := ""
	if !isTextExtension(textExt) {
		var err error
		mediaType, err = parseAttachmentMIME(declaredMIME)
		if err != nil {
			return "", "", err
		}
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", "", fmt.Errorf("rewind attachment header: %w", err)
	}
	var sampleBuffer [attachmentSniffBytes]byte
	n, err := io.ReadFull(file, sampleBuffer[:])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", "", fmt.Errorf("read attachment header: %w", err)
	}
	sample := sampleBuffer[:n]
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", "", fmt.Errorf("rewind attachment: %w", err)
	}
	sniffed := sniffAttachmentMIME(sample)
	if kind, detected, matched, err := classifyImageAttachment(ext, mediaType, sniffed); matched || err != nil {
		return kind, detected, err
	}
	if kind, detected, matched, err := classifyPDFAttachment(ext, mediaType, sniffed); matched || err != nil {
		return kind, detected, err
	}
	if kind, detected, matched, err := classifyTextAttachmentFile(textExt, mediaType, sniffed, file); matched || err != nil {
		return kind, detected, err
	}
	return "", "", fmt.Errorf("desteklenmeyen dosya türü (%s); görsel, PDF veya UTF-8 metin/kod dosyası kullanın", extensionLabel(ext))
}

func parseAttachmentMIME(declared string) (string, error) {
	if strings.TrimSpace(declared) == "" {
		return "", nil
	}
	parsed, _, err := mime.ParseMediaType(declared)
	if err != nil {
		return "", fmt.Errorf("invalid Content-Type: %w", err)
	}
	return strings.ToLower(parsed), nil
}

func classifyImageAttachment(ext, mediaType, sniffed string) (attachmentKind, string, bool, error) {
	imageMIME, ok := imageExtensions[ext]
	if !ok {
		return "", "", false, nil
	}
	if sniffed != imageMIME {
		return "", "", true, fmt.Errorf("%s uzantısı dosya içeriğiyle eşleşmiyor", ext)
	}
	if mediaType != "" && mediaType != "application/octet-stream" && mediaType != imageMIME {
		return "", "", true, fmt.Errorf("Content-Type %s dosya içeriğiyle eşleşmiyor", mediaType)
	}
	return attachmentImage, imageMIME, true, nil
}

func classifyPDFAttachment(ext, mediaType, sniffed string) (attachmentKind, string, bool, error) {
	if ext != ".pdf" {
		return "", "", false, nil
	}
	if sniffed != "application/pdf" {
		return "", "", true, errors.New(".pdf uzantısı dosya içeriğiyle eşleşmiyor")
	}
	if mediaType != "" && mediaType != "application/octet-stream" && mediaType != "application/pdf" {
		return "", "", true, fmt.Errorf("Content-Type %s dosya içeriğiyle eşleşmiyor", mediaType)
	}
	return attachmentPDF, "application/pdf", true, nil
}

func classifyTextAttachmentFile(ext, mediaType, sniffed string, file *os.File) (attachmentKind, string, bool, error) {
	textExtension := isTextExtension(ext)
	if !textExtension && !isTextMIME(mediaType) {
		return "", "", false, nil
	}
	if sniffed == "application/zip" || sniffed == "application/x-gzip" || strings.HasPrefix(sniffed, "image/") || sniffed == "application/pdf" {
		return "", "", true, errors.New("dosya içeriği metin değil")
	}
	if !textExtension && mediaType != "" && mediaType != "application/octet-stream" && !isTextMIME(mediaType) {
		return "", "", true, fmt.Errorf("Content-Type %s metin ekiyle eşleşmiyor", mediaType)
	}
	if err := validateTextAttachmentFile(file); err != nil {
		return "", "", true, err
	}
	return attachmentText, "text/plain; charset=utf-8", true, nil
}

func validateTextAttachmentFile(file *os.File) error {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind text attachment: %w", err)
	}
	reader := bufio.NewReaderSize(file, textAttachmentValidationBufferBytes)
	for {
		r, size, err := reader.ReadRune()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read text attachment: %w", err)
		}
		if r == 0 || (r == utf8.RuneError && size == 1) {
			return errors.New("metin eki UTF-8 olmalı ve NUL baytı içermemeli")
		}
	}
}

var imageExtensions = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".webp": "image/webp", ".gif": "image/gif",
}

var textExtensions = map[string]struct{}{
	".md": {}, ".txt": {}, ".json": {}, ".yaml": {}, ".yml": {}, ".toml": {}, ".csv": {},
	".go": {}, ".ts": {}, ".tsx": {}, ".js": {}, ".jsx": {}, ".mjs": {}, ".cjs": {},
	".py": {}, ".rs": {}, ".swift": {}, ".dart": {}, ".java": {}, ".kt": {},
	".c": {}, ".h": {}, ".cc": {}, ".cpp": {}, ".hpp": {}, ".sh": {}, ".sql": {},
	".html": {}, ".htm": {}, ".css": {}, ".xml": {}, ".svg": {}, ".ini": {}, ".conf": {},
	".log": {}, ".env": {}, ".env.example": {}, ".env.local": {}, ".properties": {},
	".gradle": {}, ".makefile": {}, ".dockerfile": {},
}

var textAttachmentNames = map[string]string{
	".env":         ".env",
	".env.example": ".env.example",
	".env.local":   ".env.local",
	"dockerfile":   ".dockerfile",
	"makefile":     ".makefile",
}

func attachmentTextExtension(name string) string {
	base := strings.ToLower(filepath.Base(name))
	if ext, ok := textAttachmentNames[base]; ok {
		return ext
	}
	var longest string
	for ext := range textExtensions {
		if len(ext) > len(longest) && strings.HasSuffix(base, ext) {
			longest = ext
		}
	}
	if longest != "" {
		return longest
	}
	return strings.ToLower(filepath.Ext(base))
}

func isTextExtension(ext string) bool {
	_, ok := textExtensions[ext]
	return ok
}

func isTextMIME(value string) bool {
	return strings.HasPrefix(value, "text/") || value == "application/json" || value == "application/xml" ||
		value == "application/javascript" || value == "application/x-yaml" || value == "application/toml"
}

func sniffAttachmentMIME(data []byte) string {
	switch {
	case len(data) >= 8 && string(data[:8]) == "\x89PNG\r\n\x1a\n":
		return "image/png"
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		return "image/jpeg"
	case len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a"):
		return "image/gif"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp"
	case len(data) >= 5 && string(data[:5]) == "%PDF-":
		return "application/pdf"
	default:
		return http.DetectContentType(data)
	}
}

func extensionLabel(ext string) string {
	if ext == "" {
		return "uzantısız"
	}
	return ext
}
