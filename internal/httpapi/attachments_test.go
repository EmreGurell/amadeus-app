package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"amadeus/internal/accounts"
	"amadeus/internal/cliexec"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

func testAttachmentHandler(t *testing.T, store *AttachmentStore) http.Handler {
	t.Helper()
	return NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil,
		testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil,
		WithAttachmentStore(store))
}

func requestAttachmentUpload(t *testing.T, handler http.Handler, name, contentType string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/attachments", bytes.NewReader(body))
	req.Header.Set("X-Filename", name)
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func requestAttachmentUploadReader(t *testing.T, handler http.Handler, name string, body io.Reader, contentLength int64) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/attachments", nil)
	req.Body = io.NopCloser(body)
	req.ContentLength = contentLength
	req.Header.Set("X-Filename", name)
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func seedPendingAttachmentFiles(t *testing.T, store *AttachmentStore, count int, size int64) {
	t.Helper()
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("%032x", i+1)
		dir := filepath.Join(store.root, id)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		meta := attachmentMetadata{
			Name: "seed.txt", Kind: attachmentText, MIME: "text/plain; charset=utf-8", Size: size, CreatedAt: time.Now().UTC(),
		}
		encoded, err := json.Marshal(meta)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".metadata.json"), encoded, 0600); err != nil {
			t.Fatal(err)
		}
		payload, err := os.OpenFile(filepath.Join(dir, meta.Name), os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if err := payload.Truncate(size); err != nil {
			_ = payload.Close()
			t.Fatal(err)
		}
		if err := payload.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

type gatedAttachmentReader struct {
	started chan<- struct{}
	release <-chan struct{}
	data    []byte
	read    bool
}

func (r *gatedAttachmentReader) Read(p []byte) (int, error) {
	if r.read {
		return 0, io.EOF
	}
	r.read = true
	r.started <- struct{}{}
	<-r.release
	return copy(p, r.data), nil
}

type trackingAttachmentReader struct {
	data []byte
	read bool
}

func (r *trackingAttachmentReader) Read(p []byte) (int, error) {
	r.read = true
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

type failingAttachmentReader struct{}

func (failingAttachmentReader) Read([]byte) (int, error) {
	return 0, errors.New("injected attachment read failure")
}

func TestAttachmentUploadGetDeleteAndSafeName(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := testAttachmentHandler(t, store)
	png := []byte("\x89PNG\r\n\x1a\nfixture")
	created := requestAttachmentUpload(t, handler, `../../private\../photo.png`, "image/png", png)
	if created.Code != http.StatusCreated {
		t.Fatalf("POST status = %d, body=%s", created.Code, created.Body.String())
	}
	var response Attachment
	if err := json.Unmarshal(created.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Name != "photo.png" || response.Kind != attachmentImage || response.MIME != "image/png" || response.Size != int64(len(png)) {
		t.Fatalf("upload response = %+v", response)
	}
	if !validAttachmentID(response.ID) || strings.Contains(response.ID, "/") {
		t.Fatalf("id is not an opaque URL-safe token: %q", response.ID)
	}
	if got := filepath.Join(store.root, response.ID, response.Name); got != filepath.Join(store.root, response.ID, "photo.png") {
		t.Fatalf("stored name is unsafe: %q", got)
	}

	got := doRequest(t, handler, http.MethodGet, "/v1/attachments/"+response.ID, "", nil)
	if got.Code != http.StatusOK || got.Header().Get("Content-Type") != "image/png" || !bytes.Equal(got.Body.Bytes(), png) {
		t.Fatalf("GET status=%d type=%q body=%q", got.Code, got.Header().Get("Content-Type"), got.Body.Bytes())
	}
	if !strings.Contains(got.Header().Get("Content-Disposition"), "photo.png") {
		t.Fatalf("Content-Disposition = %q", got.Header().Get("Content-Disposition"))
	}

	deleted := doRequest(t, handler, http.MethodDelete, "/v1/attachments/"+response.ID, "", nil)
	if deleted.Code != http.StatusNoContent {
		t.Fatalf("DELETE status = %d, body=%s", deleted.Code, deleted.Body.String())
	}
	missing := doRequest(t, handler, http.MethodGet, "/v1/attachments/"+response.ID, "", nil)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("GET after DELETE status = %d, want 404", missing.Code)
	}
}

func TestAttachmentHeadReturnsMetadataWithoutBody(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := testAttachmentHandler(t, store)
	created := requestAttachmentUpload(t, handler, "status.txt", "text/plain", []byte("body"))
	var attachment Attachment
	if err := json.Unmarshal(created.Body.Bytes(), &attachment); err != nil {
		t.Fatal(err)
	}
	path := "/v1/attachments/" + attachment.ID
	got := doRequest(t, handler, http.MethodGet, path, "", nil)
	head := doRequest(t, handler, http.MethodHead, path, "", nil)
	if head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Fatalf("HEAD status=%d body=%q", head.Code, head.Body.String())
	}
	for _, header := range []string{"Content-Type", "Content-Disposition", "Content-Length", "X-Content-Type-Options"} {
		if head.Header().Get(header) != got.Header().Get(header) {
			t.Errorf("HEAD %s=%q, GET=%q", header, head.Header().Get(header), got.Header().Get(header))
		}
	}

	missing := doRequest(t, handler, http.MethodHead, "/v1/attachments/0123456789abcdefghijklmnopqrstuv", "", nil)
	if missing.Code != http.StatusNotFound || missing.Body.Len() != 0 {
		t.Fatalf("missing HEAD status=%d body=%q", missing.Code, missing.Body.String())
	}
}

func TestAttachmentUploadAcceptsRFC5987Filename(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/attachments", strings.NewReader("merhaba"))
	req.Header.Set("Content-Disposition", "attachment; filename*=UTF-8''%E2%9C%93.txt")
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	testAttachmentHandler(t, store).ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var response Attachment
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Name != "✓.txt" {
		t.Fatalf("name=%q, want decoded UTF-8 filename", response.Name)
	}
}

func TestAttachmentUploadAcceptsTextExtensionsRegardlessOfDeclaredMIME(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := testAttachmentHandler(t, store)
	for _, tc := range []struct {
		name string
		mime string
		data string
	}{
		{name: "source.ts", mime: "video/mp2t", data: "const answer = 42;"},
		{name: "script.sh", mime: "application/x-sh", data: "#!/bin/sh\nprintf ok\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := requestAttachmentUpload(t, handler, tc.name, tc.mime, []byte(tc.data))
			if rec.Code != http.StatusCreated {
				t.Fatalf("upload status=%d body=%s", rec.Code, rec.Body.String())
			}
			var uploaded Attachment
			if err := json.Unmarshal(rec.Body.Bytes(), &uploaded); err != nil {
				t.Fatal(err)
			}
			if uploaded.Kind != attachmentText || uploaded.MIME != "text/plain; charset=utf-8" {
				t.Fatalf("upload metadata = %+v, want safe UTF-8 text MIME", uploaded)
			}
			got := doRequest(t, handler, http.MethodGet, "/v1/attachments/"+uploaded.ID, "", nil)
			if got.Code != http.StatusOK || got.Header().Get("Content-Type") != "text/plain; charset=utf-8" || got.Body.String() != tc.data {
				t.Fatalf("GET status=%d type=%q body=%q", got.Code, got.Header().Get("Content-Type"), got.Body.String())
			}
		})
	}

	rejected := requestAttachmentUpload(t, handler, "binary.ts", "video/mp2t", []byte{0xff, 0xfe, 0x00, 0x80})
	if rejected.Code != http.StatusBadRequest {
		t.Fatalf("binary .ts status=%d body=%s, want 400", rejected.Code, rejected.Body.String())
	}
}

