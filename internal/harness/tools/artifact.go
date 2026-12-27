package tools

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Artifact (H7.3d-1): the model shows the person a page it made - one HTML
// file, a report or a small interactive view - inside the chat, without ending
// its turn, and later puts new versions of it in its place. The page is kept
// in the gateway's attachment store and named by a stream event of the chat
// (user_artifact) its journal keeps. Nothing is published outside the person's
// own devices, and the gateway serves the page as any other attachment;
// drawing it, in a frame that can reach nothing, is the clients'.
//
// Registered only in the gateway's main chat and its sub-agents' queued turns
// (engine.Request.Artifacts), like NotifyUser and SendFileToUser.
//
// The page comes in the call (html) or from a file (path):
//   - html is what the model wrote, so it needs no card. It is not masked:
//     that would break the page. One holding a private key anywhere asks the
//     person once, every time; with nobody to ask it is refused.
//   - path is a file of the person's leaving for the chat, so it goes through
//     SendFileToUser's gate as it is (fileGate): its refusals, its cards and
//     its one reading into a snapshot. Only .html and .htm files.
//
// The call's arguments may be large, so what its events, the journal, the
// receipt and the card carry of them is the title and the page's size
// (ShownInput). The model's own conversation keeps the call as it made it.
//
// Versions are numbered by the store, with the copy, so a number the person
// was shown is never given again and a call that failed takes none.

// Artifact limits.
const (
	ArtifactMaxBytes = 2 << 20
	// ArtifactInputMaxBytes bounds a call's raw arguments, checked before they
	// are decoded: a page of ArtifactMaxBytes every byte of which is escaped
	// (\", \n) fits. Below the bridge's own 8 MiB for one MCP message.
	ArtifactInputMaxBytes = 2*ArtifactMaxBytes + 8<<10
	ArtifactTitleMaxChars = 80
	// Publishes and updates count alike.
	ArtifactTurnMax   = 10
	ArtifactHourMax   = 30
	ArtifactHourBytes = 20 << 20
	// The store's bounds (ArtifactHost.Check and Store).
	ArtifactVersionsMax = 50
	ArtifactChatMax     = 100

	artifactPathMaxBytes = 4 << 10
	artifactIDMaxBytes   = 64
)

// The store's refusals. An artifact of another chat is unknown here: the two
// must read the same.
var (
	ErrArtifactUnknown  = errors.New("bu sohbette böyle bir artifact yok; yenisi için action=publish kullan")
	ErrArtifactVersions = fmt.Errorf("bu artifact %d sürüme ulaştı; yenisi için action=publish kullan", ArtifactVersionsMax)
	ErrArtifactChatFull = fmt.Errorf("bu sohbette %d artifact var, yenisi açılamaz; var olanı action=update ile yenile", ArtifactChatMax)
)

// StoredArtifact is one version as it was stored.
type StoredArtifact struct {
	ArtifactID   string
	Version      int
	AttachmentID string
	Size         int64
}

// Artifact is one version as it is published: the publication's own id, the
// masked one-line title, and when.
type Artifact struct {
	StoredArtifact
	ID    string
	Title string
	At    time.Time
}

// ArtifactLimiter keeps, per session, the versions published in the last hour:
// a FileLimiter under its own bounds. Its zero value is ready.
type ArtifactLimiter struct{ l FileLimiter }

var artifactHour = hourRule{
	count: ArtifactHourMax, bytes: ArtifactHourBytes,
	full:  "artifact şu an yayınlanamıyor (çok sayıda sohbet etkin); içeriği yanıtında özetle",
	many:  "bu sohbette son bir saatte %d artifact sürümü yayınlandı (tavan %d); sonra yeniden dene",
	large: "bu sohbette son bir saatte yayınlanan artifact'lar %s; bununla %d MB tavanı aşılıyor",
}

func (l *ArtifactLimiter) check(sessionID string, size int64, now time.Time) string {
	return l.l.checkRule(&artifactHour, sessionID, 1, size, now)
}

func (l *ArtifactLimiter) take(sessionID string, size int64, now time.Time) (undo func(), why string) {
	return l.l.takeRule(&artifactHour, sessionID, 1, size, now)
}

