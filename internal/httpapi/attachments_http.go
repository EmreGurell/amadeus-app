package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const maxAttachmentReleaseRequestBytes = 1 << 20

// attachmentContentSecurityPolicy goes on every attachment GET/HEAD: whatever
// the bytes are, a browser or webview that opens them from the gateway origin
// gets no script, no network and no framing.
const attachmentContentSecurityPolicy = "sandbox; default-src 'none'; img-src data:; style-src 'unsafe-inline'; form-action 'none'; base-uri 'none'"

var activeContentExtensions = map[string]struct{}{
	".html": {}, ".htm": {}, ".xhtml": {}, ".xht": {}, ".svg": {}, ".svgz": {},
	".xml": {}, ".xsl": {}, ".xslt": {}, ".rss": {}, ".atom": {},
}

// attachmentIsActiveContent reports whether a browser could run script from
// the file: markup types by stored MIME or by file name. Text uploads are
// stored as text/plain whatever their extension, so the name is checked too.
func attachmentIsActiveContent(name, mimeType string) bool {
	if _, ok := activeContentExtensions[strings.ToLower(filepath.Ext(name))]; ok {
		return true
	}
	mediaType, _, err := mime.ParseMediaType(mimeType)
	if err != nil {
		mediaType = strings.ToLower(strings.TrimSpace(strings.SplitN(mimeType, ";", 2)[0]))
	}
	switch mediaType {
	case "text/html", "text/xml", "application/xml", "application/xhtml+xml", "image/svg+xml":
		return true
	}
	return strings.HasSuffix(mediaType, "+xml")
}

type attachmentReleaseRequest struct {
	IDs []string `json:"ids"`
}

type attachmentInputError struct{ message string }

func (e attachmentInputError) Error() string { return e.message }

type attachmentUpstreamError struct{ err error }

func (e attachmentUpstreamError) Error() string { return e.err.Error() }
func (e attachmentUpstreamError) Unwrap() error { return e.err }