func TestAttachmentUploadClassifiesCompoundAndKnownTextNames(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := testAttachmentHandler(t, store)
	for _, name := range []string{".env", ".env.example", ".env.local", "Dockerfile", "Makefile"} {
		t.Run(name, func(t *testing.T) {
			rec := requestAttachmentUpload(t, handler, name, "application/octet-stream", []byte("KEY=value\n"))
			if rec.Code != http.StatusCreated {
				t.Fatalf("upload status=%d body=%s", rec.Code, rec.Body.String())
			}
			var uploaded Attachment
			if err := json.Unmarshal(rec.Body.Bytes(), &uploaded); err != nil {
				t.Fatal(err)
			}
			if uploaded.Name != name || uploaded.Kind != attachmentText || uploaded.MIME != "text/plain; charset=utf-8" {
				t.Fatalf("upload metadata = %+v, want named UTF-8 text attachment", uploaded)
			}
		})
	}
}

func TestSafeAttachmentNamePreservesExtensionAndUTF8Boundary(t *testing.T) {
	for _, tc := range []struct {
		name string
		ext  string
	}{
		{name: strings.Repeat("a", maxAttachmentNameBytes+20) + ".ts", ext: ".ts"},
		{name: strings.Repeat("é", 130) + ".sh", ext: ".sh"},
	} {
		got := safeAttachmentName(tc.name)
		if len(got) > maxAttachmentNameBytes || !strings.HasSuffix(got, tc.ext) || !utf8.ValidString(got) {
			t.Errorf("safe name %q: bytes=%d validUTF8=%t; want <=%d bytes, suffix %q", got, len(got), utf8.ValidString(got), maxAttachmentNameBytes, tc.ext)
		}
	}
}

