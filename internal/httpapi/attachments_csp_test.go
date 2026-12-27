package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const wantAttachmentCSP = "sandbox; default-src 'none'; img-src data:; style-src 'unsafe-inline'; form-action 'none'; base-uri 'none'"

func uploadForHeaderTest(t *testing.T, name, contentType string, body []byte) (http.Handler, Attachment) {
	t.Helper()
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := testAttachmentHandler(t, store)
	created := requestAttachmentUpload(t, handler, name, contentType, body)
	if created.Code != http.StatusCreated {
		t.Fatalf("POST %s status = %d, body=%s", name, created.Code, created.Body.String())
	}
	var attachment Attachment
	if err := json.Unmarshal(created.Body.Bytes(), &attachment); err != nil {
		t.Fatal(err)
	}
	return handler, attachment
}

func TestAttachmentResponsesCarryCSPAndActiveContentIsDownloaded(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\nfixture")
	pdf := []byte("%PDF-1.4\nfixture")
	cases := []struct {
		name, contentType string
		body              []byte
		disposition       string
	}{
		{"page.html", "text/html", []byte("<script>alert(1)</script>"), "attachment"},
		{"page.htm", "text/plain", []byte("<script>alert(1)</script>"), "attachment"},
		{"logo.svg", "image/svg+xml", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), "attachment"},
		{"feed.xml", "application/xml", []byte(`<?xml version="1.0"?><a/>`), "attachment"},
		{"photo.png", "image/png", png, "inline"},
		{"doc.pdf", "application/pdf", pdf, "inline"},
		{"notes.txt", "text/plain", []byte("merhaba"), "inline"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler, attachment := uploadForHeaderTest(t, tc.name, tc.contentType, tc.body)
			path := "/v1/attachments/" + attachment.ID
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				rec := doRequest(t, handler, method, path, "", nil)
				if rec.Code != http.StatusOK {
					t.Fatalf("%s status = %d", method, rec.Code)
				}
				if got := rec.Header().Get("Content-Security-Policy"); got != wantAttachmentCSP {
					t.Errorf("%s Content-Security-Policy = %q", method, got)
				}
				if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
					t.Errorf("%s X-Content-Type-Options = %q", method, got)
				}
				if got := rec.Header().Get("Cross-Origin-Resource-Policy"); got != "" {
					t.Errorf("%s Cross-Origin-Resource-Policy must stay unset, got %q", method, got)
				}
				disposition := rec.Header().Get("Content-Disposition")
				if !strings.HasPrefix(disposition, tc.disposition) {
					t.Errorf("%s Content-Disposition = %q, want %s", method, disposition, tc.disposition)
				}
				if !strings.Contains(disposition, tc.name) {
					t.Errorf("%s Content-Disposition lost the filename: %q", method, disposition)
				}
			}
		})
	}
}

func TestAttachmentActiveContentByStoredMIME(t *testing.T) {
	for _, mime := range []string{
		"text/html", "text/html; charset=utf-8", "application/xhtml+xml", "image/svg+xml",
		"text/xml", "application/xml", "application/rss+xml", "application/atom+xml",
	} {
		if !attachmentIsActiveContent("file", mime) {
			t.Errorf("%q should be active content", mime)
		}
	}
	for _, mime := range []string{"image/png", "image/jpeg", "image/webp", "image/gif", "application/pdf", "text/plain; charset=utf-8"} {
		if attachmentIsActiveContent("file", mime) {
			t.Errorf("%q should stay inline", mime)
		}
	}
}