// ArtifactHost is what one session's Artifact works through. The fields it
// shares with FileHost mean the same there.
type ArtifactHost struct {
	SessionID string
	Limiter   *ArtifactLimiter
	Person    bool
	Snapshot  func() (*os.File, error)
	Classify  func(name string, f *os.File) error
	// Check says why a version of artifactID ("" for a new artifact) would not
	// be taken now; it is asked before any card. Store decides.
	Check func(artifactID string) error
	// Order waits for the chat's turn to store and publish a version and
	// returns what ends it, so versions are published in the order they were
	// numbered whichever calls run at once (fix round 1). Held from before
	// Store until after Publish (and Release); no card is waited for in it.
	// The wait ends with ctx, in an error and no turn. Nil where calls cannot
	// run at once.
	Order func(ctx context.Context) (done func(), err error)
	// Store keeps body as the artifact's next version, or as the first of a
	// new one; Release takes one that was not published back, its number with
	// it.
	Store   func(artifactID, title string, body io.Reader) (StoredArtifact, error)
	Release func(attachmentID string)
	// Publish sends the version to the turn's stream (and so its journal); an
	// error means nobody got it. Nil refuses every call.
	Publish func(ctx context.Context, a Artifact) error
	Sent    int
	// Delivered says whether the turn published this very page under this
	// title, as a new artifact or as a version of artifactID, before this tool
	// was built, and as which version (FileHost.Delivered). page is nil while
	// the file is not read yet.
	Delivered func(artifactID, title string, page io.ReaderAt, size int64) (StoredArtifact, bool)
	Now       func() time.Time

	// Bound by the engine to the session's gate.
	CheckRead func(call Call, path string, look bool) ReadVerdict
	Confirm   func(ctx context.Context, call Call, summary string) (bool, string)

	once sync.Once
	own  *ArtifactLimiter
}

func (h *ArtifactHost) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *ArtifactHost) limiter() *ArtifactLimiter {
	if h.Limiter != nil {
		return h.Limiter
	}
	h.once.Do(func() { h.own = &ArtifactLimiter{} })
	return h.own
}

type artifactTool struct {
	wd   *Workdir
	host *ArtifactHost
	// mu guards sent, this turn's count: the tool is built once per turn.
	mu   sync.Mutex
	sent int
}

// NewArtifact builds the Artifact tool on host for one turn (the turn's count
// is the tool's own), reading files through wd. A nil host (or one without
// Publish) refuses every call; the definition is the same either way.
func NewArtifact(wd *Workdir, host *ArtifactHost) Tool {
	t := &artifactTool{wd: wd, host: host}
	if host != nil {
		t.sent = host.Sent
	}
	return t
}

func (t *artifactTool) Name() string { return ToolArtifact }

// ReadOnly implements ReadOnlyTool, for SendFileToUser's reasons; not
// parallel-safe: versions are numbered in the order the model wrote them.
func (t *artifactTool) ReadOnly() bool { return true }

