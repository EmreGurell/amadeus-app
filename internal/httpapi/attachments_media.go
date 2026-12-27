package httpapi

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Audio and video are kinds of a file handed to the person only (SendFileToUser):
// the clients play them in the chat. An upload of one is still refused, no model
// reads them.
const (
	attachmentAudio attachmentKind = "audio"
	attachmentVideo attachmentKind = "video"
)

type mediaType struct {
	kind attachmentKind
	mime string
	// starts reports whether the file's first bytes are this container's.
	starts func(head []byte) bool
}

var mediaExtensions = map[string]mediaType{
	".mp3":  {attachmentAudio, "audio/mpeg", isMP3},
	".wav":  {attachmentAudio, "audio/wav", isWAV},
	".m4a":  {attachmentAudio, "audio/mp4", isMP4},
	".aac":  {attachmentAudio, "audio/aac", isADTS},
	".flac": {attachmentAudio, "audio/flac", func(b []byte) bool { return hasAt(b, 0, "fLaC") }},
	".ogg":  {attachmentAudio, "audio/ogg", isOgg},
	".opus": {attachmentAudio, "audio/ogg", isOgg},
	".mp4":  {attachmentVideo, "video/mp4", isMP4},
	".m4v":  {attachmentVideo, "video/mp4", isMP4},
	".mov":  {attachmentVideo, "video/quicktime", isMOV},
	".webm": {attachmentVideo, "video/webm", func(b []byte) bool { return hasAt(b, 0, "\x1a\x45\xdf\xa3") }},
}

func hasAt(b []byte, at int, want string) bool {
	return len(b) >= at+len(want) && string(b[at:at+len(want)]) == want
}

func isWAV(b []byte) bool { return hasAt(b, 0, "RIFF") && hasAt(b, 8, "WAVE") }
func isOgg(b []byte) bool { return hasAt(b, 0, "OggS") }
func isMP4(b []byte) bool { return hasAt(b, 4, "ftyp") }

// An older QuickTime file has no ftyp and starts with one of its other atoms.
func isMOV(b []byte) bool {
	return isMP4(b) || hasAt(b, 4, "moov") || hasAt(b, 4, "mdat") || hasAt(b, 4, "wide") || hasAt(b, 4, "free")
}

// An MPEG frame header: eleven sync bits, then a layer that is not the reserved
// one (0), which an ADTS header has there.
func isMP3(b []byte) bool {
	return hasAt(b, 0, "ID3") || len(b) >= 2 && b[0] == 0xff && b[1]&0xe0 == 0xe0 && b[1]&0x06 != 0
}

func isADTS(b []byte) bool {
	return hasAt(b, 0, "ID3") || len(b) >= 2 && b[0] == 0xff && b[1]&0xf6 == 0xf0
}

// classifyHandedFile is classifyAttachmentFile for a file the model hands to the
// person: the uploads' types, and audio and video. The name's type and the
// content's must agree, as an image's.
func classifyHandedFile(name, declaredMIME string, file *os.File) (attachmentKind, string, error) {
	ext := strings.ToLower(filepath.Ext(name))
	media, ok := mediaExtensions[ext]
	if !ok {
		return classifyAttachmentFile(name, declaredMIME, file)
	}
	var head [16]byte
	n, err := file.ReadAt(head[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", "", fmt.Errorf("read attachment header: %w", err)
	}
	if !media.starts(head[:n]) {
		return "", "", fmt.Errorf("%s uzantısı dosya içeriğiyle eşleşmiyor", ext)
	}
	return media.kind, media.mime, nil
}
