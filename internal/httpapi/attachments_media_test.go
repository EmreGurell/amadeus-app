package httpapi

import (
	"path/filepath"
	"strings"
	"testing"
)

// Audio and video go only the way the model sends them, and only when the
// content is what the name says.
func TestImportMediaFile(t *testing.T) {
	store, err := NewAttachmentStore(filepath.Join(t.TempDir(), "attachments"))
	if err != nil {
		t.Fatal(err)
	}
	const mp4 = "\x00\x00\x00\x18ftypisom"
	for name, want := range map[string]struct {
		body, mime string
		kind       attachmentKind
	}{
		"a.mp3":   {"ID3\x04", "audio/mpeg", attachmentAudio},
		"b.MP3":   {"\xff\xfb\x90\x00", "audio/mpeg", attachmentAudio},
		"a.wav":   {"RIFF\x00\x00\x00\x00WAVEfmt ", "audio/wav", attachmentAudio},
		"a.m4a":   {mp4, "audio/mp4", attachmentAudio},
		"a.aac":   {"\xff\xf1\x50\x80", "audio/aac", attachmentAudio},
		"a.flac":  {"fLaC\x00", "audio/flac", attachmentAudio},
		"a.ogg":   {"OggS\x00", "audio/ogg", attachmentAudio},
		"a.mp4":   {mp4, "video/mp4", attachmentVideo},
		"a.mov":   {"\x00\x00\x00\x08wide", "video/quicktime", attachmentVideo},
		"a.webm":  {"\x1a\x45\xdf\xa3", "video/webm", attachmentVideo},
		"not.txt": {"düz", "text/plain; charset=utf-8", attachmentText},
	} {
		a, err := store.ImportFile(name, strings.NewReader(want.body), "c1", "s1")
		if err != nil || a.Kind != want.kind || a.MIME != want.mime {
			t.Errorf("%s: %+v (%v)", name, a, err)
		}
	}
	for name, body := range map[string]string{
		"a.mp4": "<html>", "a.mp3": "\xff\xf1\x50\x80", "a.aac": "\xff\xfb\x90\x00", "a.wav": "RIFF\x00\x00\x00\x00WEBP", "a.webm": "", "a.avi": "RIFF",
	} {
		if _, err := store.ImportFile(name, strings.NewReader(body), "c1", "s1"); err == nil {
			t.Errorf("%s stored", name)
		}
	}
	if _, err := store.Upload("a.mp4", "video/mp4", strings.NewReader(mp4)); err == nil {
		t.Error("an upload of a video was stored")
	}
}
