package httpapi

import (
	"bytes"
	"encoding/json"
	"image"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func deviceUpload(t *testing.T, handler http.Handler, device, name string, body []byte, contentLength int64) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/attachments", bytes.NewReader(body))
	req.ContentLength = contentLength
	req.Header.Set("X-Filename", name)
	req.Header.Set("Content-Type", "text/plain")
	if device != "" {
		req.Header.Set(deviceIDHeader, device)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestDeviceUploadRecordsOwnerAndOnlyThatDeviceMayAttachIt(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := testAttachmentHandler(t, store)
	mine := deviceUpload(t, handler, "dev-a", "mine.txt", []byte("hello"), 5)
	if mine.Code != http.StatusCreated {
		t.Fatalf("device upload status = %d, body=%s", mine.Code, mine.Body.String())
	}
	var created Attachment
	if err := json.Unmarshal(mine.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(mine.Body.String(), "dev-a") {
		t.Fatalf("the response must not echo the owner: %s", mine.Body.String())
	}
	ownerFile, err := store.Upload("owner.txt", "text/plain", strings.NewReader("owner"))
	if err != nil {
		t.Fatal(err)
	}

	own := chatStreamDeps{attachments: store, deviceID: "dev-a"}
	if turn, err := own.turn(chatStreamRequest{Attachments: []string{created.ID}}, func() {}); err != nil || len(turn.attachments) != 1 {
		t.Fatalf("a device attaching its own file: turn=%v err=%v", turn, err)
	}
	for name, deps := range map[string]chatStreamDeps{
		"another device":       {attachments: store, deviceID: "dev-b"},
		"the owner's own file": {attachments: store, deviceID: "dev-a"},
	} {
		id := created.ID
		if name == "the owner's own file" {
			id = ownerFile.ID
		}
		_, err := deps.turn(chatStreamRequest{Attachments: []string{id}}, func() {})
		if !isAttachmentInputError(err) || !strings.Contains(err.Error(), "bilinmeyen veya silinmiş ek") {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	// The owner, with no device id, may attach any file.
	if _, err := (chatStreamDeps{attachments: store}).turn(chatStreamRequest{Attachments: []string{created.ID, ownerFile.ID}}, func() {}); err != nil {
		t.Fatalf("owner attach: %v", err)
	}
}

func TestDeviceUploadRequiresLengthAndAValidDeviceId(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := testAttachmentHandler(t, store)
	if rec := deviceUpload(t, handler, "dev-a", "a.txt", []byte("x"), -1); rec.Code != http.StatusLengthRequired {
		t.Fatalf("no length: status = %d", rec.Code)
	}
	for _, bad := range []string{"dev a", "../x", strings.Repeat("a", 65), "dev/1"} {
		if rec := deviceUpload(t, handler, bad, "a.txt", []byte("x"), 1); rec.Code != http.StatusBadRequest {
			t.Fatalf("device id %q: status = %d", bad, rec.Code)
		}
	}
	// The owner's upload keeps working without a declared length.
	if rec := deviceUpload(t, handler, "", "a.txt", []byte("x"), -1); rec.Code != http.StatusCreated {
		t.Fatalf("owner upload: status = %d", rec.Code)
	}
}

func TestDeviceUploadHasItsOwnQuota(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := testAttachmentHandler(t, store)
	for i := 0; i < maxDeviceAttachmentFiles; i++ {
		if rec := deviceUpload(t, handler, "dev-a", "a.txt", []byte("x"), 1); rec.Code != http.StatusCreated {
			t.Fatalf("upload %d: status = %d, body=%s", i, rec.Code, rec.Body.String())
		}
	}
	if rec := deviceUpload(t, handler, "dev-a", "a.txt", []byte("x"), 1); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over the device quota: status = %d", rec.Code)
	}
	if rec := deviceUpload(t, handler, "dev-b", "a.txt", []byte("x"), 1); rec.Code != http.StatusCreated {
		t.Fatalf("another device is not held back: status = %d", rec.Code)
	}
	if rec := deviceUpload(t, handler, "", "a.txt", []byte("x"), 1); rec.Code != http.StatusCreated {
		t.Fatalf("the owner is not held back: status = %d", rec.Code)
	}
}

func TestDeviceQuotaCountsUploadsStillBeingRead(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxDeviceAttachmentFiles-1; i++ {
		if _, err := store.upload("a.txt", "text/plain", strings.NewReader("x"), 1, "dev-a"); err != nil {
			t.Fatal(err)
		}
	}
	// Two uploads of the same device are both between reservation and
	// completion: only one fits under the cap.
	idOne, errOne := store.reserveUpload("reserved-one", 1, "dev-a")
	_, errTwo := store.reserveUpload("reserved-two", 1, "dev-a")
	if errOne != nil || idOne == "" {
		t.Fatalf("first reservation: %v", errOne)
	}
	if errTwo != errAttachmentQuota {
		t.Fatalf("second reservation error = %v, want the quota error", errTwo)
	}
	// Another device is not held back by it.
	if _, err := store.reserveUpload("reserved-three", 1, "dev-b"); err != nil {
		t.Fatalf("another device: %v", err)
	}
	if err := store.cleanupUploadReservation("reserved-one", idOne); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.reservationOwners["reserved-one"]; ok {
		t.Fatal("a finished reservation must forget its owner")
	}
}

func TestDeviceKeepsOwnershipOfASentFileAndGetsOneAnswerForEveryBadId(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mine, err := store.upload("mine.txt", "text/plain", strings.NewReader("mine"), 4, "dev-a")
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.upload("other.txt", "text/plain", strings.NewReader("other"), 5, "dev-b")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkAttached([]string{mine.ID}); err != nil {
		t.Fatal(err)
	}
	if got, err := store.ResolveFor([]string{mine.ID}, "dev-a"); err != nil || len(got) != 1 || got[0].Owner != "dev-a" {
		t.Fatalf("after being sent, the same device resolving its own file: %v %v", got, err)
	}

	missing := strings.Repeat("A", 32)
	messages := map[string]bool{}
	for _, ids := range [][]string{{other.ID, missing}, {missing, other.ID}, {other.ID}, {missing}, {"bad id"}} {
		_, err := store.ResolveFor(ids, "dev-a")
		if err == nil {
			t.Fatalf("ResolveFor(%v) accepted", ids)
		}
		messages[err.Error()] = true
		if strings.Contains(err.Error(), other.ID) || strings.Contains(err.Error(), missing) {
			t.Fatalf("the answer names an id: %v", err)
		}
	}
	if len(messages) != 1 {
		t.Fatalf("the answers differ: %v", messages)
	}
}

func TestDeviceMayDeleteOnlyItsOwnUnsentFile(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := testAttachmentHandler(t, store)
	mine, _ := store.upload("mine.txt", "text/plain", strings.NewReader("mine"), 4, "dev-a")
	other, _ := store.upload("other.txt", "text/plain", strings.NewReader("other"), 5, "dev-b")
	ownerFile, _ := store.Upload("owner.txt", "text/plain", strings.NewReader("owner"))
	sent, _ := store.upload("sent.txt", "text/plain", strings.NewReader("sent"), 4, "dev-a")
	if err := store.MarkAttached([]string{sent.ID}); err != nil {
		t.Fatal(err)
	}
	del := func(device, id string) int {
		req := httptest.NewRequest(http.MethodDelete, "/v1/attachments/"+id, nil)
		if device != "" {
			req.Header.Set(deviceIDHeader, device)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := del("dev-a", other.ID); code != http.StatusNotFound {
		t.Fatalf("another device's file: status = %d", code)
	}
	if code := del("dev-a", ownerFile.ID); code != http.StatusNotFound {
		t.Fatalf("the owner's file: status = %d", code)
	}
	if code := del("dev-a", sent.ID); code != http.StatusConflict {
		t.Fatalf("its own sent file: status = %d", code)
	}
	if code := del("dev-a", mine.ID); code != http.StatusNoContent {
		t.Fatalf("its own unsent file: status = %d", code)
	}
	if _, err := store.Get(other.ID); err != nil {
		t.Fatalf("the other device's file must survive: %v", err)
	}
	if code := del("", ownerFile.ID); code != http.StatusNoContent {
		t.Fatalf("the owner deleting its file: status = %d", code)
	}
}

// The proxy hands the gateway a Content-Disposition it built itself; the
// gateway must read back exactly the checked name.
func TestAttachmentUploadNameReadsTheProxyRebuiltDisposition(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/attachments", nil)
	req.Header.Set("Content-Disposition", "attachment; filename*=UTF-8''G%C3%BCnl%C3%BCk%20%281%29.md")
	got, err := attachmentUploadName(req)
	if err != nil || got != "Günlük (1).md" {
		t.Fatalf("name = %q, err = %v", got, err)
	}
}

func TestDeviceReadsOnlyItsOwnFilesAndServerImages(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := testAttachmentHandler(t, store)
	mine, _ := store.upload("mine.txt", "text/plain", strings.NewReader("mine"), 4, "dev-a")
	other, _ := store.upload("other.txt", "text/plain", strings.NewReader("other"), 5, "dev-b")
	ownerFile, _ := store.Upload("owner.txt", "text/plain", strings.NewReader("owner"))
	png := []byte("\x89PNG\r\n\x1a\nfixture")
	generated, err := store.storeAttached(func(id string) string { return "generated-" + id[:8] + ".png" }, "image/png", bytes.NewReader(png), image.Config{Width: 1, Height: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	get := func(device, method, id string) int {
		req := httptest.NewRequest(method, "/v1/attachments/"+id, nil)
		if device != "" {
			req.Header.Set(deviceIDHeader, device)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		if code := get("dev-a", method, mine.ID); code != http.StatusOK {
			t.Fatalf("%s own file: %d", method, code)
		}
		if code := get("dev-a", method, generated.ID); code != http.StatusOK {
			t.Fatalf("%s a generated image: %d", method, code)
		}
		if code := get("dev-a", method, other.ID); code != http.StatusNotFound {
			t.Fatalf("%s another device's file: %d", method, code)
		}
		if code := get("dev-a", method, ownerFile.ID); code != http.StatusNotFound {
			t.Fatalf("%s the owner's file: %d", method, code)
		}
	}
	if code := get("", http.MethodGet, other.ID); code != http.StatusOK {
		t.Fatalf("the owner reads any file: %d", code)
	}
	// An image generated before files were marked is told by its name and by having been sent.
	legacy := Attachment{Owner: "", Attached: true, Kind: attachmentImage, Name: "generated-abcd1234.png"}
	if !legacy.ReadableBy("dev-a") {
		t.Fatal("a legacy generated image must stay readable")
	}
	if (Attachment{Owner: "", Attached: false, Kind: attachmentImage, Name: "generated-abcd1234.png"}).ReadableBy("dev-a") ||
		(Attachment{Owner: "", Attached: true, Kind: attachmentImage, Name: "photo.png"}).ReadableBy("dev-a") ||
		(Attachment{Owner: "", Attached: true, Kind: attachmentText, Name: "generated-abcd1234.png"}).ReadableBy("dev-a") {
		t.Fatal("only a sent image with a generated name counts as legacy generated")
	}
	// A device cannot attach or delete a server image: its mark matches no device.
	if _, err := store.ResolveFor([]string{generated.ID}, "dev-a"); err == nil {
		t.Fatal("a device attached a server image")
	}
}