func TestOversizedOllamaImagesStayPendingWhenChatReturns413(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, 3)
	createdAt := time.Now().Add(-attachmentRetention - time.Minute).UTC()
	for i := 0; i < 3; i++ {
		id := fmt.Sprintf("%032x", i+1)
		name := fmt.Sprintf("image-%d.png", i)
		dir := filepath.Join(store.root, id)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write([]byte("\x89PNG\r\n\x1a\n")); err != nil {
			_ = file.Close()
			t.Fatal(err)
		}
		if err := file.Truncate(maxAttachmentBytes); err != nil {
			_ = file.Close()
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		if err := writeStoredAttachmentMetadata(dir, name, attachmentImage, "image/png", maxAttachmentBytes, createdAt, false, image.Config{}, "", nil); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}

	chatRequests := 0
	client := &http.Client{Transport: attachmentRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/api/show" {
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"capabilities":["vision"]}`)), Request: req}, nil
		}
		chatRequests++
		return nil, fmt.Errorf("unexpected Ollama provider request %s", req.URL.Path)
	})}
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "ollama-vision", Brand: "ollama", Command: "ollama", BaseURL: "http://ollama.test", Model: "qwen3-vl", Local: true, Active: true}); err != nil {
		t.Fatal(err)
	}
	executor := &cliexec.Executor{OllamaHTTPClient: client}
	r := router.New(pool, executor, receipt.NewWriter(t.TempDir()))
	body, err := json.Marshal(chatStreamRequest{Brand: "ollama", AccountID: "ollama-vision", Prompt: "Describe these.", Attachments: ids})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/stream", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	handleChatStream(rec, req, r, chatStreamDeps{attachments: store, ollamaHTTPClient: client})
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("chat status=%d body=%s, want 413", rec.Code, rec.Body.String())
	}
	if chatRequests != 0 {
		t.Fatalf("Ollama provider requests=%d, want no request after pre-send rejection", chatRequests)
	}
	if err := store.Delete(ids[0]); err != nil {
		t.Fatalf("Delete after 413 = %v, want pending attachment to remain deletable", err)
	}
	if err := store.CleanupExpired(time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids[1:] {
		if _, err := store.Get(id); !errors.Is(err, errAttachmentNotFound) {
			t.Errorf("expired attachment %s error=%v, want cleanup to remove pending file", id, err)
		}
	}
}

func TestImportGeneratedImageIsAttachedAndReleased(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "codex-output.png")
	writeAttachmentTestPNG(t, source)

	attachment, err := store.ImportGeneratedImage(source)
	if err != nil {
		t.Fatalf("ImportGeneratedImage: %v", err)
	}
	if !attachment.Attached || attachment.Kind != attachmentImage || attachment.MIME != "image/png" {
		t.Fatalf("generated attachment metadata = %+v", attachment)
	}
	if attachment.Width != 2 || attachment.Height != 3 {
		t.Fatalf("generated image dimensions = %dx%d, want 2x3", attachment.Width, attachment.Height)
	}
	sourceBytes, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	storedBytes, err := os.ReadFile(attachment.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(storedBytes, sourceBytes) {
		t.Fatal("stored generated image bytes differ from the validated source bytes")
	}
	if !strings.HasPrefix(attachment.Name, "generated-") || filepath.Ext(attachment.Name) != ".png" {
		t.Fatalf("generated attachment name = %q", attachment.Name)
	}
	if _, count, err := store.pendingUsageLocked(); err != nil || count != 0 {
		t.Fatalf("pending usage = count %d, err %v; generated attachment must not count", count, err)
	}
	if err := store.CleanupExpired(attachment.CreatedAt.Add(attachmentRetention + time.Second)); err != nil {
		t.Fatalf("CleanupExpired: %v", err)
	}
	if _, err := store.Get(attachment.ID); err != nil {
		t.Fatalf("attached generated image was removed by pending cleanup: %v", err)
	}
	if err := store.Release([]string{attachment.ID}); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if _, err := store.Get(attachment.ID); !errors.Is(err, errAttachmentNotFound) {
		t.Fatalf("Get after release error = %v, want not found", err)
	}
}

func TestOpenGeneratedPNGWaitsForTruncatedPNGToFinish(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "generated.png")
	completePath := filepath.Join(dir, "complete.png")
	writeAttachmentTestPNG(t, completePath)
	completeBytes, err := os.ReadFile(completePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(completeBytes) <= 12 {
		t.Fatal("PNG fixture is too short to remove its IEND chunk")
	}
	truncatedBytes := completeBytes[:len(completeBytes)-12]
	if _, err := validateGeneratedPNG(truncatedBytes); err == nil {
		t.Fatal("full PNG decoder accepted a file without its IEND chunk")
	}
	if err := os.WriteFile(source, truncatedBytes, 0600); err != nil {
		t.Fatal(err)
	}

	type openResult struct {
		data       []byte
		dimensions image.Config
		err        error
	}
	result := make(chan openResult, 1)
	started := make(chan struct{})
	go func() {
		close(started)
		data, dimensions, err := openGeneratedPNG(source)
		result <- openResult{data: data, dimensions: dimensions, err: err}
	}()
	<-started
	time.Sleep(generatedImageStabilityInterval + 50*time.Millisecond)
	select {
	case early := <-result:
		t.Fatalf("truncated PNG was returned before completion: err=%v", early.err)
	default:
	}

	if err := os.WriteFile(source, completeBytes, 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case opened := <-result:
		if opened.err != nil {
			t.Fatalf("open completed PNG: %v", opened.err)
		}
		if !bytes.Equal(opened.data, completeBytes) {
			t.Fatal("returned PNG bytes differ from the completed file")
		}
		if opened.dimensions.Width != 2 || opened.dimensions.Height != 3 {
			t.Fatalf("PNG dimensions = %dx%d, want 2x3", opened.dimensions.Width, opened.dimensions.Height)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("openGeneratedPNG did not accept the completed PNG")
	}
}

func TestOpenGeneratedPNGAcceptsCompletePNG(t *testing.T) {
	source := filepath.Join(t.TempDir(), "generated.png")
	writeAttachmentTestPNG(t, source)
	expected, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}

	data, dimensions, err := openGeneratedPNG(source)
	if err != nil {
		t.Fatalf("open complete PNG: %v", err)
	}
	if !bytes.Equal(data, expected) {
		t.Fatal("returned PNG bytes differ from the complete file")
	}
	if dimensions.Width != 2 || dimensions.Height != 3 {
		t.Fatalf("PNG dimensions = %dx%d, want 2x3", dimensions.Width, dimensions.Height)
	}
}

func TestImportGeneratedImageRejectsNonPNG(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "not-an-image.png")
	if err := os.WriteFile(source, []byte("plain text"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ImportGeneratedImage(source); err == nil {
		t.Fatal("ImportGeneratedImage accepted a non-PNG file")
	}
}

func writeAttachmentTestPNG(t *testing.T, path string) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	imageData := image.NewRGBA(image.Rect(0, 0, 2, 3))
	imageData.Set(0, 0, color.White)
	if err := png.Encode(file, imageData); err != nil {
		t.Fatal(err)
	}
}

func TestAttachmentUploadRejectsUnsupportedOrMisidentifiedContent(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := testAttachmentHandler(t, store)
	for _, tc := range []struct {
		name string
		mime string
		data []byte
	}{
		{name: "archive.zip", mime: "application/zip", data: []byte("PK\x03\x04not text")},
		{name: "photo.png", mime: "image/png", data: []byte("not a png")},
		{name: "broken.txt", mime: "text/plain", data: []byte{'a', 0, 'b'}},
		{name: "late-nul.txt", mime: "text/plain", data: append(bytes.Repeat([]byte("a"), 600), 0)},
		{name: "wrong.jpg", mime: "image/png", data: []byte("\xff\xd8\xffjpeg")},
	} {
		rec := requestAttachmentUpload(t, handler, tc.name, tc.mime, tc.data)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s status = %d, body=%s", tc.name, rec.Code, rec.Body.String())
		}
	}
}

func TestAttachmentUploadEnforcesTwentyMiBLimit(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := testAttachmentHandler(t, store)
	exact := bytes.Repeat([]byte("a"), int(maxAttachmentBytes))
	accepted := requestAttachmentUpload(t, handler, "exact.txt", "text/plain", exact)
	if accepted.Code != http.StatusCreated {
		t.Fatalf("exactly 20 MiB status = %d, body=%s", accepted.Code, accepted.Body.String())
	}
	tooLarge := append(exact, 'b')
	rejected := requestAttachmentUpload(t, handler, "large.txt", "text/plain", tooLarge)
	if rejected.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("20 MiB + 1 byte status = %d, body=%s", rejected.Code, rejected.Body.String())
	}
}

func TestAttachmentUploadEnforcesPendingStoreQuotaAndExcludesSentFiles(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var first Attachment
	for i := 0; i < maxPendingAttachmentFiles; i++ {
		attachment, err := store.Upload("pending.txt", "text/plain", strings.NewReader("pending"))
		if err != nil {
			t.Fatalf("upload pending file %d: %v", i+1, err)
		}
		if i == 0 {
			first = attachment
		}
	}

	rejected := requestAttachmentUpload(t, testAttachmentHandler(t, store), "over-quota.txt", "text/plain", []byte("pending"))
	if rejected.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rejected.Body.String(), "200 files") {
		t.Fatalf("over-quota upload status=%d body=%s", rejected.Code, rejected.Body.String())
	}

	if err := store.MarkAttached([]string{first.ID}); err != nil {
		t.Fatal(err)
	}
	accepted := requestAttachmentUpload(t, testAttachmentHandler(t, store), "after-send.txt", "text/plain", []byte("pending"))
	if accepted.Code != http.StatusCreated {
		t.Fatalf("upload after one file was sent status=%d body=%s", accepted.Code, accepted.Body.String())
	}
}

func TestAttachmentUploadReservesConcurrentQuotaBeforeReading(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	seededFiles := int(maxPendingAttachmentBytes/maxAttachmentBytes) - 1
	seedPendingAttachmentFiles(t, store, seededFiles, maxAttachmentBytes)
	handler := testAttachmentHandler(t, store)

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	firstResponse := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		reader := &gatedAttachmentReader{started: started, release: release, data: []byte("x")}
		firstResponse <- requestAttachmentUploadReader(t, handler, "first.txt", reader, maxAttachmentBytes)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("first upload did not begin reading")
	}

	secondReader := &trackingAttachmentReader{data: []byte("y")}
	second := requestAttachmentUploadReader(t, handler, "second.txt", secondReader, 1)
	if second.Code != http.StatusRequestEntityTooLarge || !strings.Contains(second.Body.String(), "quota") {
		close(release)
		t.Fatalf("second upload status=%d body=%s", second.Code, second.Body.String())
	}
	if secondReader.read {
		close(release)
		t.Fatal("second upload read its body before its quota reservation was rejected")
	}

	close(release)
	if first := <-firstResponse; first.Code != http.StatusCreated {
		t.Fatalf("first upload status=%d body=%s", first.Code, first.Body.String())
	}
}

func TestAttachmentUploadFailureCleansTemporaryFileAndReservation(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	seededFiles := int(maxPendingAttachmentBytes/maxAttachmentBytes) - 1
	seedPendingAttachmentFiles(t, store, seededFiles, maxAttachmentBytes)
	handler := testAttachmentHandler(t, store)

	failed := requestAttachmentUploadReader(t, handler, "failed.txt", failingAttachmentReader{}, maxAttachmentBytes)
	if failed.Code != http.StatusInternalServerError {
		t.Fatalf("failed upload status=%d body=%s", failed.Code, failed.Body.String())
	}
	entries, err := os.ReadDir(store.root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != seededFiles {
		t.Fatalf("stored directories after failed upload = %d, want only the %d seeded files", len(entries), seededFiles)
	}

	recovered := requestAttachmentUploadReader(t, handler, "recovered.txt", strings.NewReader("ok"), maxAttachmentBytes)
	if recovered.Code != http.StatusCreated {
		t.Fatalf("upload after cleanup status=%d body=%s", recovered.Code, recovered.Body.String())
	}
}

func TestAttachmentUploadReturnsTooManyRequestsAtConcurrentLimit(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := testAttachmentHandler(t, store)
	started := make(chan struct{}, maxConcurrentAttachmentUploads)
	responses := make(chan *httptest.ResponseRecorder, maxConcurrentAttachmentUploads)
	releases := make([]chan struct{}, maxConcurrentAttachmentUploads)
	for i := range releases {
		releases[i] = make(chan struct{})
		go func(i int) {
			reader := &gatedAttachmentReader{started: started, release: releases[i], data: []byte("x")}
			responses <- requestAttachmentUploadReader(t, handler, fmt.Sprintf("active-%d.txt", i), reader, 1)
		}(i)
	}
	for range releases {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			for _, release := range releases {
				close(release)
			}
			t.Fatal("concurrent uploads did not all reach the body reader")
		}
	}

	rejected := requestAttachmentUpload(t, handler, "excess.txt", "text/plain", []byte("x"))
	if rejected.Code != http.StatusTooManyRequests {
		t.Fatalf("excess upload status=%d body=%s", rejected.Code, rejected.Body.String())
	}
	for _, release := range releases {
		close(release)
	}
	var wait sync.WaitGroup
	wait.Add(len(releases))
	for range releases {
		go func() {
			defer wait.Done()
			if response := <-responses; response.Code != http.StatusCreated {
				t.Errorf("active upload status=%d body=%s", response.Code, response.Body.String())
			}
		}()
	}
	wait.Wait()
}

func TestAttachmentDeleteCannotRemoveSentFile(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	attachment, err := store.Upload("note.md", "text/markdown", strings.NewReader("read me"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkAttached([]string{attachment.ID}); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(attachment.ID); !errors.Is(err, errAttachmentBound) {
		t.Fatalf("Delete attached file error = %v, want errAttachmentBound", err)
	}
	if _, err := os.Stat(attachment.Path); err != nil {
		t.Fatalf("sent file was removed: %v", err)
	}
}

func TestAttachmentReleaseDeletesSentFileAndPendingDeleteStillWorks(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	attached, err := store.Upload("sent.txt", "text/plain", strings.NewReader("sent"))
	if err != nil {
		t.Fatal(err)
	}
	pending, err := store.Upload("pending.txt", "text/plain", strings.NewReader("pending"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkAttached([]string{attached.ID}); err != nil {
		t.Fatal(err)
	}
	handler := testAttachmentHandler(t, store)
	released := doRequest(t, handler, http.MethodPost, "/v1/attachments/release",
		fmt.Sprintf(`{"ids":[%q]}`, attached.ID), nil)
	if released.Code != http.StatusNoContent {
		t.Fatalf("release status=%d body=%s", released.Code, released.Body.String())
	}
	if _, err := os.Stat(attached.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("released attachment still exists: %v", err)
	}
	deleted := doRequest(t, handler, http.MethodDelete, "/v1/attachments/"+pending.ID, "", nil)
	if deleted.Code != http.StatusNoContent {
		t.Fatalf("pending DELETE status=%d body=%s", deleted.Code, deleted.Body.String())
	}
}

func TestAttachmentReleaseRequiresGatewayAuth(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	attachment, err := store.Upload("sent.txt", "text/plain", strings.NewReader("sent"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkAttached([]string{attachment.ID}); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "release-token", testMemDeps(t), nil,
		testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil,
		WithAttachmentStore(store))
	body := fmt.Sprintf(`{"ids":[%q]}`, attachment.ID)
	unauthorized := doRequest(t, handler, http.MethodPost, "/v1/attachments/release", body, nil)
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized release status=%d body=%s", unauthorized.Code, unauthorized.Body.String())
	}
	if _, err := os.Stat(attachment.Path); err != nil {
		t.Fatalf("unauthorized release removed attachment: %v", err)
	}
	authorized := doRequest(t, handler, http.MethodPost, "/v1/attachments/release", body,
		map[string]string{"Authorization": "Bearer release-token"})
	if authorized.Code != http.StatusNoContent {
		t.Fatalf("authorized release status=%d body=%s", authorized.Code, authorized.Body.String())
	}
}

func TestAttachmentCleanupRemovesOnlyOldUnboundFiles(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pending, err := store.Upload("pending.txt", "text/plain", strings.NewReader("pending"))
	if err != nil {
		t.Fatal(err)
	}
	sent, err := store.Upload("sent.txt", "text/plain", strings.NewReader("sent"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkAttached([]string{sent.ID}); err != nil {
		t.Fatal(err)
	}
	for _, attachment := range []Attachment{pending, sent} {
		meta, err := readAttachmentMetadata(filepath.Dir(attachment.Path))
		if err != nil {
			t.Fatal(err)
		}
		meta.CreatedAt = time.Now().Add(-25 * time.Hour)
		encoded, err := json.Marshal(meta)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(attachment.Path), ".metadata.json"), encoded, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.CleanupExpired(time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(pending.ID); !errors.Is(err, errAttachmentNotFound) {
		t.Fatalf("expired unbound attachment error = %v", err)
	}
	if _, err := store.Get(sent.ID); err != nil {
		t.Fatalf("sent attachment was collected: %v", err)
	}
}

func TestChatTurnValidatesAttachmentCountAndIDsBeforeRouting(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Upload("known.txt", "text/plain", strings.NewReader("known"))
	if err != nil {
		t.Fatal(err)
	}
	deps := chatStreamDeps{attachments: store}
	_, err = deps.turn(chatStreamRequest{Attachments: []string{"unknown-id"}}, func() {})
	if !isAttachmentInputError(err) || !strings.Contains(err.Error(), "bilinmeyen veya silinmiş ek") {
		t.Fatalf("unknown attachment error = %v", err)
	}
	tooMany := make([]string, maxChatAttachments+1)
	_, err = deps.turn(chatStreamRequest{Attachments: tooMany}, func() {})
	if !isAttachmentInputError(err) || !strings.Contains(err.Error(), "en fazla 10") {
		t.Fatalf("too many attachments error = %v", err)
	}
}

func TestChatStreamRejectsUnknownAttachmentBeforeExecutor(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	executor := &fakeStreamExecutor{}
	handler := NewHandler(testRouter(t, executor), testVaultStore(t), "", testMemDeps(t), nil,
		testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil,
		WithAttachmentStore(store))
	rec := doRequest(t, handler, http.MethodPost, "/v1/chat/stream",
		`{"brand":"claude","prompt":"hi","attachments":["unknown-id"]}`, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "bilinmeyen veya silinmiş ek") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if executor.calls != 0 {
		t.Fatalf("executor calls = %d, want no CLI start", executor.calls)
	}
}

func TestRoomRequestsRejectAttachmentFields(t *testing.T) {
	handler := testAttachmentHandler(t, nil)
	for _, path := range []string{"/v1/rooms", "/v1/rooms/rm-group/messages"} {
		rec := doRequest(t, handler, http.MethodPost, path, `{"attachments":[]}`, nil)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "attachments are not supported") {
			t.Errorf("POST %s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestAttachmentUploadCORSAllowsFilenameHeader(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil,
		testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil,
		WithAttachmentStore(store), WithAllowedOrigins([]string{"https://desktop.example"}))
	rec := doRequest(t, handler, http.MethodOptions, "/v1/attachments", "", map[string]string{
		"Origin": "https://desktop.example", "Access-Control-Request-Headers": "content-type,x-filename",
	})
	if rec.Code != http.StatusNoContent || !strings.Contains(rec.Header().Get("Access-Control-Allow-Headers"), "X-Filename") {
		t.Fatalf("preflight status=%d allowed-headers=%q", rec.Code, rec.Header().Get("Access-Control-Allow-Headers"))
	}
}