func (t *artifactTool) Schema() Schema {
	return Schema{
		Name: ToolArtifact,
		Description: "Show the user a page you made, in a panel of their desktop app: a report, a table, a chart, a small interactive view. It is " +
			"not published anywhere else and does not end your turn. The page is one self-contained HTML file: no CDN script, remote image or font " +
			"is loaded and it has no network access, so put styles and scripts inline and images in data: URIs. " +
			"Give the page as html, or as path, a .html file you already wrote (better for a large page); exactly one of them, UTF-8, at most 2 MB. " +
			"action publish makes a new artifact and returns its artifact_id; update puts a new version in place of that artifact, in this chat only. " +
			"A path outside the working directory or one that looks like a secret, and a page holding a private key, asks the user every time. " +
			"Never put a secret, key, token or password in a page. Do not use it for an ordinary answer. At most 10 per turn.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "action": {"type": "string", "enum": ["publish", "update"], "description": "publish: a new artifact. update: a new version of artifact_id."},
    "title": {"type": "string", "minLength": 1, "maxLength": 80, "description": "The page's title, one line, at most 80 characters."},
    "html": {"type": "string", "description": "The whole page. Not together with path."},
    "path": {"type": "string", "description": "A .html or .htm file holding the page, relative to the working directory or absolute. Not together with html."},
    "artifact_id": {"type": "string", "description": "update only: the id publish returned."}
  },
  "required": ["action", "title"],
  "additionalProperties": false
}`),
	}
}

func (t *artifactTool) Execute(ctx context.Context, input json.RawMessage) Result {
	h := t.host
	if t.wd == nil || h == nil || h.Publish == nil || h.Store == nil || h.Check == nil || h.Classify == nil || h.Snapshot == nil {
		return Fail(ClassDenied, "bu oturumda artifact yayınlanamıyor; içeriği yanıtında özetle")
	}
	if len(input) > ArtifactInputMaxBytes {
		return Fail(ClassInvalidInput, "girdi en çok %d bayt olabilir (%d verildi); sayfa en çok %d MB, büyük sayfayı dosyaya yazıp path ile ver",
			ArtifactInputMaxBytes, len(input), ArtifactMaxBytes>>20)
	}
	// Before decoding, which would put U+FFFD in place of what is not.
	if !utf8.Valid(input) {
		return Fail(ClassInvalidInput, "girdi geçerli UTF-8 değil")
	}
	var in struct {
		Action     string  `json:"action"`
		Title      string  `json:"title"`
		HTML       *string `json:"html"`
		Path       *string `json:"path"`
		ArtifactID string  `json:"artifact_id"`
	}
	if err := strictDecode(input, &in); err != nil {
		return Fail(ClassInvalidInput, "%s", clip(err.Error(), 200))
	}
	switch {
	case in.Action != "publish" && in.Action != "update":
		return Fail(ClassInvalidInput, `action "publish" ya da "update" olmalı`)
	case in.Action == "publish" && in.ArtifactID != "":
		return Fail(ClassInvalidInput, "publish yeni bir artifact açar, artifact_id almaz; var olanı yenilemek için action=update")
	case in.Action == "update" && in.ArtifactID == "":
		return Fail(ClassInvalidInput, "update için artifact_id zorunlu (publish'in döndürdüğü)")
	case (in.HTML == nil) == (in.Path == nil):
		return Fail(ClassInvalidInput, "html ve path'ten tam olarak biri verilmeli")
	}
	if n := utf8.RuneCountInString(noticeLine(noticeClean(in.Title))); n > ArtifactTitleMaxChars {
		return Fail(ClassInvalidInput, "title en çok %d karakter olabilir (%d verildi); kısalt, kırpılmaz", ArtifactTitleMaxChars, n)
	}
	title := NoticeShownText(in.Title, ArtifactTitleMaxChars)
	if title == "" {
		return Fail(ClassInvalidInput, "title zorunlu: 1..%d görünür karakter", ArtifactTitleMaxChars)
	}
	if in.HTML != nil {
		if refused := artifactPage([]byte(*in.HTML), "html"); refused != nil {
			return *refused
		}
	} else if refused := artifactPath(*in.Path); refused != nil {
		return *refused
	}
	if err := h.Check(in.ArtifactID); err != nil {
		return artifactFailed(err)
	}

	call := Call{ID: ToolCallID(ctx), Name: ToolArtifact, Input: t.ShownInput(input)}
	lead := "Artifact yayınlanacak: " + title + "; "
	delivered := func(page io.ReaderAt, size int64) (StoredArtifact, bool) {
		if h.Delivered == nil {
			return StoredArtifact{}, false
		}
		return h.Delivered(in.ArtifactID, title, page, size)
	}
	var page []byte
	if in.HTML != nil {
		page = []byte(*in.HTML)
		if a, again := delivered(bytes.NewReader(page), int64(len(page))); again {
			return artifactShown(a)
		}
		if refused := t.askForKey(ctx, call, lead, page); refused != nil {
			return *refused
		}
	} else {
		var refused *Result
		page, refused = t.readPage(ctx, call, lead, *in.Path, func(page io.ReaderAt, size int64) bool {
			_, again := delivered(page, size)
			return again
		})
		if refused != nil {
			return *refused
		}
		if a, again := delivered(bytes.NewReader(page), int64(len(page))); again {
			return artifactShown(a)
		}
	}
	if err := ctx.Err(); err != nil {
		return artifactFailed(err)
	}

	// Counted before the copy, atomically, and given back when the page does
	// not go (as SendFileToUser's).
	size, now := int64(len(page)), h.now()
	giveBack, why := t.take(size, now)
	if why != "" {
		return artifactFailed(errors.New(why))
	}
	if h.Order != nil {
		done, err := h.Order(ctx)
		if err != nil {
			giveBack()
			return artifactFailed(err)
		}
		// Let go last, after the take back below.
		defer done()
	}
	var stored StoredArtifact
	published := false
	defer func() {
		if published {
			return
		}
		giveBack()
		if stored.AttachmentID != "" && h.Release != nil {
			h.Release(stored.AttachmentID)
		}
	}()
	// Asked again: the order may have been given as the context ended.
	err := ctx.Err()
	if err == nil {
		if stored, err = h.Store(in.ArtifactID, title, contextReader{ctx, bytes.NewReader(page)}); err == nil && stored.Size != size {
			err = errors.New("sayfa eksik kopyalandı")
		}
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = h.Publish(context.WithoutCancel(ctx), Artifact{StoredArtifact: stored, ID: newArtifactPublicationID(), Title: title, At: h.now()})
	}
	if err != nil {
		return artifactFailed(err)
	}
	published = true
	return artifactShown(stored)
}

// artifactShown is the result of a call whose page the person has.
func artifactShown(a StoredArtifact) Result {
	return Ok(fmt.Sprintf(`{"published":true,"artifact_id":%q,"version":%d}`, a.ArtifactID, a.Version))
}

func artifactFailed(err error) Result { return Fail(ClassDenied, "artifact yayınlanmadı: %v", err) }

// artifactPage says what is wrong with a page, whichever way it came; name is
// what to call it. Nil when nothing is.
func artifactPage(page []byte, name string) *Result {
	refuse := func(format string, args ...any) *Result {
		res := Fail(ClassInvalidInput, format, args...)
		return &res
	}
	switch {
	case len(page) > ArtifactMaxBytes:
		return refuse("%s %s; sayfa en çok %d MB olabilir", name, FileSizeText(int64(len(page))), ArtifactMaxBytes>>20)
	case !utf8.Valid(page):
		return refuse("%s geçerli UTF-8 değil", name)
	case bytes.IndexByte(page, 0) >= 0:
		return refuse("%s NUL karakteri içeriyor", name)
	case len(bytes.TrimSpace(page)) == 0:
		return refuse("%s boş", name)
	}
	return nil
}

// artifactPath refuses a path by its name alone, before anything is asked.
func artifactPath(path string) *Result {
	var res Result
	switch ext := strings.ToLower(filepath.Ext(path)); {
	case len(path) > artifactPathMaxBytes:
		res = Fail(ClassInvalidInput, "path en çok %d bayt olabilir", artifactPathMaxBytes)
	case ext != ".html" && ext != ".htm":
		res = Fail(ClassInvalidInput, "%s: path bir .html ya da .htm dosyası olmalı", path)
	default:
		return nil
	}
	return &res
}

// askForKey opens the once-only card for a page the model wrote that holds a
// private key; nil when there is none or the person let it through.
func (t *artifactTool) askForKey(ctx context.Context, call Call, lead string, page []byte) *Result {
	if !privateKeyHeader.Match(page) {
		return nil
	}
	// The bounds before the card: a call that cannot go asks nothing.
	if why := t.over(int64(len(page)), t.host.now()); why != "" {
		res := artifactFailed(errors.New(why))
		return &res
	}
	if t.host.Confirm == nil {
		res := FailWithCode(CodeApprovalDenied, ClassDenied, "sayfa özel anahtar içeriyor; yayınlamak için kullanıcının onayı gerekir ve bu turda "+
			"soracak kimse yok. Anahtarı sayfadan çıkar")
		return &res
	}
	if ok, why := t.host.Confirm(ctx, call, lead+"sayfa özel anahtar içeriyor"); !ok {
		if why == "" {
			why = ClassDenied + ": kullanıcı onaylamadı"
		}
		return &Result{Output: why + "; artifact yayınlanmadı", IsError: true, Code: CodeApprovalDenied}
	}
	return nil
}

// readPage is the page in the file at path, read through SendFileToUser's
// gate; one that is delivered already is not held to the bounds.
func (t *artifactTool) readPage(ctx context.Context, call Call, lead, path string, delivered func(page io.ReaderAt, size int64) bool) ([]byte, *Result) {
	h := t.host
	gate := fileGate{wd: t.wd, max: ArtifactMaxBytes, keyHead: ArtifactMaxBytes,
		host: &FileHost{Snapshot: h.Snapshot, Classify: h.Classify, CheckRead: h.CheckRead, Confirm: h.Confirm}}
	files, size, refused := gate.gather(ctx, call, []string{path}, lead, "", func(files []*sendingFile, size int64) *Result {
		var body io.ReaderAt
		if files[0].snap != nil {
			body = files[0].snap
		}
		if delivered(body, size) {
			return nil
		}
		if why := t.over(size, h.now()); why != "" {
			res := artifactFailed(errors.New(why))
			return &res
		}
		return nil
	})
	if refused != nil {
		return nil, refused
	}
	defer closeSnapshots(files)
	page := make([]byte, size)
	if _, err := files[0].snap.ReadAt(page, 0); err != nil && err != io.EOF {
		res := Fail(ClassDenied, "%s okunamadı", path)
		return nil, &res
	}
	return page, artifactPage(page, path)
}

// over says why a page of size bytes is one too many now ("" when not).
func (t *artifactTool) over(size int64, now time.Time) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if why := t.turnFull(); why != "" {
		return why
	}
	return t.host.limiter().check(t.host.SessionID, size, now)
}

// take counts a page of size bytes toward the turn and the session's hour, or
// says why it cannot go; giveBack uncounts it.
func (t *artifactTool) take(size int64, now time.Time) (giveBack func(), why string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if why := t.turnFull(); why != "" {
		return nil, why
	}
	undo, why := t.host.limiter().take(t.host.SessionID, size, now)
	if why != "" {
		return nil, why
	}
	t.sent++
	return func() {
		undo()
		t.mu.Lock()
		t.sent--
		t.mu.Unlock()
	}, ""
}

func (t *artifactTool) turnFull() string {
	if t.sent < ArtifactTurnMax {
		return ""
	}
	return fmt.Sprintf("bu turda en çok %d artifact sürümü yayınlanabilir", ArtifactTurnMax)
}

// ShownInput implements ShownInputTool: the title as it is published, the
// action, the id and the path as the model gave them, and of the page only its
// size. Arguments over the byte bound or that are not an object show as {}.
func (t *artifactTool) ShownInput(input json.RawMessage) json.RawMessage {
	empty := json.RawMessage(`{}`)
	if len(input) > ArtifactInputMaxBytes {
		return empty
	}
	var in map[string]json.RawMessage
	if json.Unmarshal(input, &in) != nil {
		return empty
	}
	// A field longer than it may be is left out: the page may be in the wrong
	// one.
	field := func(key string, max int) string {
		var s string
		if json.Unmarshal(in[key], &s) != nil || len(s) > max {
			return ""
		}
		return s
	}
	shown := struct {
		Action     string `json:"action,omitempty"`
		Title      string `json:"title,omitempty"`
		ArtifactID string `json:"artifact_id,omitempty"`
		Path       string `json:"path,omitempty"`
		Bytes      int    `json:"bytes,omitempty"`
	}{
		Action: field("action", artifactIDMaxBytes), Title: NoticeShownText(field("title", NoticeInputMaxBytes), ArtifactTitleMaxChars),
		ArtifactID: field("artifact_id", artifactIDMaxBytes), Path: field("path", artifactPathMaxBytes), Bytes: len(field("html", ArtifactInputMaxBytes)),
	}
	data, err := json.Marshal(shown)
	if err != nil {
		return empty
	}
	return data
}

// ArtifactFileName is the name a version of an artifact titled title is stored
// and saved under.
func ArtifactFileName(title string) string {
	if title = strings.TrimSpace(title); title == "" {
		title = "artifact"
	}
	name := SentFileName(title)
	if ext := filepath.Ext(name); strings.EqualFold(ext, ".html") || strings.EqualFold(ext, ".htm") {
		name = strings.TrimSuffix(name, ext)
	}
	// Dots at its ends or together would not outlive the store's own name
	// rules, and the extension would go with them.
	name = strings.Trim(name, ". ")
	for strings.Contains(name, "..") {
		name = strings.ReplaceAll(name, "..", "_")
	}
	if name == "" {
		name = "artifact"
	}
	return name + ".html"
}

func newArtifactPublicationID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("uar_%x", time.Now().UnixNano())
	}
	return "uar_" + hex.EncodeToString(b[:])
}