func (s *AttachmentStore) handleCollection(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	name, err := attachmentUploadName(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	contentType := req.Header.Get("Content-Type")
	if contentType == "" {
		writeError(w, http.StatusBadRequest, "Content-Type header is required")
		return
	}
	owner, err := deviceOwner(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// A device upload must say how big it is up front, so the quota is
	// reserved before a byte is read.
	if owner != "" && req.ContentLength < 0 {
		writeError(w, http.StatusLengthRequired, "Content-Length is required")
		return
	}
	req.Body = http.MaxBytesReader(w, req.Body, maxAttachmentBytes)
	attachment, err := s.upload(name, contentType, req.Body, req.ContentLength, owner)
	if err != nil {
		writeAttachmentUploadError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, attachment)
}

func (s *AttachmentStore) handleRelease(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	var body attachmentReleaseRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, req.Body, maxAttachmentReleaseRequestBytes))
	if err := decoder.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid attachment release request")
		return
	}
	if body.IDs == nil {
		writeError(w, http.StatusBadRequest, "attachment release ids are required")
		return
	}
	if err := s.Release(body.IDs); err != nil {
		switch {
		case errors.Is(err, errAttachmentNotFound):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, errAttachmentNotBound):
			writeError(w, http.StatusConflict, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deviceIDHeader names the paired device a request came from. The server's
// proxy sets it after authenticating the device and never forwards a client's
// own, so the gateway takes it as the caller's identity. Empty: the owner.
const deviceIDHeader = "X-Amadeus-Device-Id"

var deviceIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func deviceOwner(req *http.Request) (string, error) {
	values := req.Header.Values(deviceIDHeader)
	if len(values) == 0 {
		return "", nil
	}
	if len(values) > 1 || !deviceIDPattern.MatchString(values[0]) {
		return "", errors.New("invalid device id")
	}
	return values[0], nil
}

func writeAttachmentUploadError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	var inputErr attachmentInputError
	switch {
	case errors.Is(err, errAttachmentUploadLimit):
		writeError(w, http.StatusTooManyRequests, err.Error())
	case errors.As(err, &tooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "attachment exceeds the 20 MB limit")
	case errors.Is(err, errAttachmentQuota):
		message := fmt.Sprintf("%s: maximum %d MiB and %d files", err.Error(), maxPendingAttachmentBytes>>20, maxPendingAttachmentFiles)
		writeError(w, http.StatusRequestEntityTooLarge, message)
	case errors.As(err, &inputErr):
		writeError(w, http.StatusBadRequest, inputErr.Error())
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func attachmentUploadName(req *http.Request) (string, error) {
	if name := req.Header.Get("X-Filename"); name != "" {
		return name, nil
	}
	disposition := req.Header.Get("Content-Disposition")
	if disposition != "" {
		_, params, err := mime.ParseMediaType(disposition)
		if err != nil {
			return "", fmt.Errorf("invalid Content-Disposition: %w", err)
		}
		if name := params["filename"]; name != "" {
			return name, nil
		}
	}
	return "", errors.New("X-Filename or Content-Disposition filename is required")
}

func (s *AttachmentStore) handleItem(w http.ResponseWriter, req *http.Request) {
	switch req.Method {
	case http.MethodGet, http.MethodHead:
		owner, err := deviceOwner(req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		s.handleGet(w, req.PathValue("id"), req.Method == http.MethodGet, owner)
	case http.MethodDelete:
		owner, err := deviceOwner(req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		s.handleDelete(w, req.PathValue("id"), owner)
	default:
		writeError(w, http.StatusMethodNotAllowed, "only GET, HEAD and DELETE are supported")
	}
}

func (s *AttachmentStore) handleGet(w http.ResponseWriter, id string, includeBody bool, deviceID string) {
	attachment, err := s.Get(id)
	// A device reads its own files and the server's images; anyone else's is
	// answered as missing.
	if err == nil && deviceID != "" && !attachment.ReadableBy(deviceID) {
		err = errAttachmentNotFound
	}
	if errors.Is(err, errAttachmentNotFound) {
		writeAttachmentItemError(w, includeBody, http.StatusNotFound, "attachment not found")
		return
	}
	if err != nil {
		writeAttachmentItemError(w, includeBody, http.StatusInternalServerError, err.Error())
		return
	}
	file, err := os.Open(attachment.Path)
	if err != nil {
		writeAttachmentItemError(w, includeBody, http.StatusNotFound, "attachment not found")
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeAttachmentItemError(w, includeBody, http.StatusNotFound, "attachment not found")
		return
	}
	if attachment.Sent != nil {
		if err := s.touchSent(id); err != nil {
			log.Printf("httpapi: sent file access not recorded: %v", err)
		}
	}
	dispositionType := "inline"
	if attachmentIsActiveContent(attachment.Name, attachment.MIME) {
		dispositionType = "attachment"
	}
	disposition := mime.FormatMediaType(dispositionType, map[string]string{"filename": attachment.Name})
	if disposition == "" {
		disposition = dispositionType
	}
	w.Header().Set("Content-Type", attachment.MIME)
	w.Header().Set("Content-Disposition", disposition)
	w.Header().Set("Content-Length", fmt.Sprintf("%d", attachment.Size))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", attachmentContentSecurityPolicy)
	if includeBody {
		if _, err := io.Copy(w, file); err != nil {
			return
		}
	}
}

func writeAttachmentItemError(w http.ResponseWriter, includeBody bool, status int, message string) {
	if !includeBody {
		w.WriteHeader(status)
		return
	}
	writeError(w, status, message)
}

func (s *AttachmentStore) handleDelete(w http.ResponseWriter, id, deviceID string) {
	err := s.DeleteFor(id, deviceID)
	switch {
	case errors.Is(err, errAttachmentNotFound):
		writeError(w, http.StatusNotFound, "attachment not found")
	case errors.Is(err, errAttachmentBound):
		writeError(w, http.StatusConflict, "attachment belongs to a sent message")
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
