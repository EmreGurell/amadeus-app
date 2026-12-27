package tools

import (
	"container/list"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// SendFileToUser (H7.3c-1): the model hands the person finished files - a
// report, an image - inside the chat, without ending its turn. The files are
// copied into the gateway's attachment store and named by a stream event of
// the chat (user_file) its journal keeps; drawing the card is the clients'.
//
// Registered only in the gateway's main chat and its sub-agents' queued turns
// (engine.Request.Files), like NotifyUser.
//
// Sending is a read whose content leaves the machine's working tree, so it
// goes through Read's gate and is never looser than it: the path limits of
// the Workdir (PathAccessTarget, secret paths, the harness's own stores), the
// person's Read and ReadMediaFile rules (FileHost.CheckRead), and on top of
// them
//   - never, whoever would approve it: environment files (.env, .env.*; not
//     the templates), directories, devices, sockets and FIFOs, empty files,
//     files over SendFileMaxBytes, types the attachment store does not take;
//   - a card every time (FileHost.Confirm, once-only, in every approval mode)
//     for a file outside the working directory, a folder the session may
//     already read included, for one a Read ask rule covers, for one whose name
//     or a directory of it inside the working directory looks like a secret's
//     (sendSecretNames), and for one that starts with a private key
//     (privateKeyHeader). One card a call, naming each such file's full path;
//     a second one only for a key found after the first, in a file it did not
//     call secret (sendKeyCard). With nobody to ask, the call is refused and
//     the turn goes on.
//
// The tool opens the card itself, as the goal tools do: a call over a bound or
// with a file that cannot go must not ask.
//
// Symbolic links (fix round 2, finding 1): a path whose last part is one is
// never sent, and where it points is not looked at. Links among its
// directories are followed first (sendPath), and every check, the card and
// the opening are of the real path that gives. The path must still give it
// when the file is opened, after the card included; else nothing goes.
//
// A path that needs the card by its name is not looked at before the answer
// (fix round 1, finding 1): the refusal with nobody to ask is the same whether
// the file is there or not, and with a person the card opens for either, its
// size unknown. Every other path is one Read would give freely and is checked
// before the card.
//
// Each file is opened once (openBeneath) and read once, into a snapshot of the
// store's own, at most SendFileMaxBytes (fix round 1, finding 2). Its type, its
// size and what is sent are the snapshot's, so writing over the file or
// pointing its path elsewhere afterwards changes nothing.
//
// Until the delivery is published everything is taken back however the call
// ends - an error, a panic, the turn cancelled (fix round 2, finding 4): the
// stored copies are released and the bounds are given back.
//
// A call sends all of its files or none, and the number is bounded:
// SendFileCallMax a call, SendFileTurnMax a turn, SendFileHourMax files and
// SendFileHourBytes in the last hour of a session (in memory, like the
// notices': a restart starts them over).

// SendFileToUser limits.
const (
	SendFileCallMax         = 5
	SendFileTurnMax         = 10
	SendFileHourMax         = 30
	SendFileHourBytes       = 100 << 20
	SendFileMaxBytes        = 20 << 20
	SendFileCaptionMaxChars = 200
	SendFileNameMaxChars    = 120
	// SendFileInputMaxBytes bounds a call's raw arguments, checked before
	// they are decoded.
	SendFileInputMaxBytes = 32 << 10
	// SendFileSessionsMax bounds the sessions the limiter keeps; while that
	// many have sent in the last hour, a session that has not sends nothing.
	// Failing closed at 1024 live sessions an hour is deliberate: the gateway
	// is local and one person's, and letting a kept session go would start
	// its hour over.
	SendFileSessionsMax = 1024
)

// sendSecretNames are the names that look like they hold a secret (H7.3c-1 fix
// 1): reading such a file in the working directory is free, but sending it, or
// anything in a directory of such a name (fix 2), opens a card every time.
// Lower case, filepath.Match patterns of the whole name. With
// sendSecretExtensions the only list of them; environment files are not on it,
// they never go (EnvFileName).
var sendSecretNames = []string{
	"credentials*", "secrets", "secrets.*", "secret.*", "token*.json", "service-account*.json",
	"id_rsa*", "id_ed25519*", "id_ecdsa*", ".npmrc", ".netrc", ".pypirc",
	".ssh", ".aws", ".gnupg", ".kube",
}

// sendSecretExtensions are such names' extensions. One counts after any dot of
// the name, not only the last (key.pem.txt, server.key.bak).
var sendSecretExtensions = []string{"pem", "key", "p12", "pfx", "keystore", "jks", "kdbx"}

// privateKeyHeader is the first line of a PEM private key, looked for in the
// first privateKeyHead bytes of what is sent.
var privateKeyHeader = regexp.MustCompile(`-----BEGIN[^\r\n]*PRIVATE KEY-----`)

const privateKeyHead = 4 << 10

// sendSecretName reports whether the file or directory name is one of
// sendSecretNames or has one of sendSecretExtensions, letter case folded;
// trailing blanks and dots are trimmed, as EnvFileName's.
func sendSecretName(name string) bool {
	name = strings.TrimRight(name, " .")
	// Upper first: a letter whose capital is another's (U+017F, U+212A) folds
	// to that one, as the file systems that fold case do.
	name = strings.ToLower(strings.ToUpper(name))
	for _, pattern := range sendSecretNames {
		if ok, _ := filepath.Match(pattern, name); ok {
			return true
		}
	}
	for _, part := range strings.Split(name, ".")[1:] {
		if slices.Contains(sendSecretExtensions, strings.TrimSpace(part)) {
			return true
		}
	}
	return false
}

// SentFile is one file as it was stored and is published.
type SentFile struct {
	AttachmentID string
	Name         string
	MIME         string
	Size         int64
}

// DeliveredFile is one file of a call as FileHost.Delivered is asked about it:
// its name, and what was read of it. Body is nil for a file not looked at yet
// (it waits for a card): the answer is then by its name, and asked again once
// it is read.
type DeliveredFile struct {
	Name string
	Size int64
	Body io.ReaderAt
}

// FileDelivery is one call's files as they are published: its id, the files,
// the masked one-line caption (empty when none), and when they were sent.
type FileDelivery struct {
	ID      string
	Files   []SentFile
	Caption string
	At      time.Time
}

// ReadVerdict is what the person's rules and the path policy say of reading a
// path, what was learnt by looking at the path kept apart from what its name
// alone says.
type ReadVerdict struct {
	// By name: Denied is the answer of a deny rule, Ask the reason of an ask
	// rule ("" when there is none).
	Denied *Result
	Ask    string
	// By looking: Blocked is the path policy's refusal, Found the reason to
	// ask that what the path points to gives.
	Blocked *Result
	Found   string
}

// FileHost is what one session's SendFileToUser works through.
type FileHost struct {
	// SessionID is the chat the files belong to (the limiter's key).
	SessionID string
	// Limiter is the gateway's, shared by every turn of every chat; nil gives
	// the host a limiter of its own (a test).
	Limiter *FileLimiter
	// Person: a person reads the turn. The engine binds Confirm only then.
	Person bool
	// Snapshot gives an empty private file to read a file into; closing it is
	// all it takes to be rid of it.
	Snapshot func() (*os.File, error)
	// Classify says why a file of this name and content is not a type that
	// can be sent; nil when it can.
	Classify func(name string, f *os.File) error
	// Store copies body into the attachment store as a file bound to the
	// chat, under the same type rules; Release takes such copies back.
	Store   func(name string, body io.Reader) (SentFile, error)
	Release func(ids []string)
	// Publish sends the delivery to the turn's stream (and so its journal);
	// an error means nobody got it. Nil refuses every call.
	Publish func(ctx context.Context, d FileDelivery) error
	// Sent is how many files the turn sent before this tool was built
	// (NoticeHost.Sent).
	Sent int
	// Delivered says whether the turn sent these very files under this caption
	// before this tool was built, and as what: such a call is answered as sent.
	// Nothing is copied or published for it and it takes nothing of the bounds,
	// which is why it is asked before them (H7.3e-1a fix 1). Nil: no call is.
	Delivered func(caption string, files []DeliveredFile) ([]SentFile, bool)
	// Now is the clock; nil is time.Now.
	Now func() time.Time

	// CheckRead is what the person's rules say of reading path (the engine
	// binds it to the session's gate); with look false, by its name alone: the
	// path is not looked at and Blocked and Found are empty.
	CheckRead func(call Call, path string, look bool) ReadVerdict
	// Confirm opens the once-only card and waits for the person (the engine
	// binds it to the session's gate); nil where nobody can be asked.
	Confirm func(ctx context.Context, call Call, summary string) (bool, string)

	once sync.Once
	own  *FileLimiter
}

func (h *FileHost) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *FileHost) limiter() *FileLimiter {
	if h.Limiter != nil {
		return h.Limiter
	}
	h.once.Do(func() { h.own = &FileLimiter{} })
	return h.own
}

// FileLimiter keeps, per session, the files sent in the last hour: their
// number (SendFileHourMax) and bytes (SendFileHourBytes). Its zero value is
// ready. Sessions are listed in the order of their last call, at most
// SendFileSessionsMax of them, and forgotten an hour after it (as
// NoticeLimiter's).
type FileLimiter struct {
	mu       sync.Mutex
	sessions map[string]*list.Element // of *fileSession, in order
	order    list.List                // oldest last call first
}

// fileSession is one session's calls of the last hour, oldest first.
type fileSession struct {
	id   string
	sent []*fileBatch
}

type fileBatch struct {
	at    time.Time
	files int
	bytes int64
}

// hourRule is what a session is held to in an hour - how many, how many bytes
// - and the words of a refusal: full when no more sessions are kept, many (the
// number so far, the bound), large (the bytes so far, the bound in MB).
type hourRule struct {
	count             int
	bytes             int64
	full, many, large string
}

var sendFileHour = hourRule{
	count: SendFileHourMax, bytes: SendFileHourBytes,
	full:  "dosya şu an gönderilemiyor (çok sayıda sohbet etkin); dosyanın yolunu yanıtında yaz",
	many:  "bu sohbette son bir saatte %d dosya gönderildi (tavan %d); sonra yeniden dene",
	large: "bu sohbette son bir saatte gönderilen dosyalar %s; bununla %d MB tavanı aşılıyor",
}

// check says why files more files of bytes bytes cannot be sent by sessionID
// at now; "" when they can.
func (l *FileLimiter) check(sessionID string, files int, bytes int64, now time.Time) string {
	return l.checkRule(&sendFileHour, sessionID, files, bytes, now)
}

func (l *FileLimiter) checkRule(rule *hourRule, sessionID string, files int, bytes int64, now time.Time) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.checkLocked(rule, sessionID, files, bytes, now)
}

func (l *FileLimiter) checkLocked(rule *hourRule, sessionID string, files int, bytes int64, now time.Time) string {
	for e := l.order.Front(); e != nil; e = l.order.Front() {
		s := e.Value.(*fileSession)
		if n := len(s.sent); n > 0 && now.Before(s.sent[n-1].at.Add(time.Hour)) {
			break
		}
		l.order.Remove(e)
		delete(l.sessions, s.id)
	}
	e := l.sessions[sessionID]
	if e == nil {
		// Those whose hour is over went above; letting one go before that
		// would start its hour over.
		if len(l.sessions) >= SendFileSessionsMax {
			return rule.full
		}
		return ""
	}
	s := e.Value.(*fileSession)
	for len(s.sent) > 0 && !now.Before(s.sent[0].at.Add(time.Hour)) {
		s.sent = s.sent[1:]
	}
	count, total := 0, int64(0)
	for _, b := range s.sent {
		count, total = count+b.files, total+b.bytes
	}
	if count+files > rule.count {
		return fmt.Sprintf(rule.many, count, rule.count)
	}
	if total+bytes > rule.bytes {
		return fmt.Sprintf(rule.large, FileSizeText(total), rule.bytes>>20)
	}
	return ""
}

// take records the files, or says why they cannot be sent ("" when they were
// recorded). undo takes the record back (the files did not go after all).
func (l *FileLimiter) take(sessionID string, files int, bytes int64, now time.Time) (undo func(), why string) {
	return l.takeRule(&sendFileHour, sessionID, files, bytes, now)
}

func (l *FileLimiter) takeRule(rule *hourRule, sessionID string, files int, bytes int64, now time.Time) (undo func(), why string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if why := l.checkLocked(rule, sessionID, files, bytes, now); why != "" {
		return nil, why
	}
	if l.sessions == nil {
		l.sessions = map[string]*list.Element{}
	}
	e := l.sessions[sessionID]
	if e == nil {
		e = l.order.PushBack(&fileSession{id: sessionID})
		l.sessions[sessionID] = e
	} else {
		l.order.MoveToBack(e)
	}
	s, b := e.Value.(*fileSession), &fileBatch{at: now, files: files, bytes: bytes}
	s.sent = append(slices.DeleteFunc(s.sent, func(b *fileBatch) bool { return b.files == 0 }), b)
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		// Emptied, not removed, so the list keeps its order; the session's
		// next call drops it.
		b.files, b.bytes = 0, 0
	}, ""
}

// size is how many sessions the limiter keeps (tests).
func (l *FileLimiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.sessions)
}

// fileGate is how a file of the person's leaves for the chat: the checks, the
// cards and the one reading described at the top of this file. SendFileToUser
// and Artifact (its path) both go through it. Of host it uses Snapshot,
// Classify, CheckRead and Confirm.
type fileGate struct {
	wd   *Workdir
	host *FileHost
	// max is the largest file; a private key is looked for in the first
	// keyHead bytes.
	max, keyHead int64
	// afterCheck and afterOpen, set by tests, run on a file's resolved path
	// between its checks and its opening, and right after its opening.
	afterCheck, afterOpen func(real string)
}

type sendFileTool struct {
	fileGate
	// mu guards sent, this turn's count (the bridge may get two calls at
	// once): the tool is built once per turn. Not held while a card is open.
	mu   sync.Mutex
	sent int
}

// NewSendFileToUser builds the SendFileToUser tool on host for one turn (the
// turn's count is the tool's own), reading through wd. A nil host (or one
// without Publish) refuses every call; the definition is the same either way.
func NewSendFileToUser(wd *Workdir, host *FileHost) Tool {
	t := &sendFileTool{fileGate: fileGate{wd: wd, host: host, max: SendFileMaxBytes, keyHead: privateKeyHead}}
	if host != nil {
		t.sent = host.Sent
	}
	return t
}

func (t *sendFileTool) Name() string { return ToolSendFileToUser }

// ReadOnly implements ReadOnlyTool: it changes no file and no stored state of
// the session; it reads files and shows them to the person. Where a card is
// needed the tool opens it itself. Not parallel-safe: files keep the order the
// model sent them in, and two cards would be open at once.
func (t *sendFileTool) ReadOnly() bool { return true }

func (t *sendFileTool) Schema() Schema {
	return Schema{
		Name: ToolSendFileToUser,
		Description: "Hand the user finished files inside the chat: a report, an image, a generated document they can open and save. It does not " +
			"end your turn. Send the result of the work, not source files in bulk, unless the user asked for them. Paths are relative to the " +
			"working directory or absolute; a symbolic link is refused, give the file's real path. A file outside the working directory, or one " +
			"that looks like a secret by its name, its folder or its content (credentials, keys, tokens), asks the user every time. Images (PNG, JPEG, GIF, WebP), audio (MP3, M4A, WAV, AAC, FLAC, OGG), video (MP4, MOV, WebM), PDF and UTF-8 text or code files, at most 20 MB each, 5 per call and 10 per " +
			"turn. Environment files (.env) and private SSH keys cannot be sent. " +
			"If one path is refused, none of the files is sent.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "paths": {"type": "array", "minItems": 1, "maxItems": 5, "items": {"type": "string", "minLength": 1}, "description": "The files to send, 1 to 5 paths."},
    "caption": {"type": "string", "maxLength": 200, "description": "Optional one-line note shown with the files, at most 200 characters."}
  },
  "required": ["paths"],
  "additionalProperties": false
}`),
	}
}

func (t *sendFileTool) Execute(ctx context.Context, input json.RawMessage) Result {
	h := t.host
	if t.wd == nil || h == nil || h.Publish == nil || h.Store == nil || h.Classify == nil || h.Snapshot == nil {
		return Fail(ClassDenied, "bu oturumda kullanıcıya dosya gönderilemiyor; dosyanın yolunu yanıtında yaz")
	}
	if len(input) > SendFileInputMaxBytes {
		return Fail(ClassInvalidInput, "girdi en çok %d bayt olabilir (%d verildi)", SendFileInputMaxBytes, len(input))
	}
	var in struct {
		Paths   []string `json:"paths"`
		Caption string   `json:"caption"`
	}
	if err := strictDecode(input, &in); err != nil {
		return Fail(ClassInvalidInput, "%v", err)
	}
	if len(in.Paths) == 0 || len(in.Paths) > SendFileCallMax {
		return Fail(ClassInvalidInput, "paths 1..%d yol içermeli (%d verildi)", SendFileCallMax, len(in.Paths))
	}
	if n := utf8.RuneCountInString(noticeLine(noticeClean(in.Caption))); n > SendFileCaptionMaxChars {
		return Fail(ClassInvalidInput, "caption en çok %d karakter olabilir (%d verildi); kısalt, kırpılmaz", SendFileCaptionMaxChars, n)
	}
	caption := NoticeShownText(in.Caption, SendFileCaptionMaxChars)

	call := Call{ID: ToolCallID(ctx), Name: ToolSendFileToUser, Input: t.ShownInput(input)}
	files, total, refused := t.gather(ctx, call, in.Paths, "", caption, func(files []*sendingFile, size int64) *Result {
		if _, again := t.delivered(caption, files); again {
			return nil
		}
		if why := t.over(len(files), size, h.now()); why != "" {
			res := Fail(ClassDenied, "dosya gönderilmedi: %s", why)
			return &res
		}
		return nil
	})
	if refused != nil {
		return *refused
	}
	defer closeSnapshots(files)
	if sent, again := t.delivered(caption, files); again {
		return filesSent(sent)
	}

	// Counted before the copy, atomically: another call cannot pass the bound
	// together with this one. Given back when the files do not go.
	now := h.now()
	giveBack, why := t.take(len(files), total, now)
	if why != "" {
		return Fail(ClassDenied, "dosya gönderilmedi: %s", why)
	}
	d := FileDelivery{ID: newFileDeliveryID(), Caption: caption, At: now}
	published := false
	defer func() {
		// Whatever ended the call, a panic included.
		if published {
			return
		}
		giveBack()
		if ids := deliveryIDs(d); len(ids) > 0 && h.Release != nil {
			h.Release(ids)
		}
	}()
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return sendCancelled(err)
		}
		sent, err := h.Store(f.name, contextReader{ctx, io.NewSectionReader(f.snap, 0, f.size)})
		if sent.AttachmentID != "" {
			d.Files = append(d.Files, sent)
		}
		if err == nil && sent.Size != f.size {
			err = errors.New("dosya eksik kopyalandı")
		}
		if err != nil {
			return Fail(ClassDenied, "%s gönderilemedi: %v; hiçbir dosya gönderilmedi", f.path, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return sendCancelled(err)
	}
	if err := h.Publish(context.WithoutCancel(ctx), d); err != nil {
		return Fail(ClassDenied, "dosya iletilemedi: %v", err)
	}
	published = true
	return filesSent(d.Files)
}

// delivered asks the host whether the turn sent files already (Delivered).
func (t *sendFileTool) delivered(caption string, files []*sendingFile) ([]SentFile, bool) {
	if t.host.Delivered == nil {
		return nil, false
	}
	asked := make([]DeliveredFile, len(files))
	for i, f := range files {
		asked[i] = DeliveredFile{Name: f.name, Size: f.size}
		if f.snap != nil {
			asked[i].Body = f.snap
		}
	}
	return t.host.Delivered(caption, asked)
}

// filesSent is the result of a call whose files the person has.
func filesSent(files []SentFile) Result {
	type resultFile struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	out := struct {
		Delivered bool         `json:"delivered"`
		Files     []resultFile `json:"files"`
	}{Delivered: true}
	for _, f := range files {
		out.Files = append(out.Files, resultFile{Name: f.Name, Size: f.Size})
	}
	data, err := json.Marshal(out)
	if err != nil {
		return Ok(`{"delivered":true}`)
	}
	return Ok(string(data))
}

// gather checks and reads every path of a call, opening the cards that takes:
// the files with their snapshots, which the caller closes, and their bytes
// together; or the result to answer with, nothing left open. lead starts a
// card's text, caption ends it. over refuses the files, size bytes of them read
// so far, when they are past the tool's bounds; it is asked before each card.
func (t *fileGate) gather(ctx context.Context, call Call, paths []string, lead, caption string, over func(files []*sendingFile, size int64) *Result) (files []*sendingFile, total int64, refused *Result) {
	h := t.host
	gathered := false
	defer func() {
		// A refusal or a panic.
		if !gathered {
			closeSnapshots(files)
		}
	}()
	refuse := func(r Result) ([]*sendingFile, int64, *Result) { return files, 0, &r }
	// By name first, every path of the call: no file is looked at when one of
	// them needs a person and there is none.
	for _, path := range paths {
		f, refused := t.check(call, path)
		if refused != nil {
			return files, 0, refused
		}
		for _, other := range files {
			if pathsEqual(other.real, f.real) {
				return refuse(sentTwice(path))
			}
		}
		files = append(files, f)
	}
	load := func(asked bool) *Result {
		for i, f := range files {
			if f.asks != asked {
				continue
			}
			if refused := t.load(ctx, call, f); refused != nil {
				return refused
			}
			total += f.size
			for j, other := range files {
				if j != i && other.info != nil && os.SameFile(other.info, f.info) {
					res := sentTwice(f.path)
					return &res
				}
			}
		}
		return nil
	}
	if refused := load(false); refused != nil {
		return files, 0, refused
	}

	// The bounds before the card, with the sizes known by then: a call that
	// cannot go asks nothing.
	if refused := over(files, total); refused != nil {
		return files, 0, refused
	}
	if summary := sendFileCard(files, caption); summary != "" {
		if h.Confirm == nil {
			return refuse(noOneToAsk(files))
		}
		if ok, why := h.Confirm(ctx, call, lead+summary); !ok {
			return refuse(sendRefused(why))
		}
	}
	if err := ctx.Err(); err != nil {
		return refuse(sendCancelled(err))
	}
	if refused := load(true); refused != nil {
		return files, 0, refused
	}
	if summary := sendKeyCard(files, caption); summary != "" {
		if refused := over(files, total); refused != nil {
			return files, 0, refused
		}
		// load refused such a file already where there is nobody to ask.
		if ok, why := h.Confirm(ctx, call, lead+summary); !ok {
			return refuse(sendRefused(why))
		}
	}
	gathered = true
	return files, total, nil
}

func closeSnapshots(files []*sendingFile) {
	for _, f := range files {
		if f.snap != nil {
			f.snap.Close()
		}
	}
}

// over says why n more files of size bytes are too many now ("" when not).
func (t *sendFileTool) over(n int, size int64, now time.Time) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if why := t.turnFull(n); why != "" {
		return why
	}
	return t.host.limiter().check(t.host.SessionID, n, size, now)
}

// take counts n files of size bytes toward the turn and the session's hour,
// or says why they cannot go; giveBack uncounts them.
func (t *sendFileTool) take(n int, size int64, now time.Time) (giveBack func(), why string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if why := t.turnFull(n); why != "" {
		return nil, why
	}
	undo, why := t.host.limiter().take(t.host.SessionID, n, size, now)
	if why != "" {
		return nil, why
	}
	t.sent += n
	return func() {
		undo()
		t.mu.Lock()
		t.sent -= n
		t.mu.Unlock()
	}, ""
}

func (t *sendFileTool) turnFull(n int) string {
	if t.sent+n <= SendFileTurnMax {
		return ""
	}
	return fmt.Sprintf("bu turda en çok %d dosya gönderilebilir (%d gönderildi); geri kalanının yolunu yanıtında yaz", SendFileTurnMax, t.sent)
}

// sendingFile is one file of a call.
type sendingFile struct {
	path   string // as the model gave it
	joined string // absolute and cleaned, not resolved
	real   string // what joined gives (sendPath): what is checked, shown and opened
	name   string // as the person will see it
	// Why it needs the card: outside the session's working directory, the
	// reason of a Read ask rule, a name that looks like a secret's, a private
	// key in it (known once it is read).
	outside bool
	rule    string
	secret  bool
	key     bool
	// asks: one of those holds by the name alone (check), so the file is not
	// looked at before the card's answer.
	asks bool

	// Set by load.
	info os.FileInfo // of the file when it was opened
	snap *os.File    // what was read of it
	size int64       // snap's
}

func (f *sendingFile) needsCard() bool { return f.outside || f.secret || f.key || f.rule != "" }

// reasons are the card's words on f besides being outside.
func (f *sendingFile) reasons() string {
	var parts []string
	if f.secret {
		parts = append(parts, "gizli bilgi içerebilecek dosya")
	}
	if f.key {
		parts = append(parts, "dosya özel anahtar içeriyor")
	}
	if f.rule != "" {
		parts = append(parts, f.rule)
	}
	return strings.Join(parts, "; ")
}

var (
	errSendChanged    = errors.New("yol denetlenirken değişti; yeniden dene")
	errSendLink       = errors.New("sembolik bağlantı gönderilemez, gerçek yolu ver")
	errSendDirectory  = errors.New("bir dizin, dosya değil")
	errSendNotRegular = errors.New("düzenli bir dosya değil")
)

// sendPath is the real path of joined: its directory resolved, the last part
// as it is. The file itself is not looked at, whether it is there or not.
func sendPath(joined string) (string, error) {
	dir, err := ResolvePathForCreate(filepath.Dir(joined))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.Base(joined)), nil
}

// secretPath reports whether a name on path looks like a secret's: the file's,
// or a directory's below the working directory (above it, and outside, only
// the file's counts).
func (t *fileGate) secretPath(path string) bool {
	parts := pathParts(path)
	below := parts[len(parts)-1:]
	if pathWithinRoot(t.wd.root, path) {
		below = parts[len(pathParts(t.wd.root)):]
	} else if n := aliasRootLength(t.wd.root, filepath.Dir(path)); n > 0 {
		below = parts[len(pathParts(path[:n])):]
	}
	return slices.ContainsFunc(below, sendSecretName)
}

// pathParts are the parts of a path, the file system's root an empty one.
func pathParts(path string) []string {
	sep := string(filepath.Separator)
	return strings.Split(strings.TrimSuffix(filepath.Clean(path), sep), sep)
}

// check is what can be said of path without looking at the file: the refusals,
// and whether it needs the card. It goes by the path as given and by its real
// path (sendPath), whichever is stricter; with nobody to ask, what the given
// name needs is refused before its directories are resolved.
func (t *fileGate) check(call Call, path string) (*sendingFile, *Result) {
	refuse := func(r Result) (*sendingFile, *Result) { return nil, &r }
	if strings.TrimSpace(path) == "" || strings.ContainsRune(path, 0) {
		return refuse(Fail(ClassInvalidInput, "paths boş ya da geçersiz bir yol içeriyor"))
	}
	joined, err := t.wd.join(path)
	if err != nil {
		return refuse(Fail(ClassInvalidInput, "%v", err))
	}
	f := &sendingFile{path: path, joined: joined, name: SentFileName(filepath.Base(joined))}
	if envPath(joined) || EnvFileName(f.name) {
		return refuse(envRefusal(path))
	}
	if err := t.wd.checkSecretPath(joined, joined); err != nil {
		return refuse(resolveFailure(path, err))
	}
	// The directory's spelling decides outside, so the file itself is not
	// resolved for it; the root itself is a directory, whichever it counts as.
	f.outside = !pathWithinRoot(t.wd.root, joined) && !aliasWithinRoot(t.wd.root, filepath.Dir(joined))
	f.secret = t.secretPath(joined) || sendSecretName(f.name)
	if t.host.CheckRead != nil {
		v := t.host.CheckRead(call, path, false)
		if v.Denied != nil {
			return nil, v.Denied
		}
		f.rule = v.Ask
	}
	if f.needsCard() && t.host.Confirm == nil {
		return refuse(noOneToAsk([]*sendingFile{f}))
	}

	if f.real, err = sendPath(joined); err != nil {
		if os.IsNotExist(err) {
			return refuse(Fail(ClassNotFound, "%s bulunamadı", path))
		}
		return refuse(Fail(ClassDenied, "%s: yol çözülemedi", path))
	}
	if err := t.wd.checkSecretPath(joined, f.real); err != nil {
		return refuse(resolveFailure(path, err))
	}
	f.outside = f.outside || !t.wd.contains(f.real)
	f.secret = f.secret || t.secretPath(f.real)
	f.asks = f.needsCard()
	if f.asks && t.host.Confirm == nil {
		return refuse(noOneToAsk([]*sendingFile{f}))
	}
	if f.outside {
		// A folder Read would refuse without a card is refused without one
		// here too.
		if dir := filepath.Dir(f.real); !t.wd.readablePath(dir, dir) {
			root, err := deriveFolderRoot(dir)
			if err == nil {
				err = t.wd.validateAccessRoot(root)
			}
			if err != nil {
				return refuse(FailWithCode(CodeApprovalDenied, ClassDenied, "%s: %v", path, err))
			}
		}
	}
	return f, nil
}

// accessRoot is Read's own path policy on f: its refusal, or the folder a Read
// card would be about ("" when the session may already read f).
func (t *fileGate) accessRoot(call Call, f *sendingFile) (string, *Result) {
	input, err := json.Marshal(map[string]string{"path": f.real})
	if err != nil {
		res := Fail(ClassInvalidInput, "%v", err)
		return "", &res
	}
	root, _, err := t.wd.PathAccessTarget(Call{ID: call.ID, Name: ToolRead, Input: input})
	switch {
	case err == nil:
		return root, nil
	case errors.Is(err, ErrSecretPath):
		res := resolveFailure(f.path, err)
		return "", &res
	}
	res := FailWithCode(CodeApprovalDenied, ClassDenied, "%s: %v", f.path, err)
	return "", &res
}

// load looks at f, one check let through: the path must still give the real
// path that was checked (and, for a file the person was asked about, shown to
// them: it runs after their answer), and be no link itself. It checks that
// path as Read would, opens it and reads it into a snapshot.
func (t *fileGate) load(ctx context.Context, call Call, f *sendingFile) *Result {
	refuse := func(r Result) *Result { return &r }
	path, joined, real := f.path, f.joined, f.real
	if err := ctx.Err(); err != nil {
		return refuse(sendCancelled(err))
	}
	if again, err := sendPath(joined); err != nil || again != real {
		return refuse(Fail(ClassInvalidInput, "%s: %v", path, errSendChanged))
	}
	switch at, err := os.Lstat(real); {
	case missingPath(err) && f.outside:
		return refuse(Fail(ClassNotFound, "%s bulunamadı", path))
	case missingPath(err):
		return refuse(t.wd.notFoundWithSuggestions(path))
	case err != nil:
		return refuse(Fail(ClassDenied, "%s açılamadı", path))
	case at.Mode()&os.ModeSymlink != 0:
		return refuse(Fail(ClassInvalidInput, "%s: %v", path, errSendLink))
	case at.IsDir():
		return refuse(Fail(ClassInvalidInput, "%s: %v", path, errSendDirectory))
	}
	if t.host.CheckRead != nil {
		v := t.host.CheckRead(call, real, true)
		if v.Denied != nil {
			return v.Denied
		}
		if v.Blocked != nil {
			return v.Blocked
		}
		if f.rule == "" {
			f.rule = v.Found
		}
	}
	accessRoot, refused := t.accessRoot(call, f)
	if refused != nil {
		return refused
	}
	base, err := t.sendRoot(real, accessRoot)
	if err != nil {
		return refuse(resolveFailure(path, err))
	}
	if t.afterCheck != nil {
		t.afterCheck(real)
	}
	file, info, err := openBeneath(base, real)
	if err != nil {
		if os.IsNotExist(err) {
			return refuse(Fail(ClassNotFound, "%s bulunamadı", path))
		}
		if errors.Is(err, errSendChanged) || errors.Is(err, errSendLink) || errors.Is(err, errSendDirectory) || errors.Is(err, errSendNotRegular) {
			return refuse(Fail(ClassInvalidInput, "%s: %v", path, err))
		}
		return refuse(Fail(ClassDenied, "%s açılamadı", path))
	}
	defer file.Close()
	f.info = info
	if t.afterOpen != nil {
		t.afterOpen(real)
	}
	// The checks above were about names; the open file is still what they
	// name, or it does not go.
	if again, err := sendPath(joined); err != nil || again != real {
		return refuse(Fail(ClassInvalidInput, "%s: %v", path, errSendChanged))
	}
	if at, err := os.Lstat(real); err != nil || !os.SameFile(at, info) {
		return refuse(Fail(ClassInvalidInput, "%s: %v", path, errSendChanged))
	}
	if err := t.wd.checkSecretPath(joined, real); err != nil {
		return refuse(resolveFailure(path, err))
	}
	if info.Size() > t.max {
		return refuse(Fail(ClassInvalidInput, "%s %s; en çok %d MB'lık dosya gönderilebilir", path, FileSizeText(info.Size()), t.max>>20))
	}
	if refused := t.read(ctx, f, file); refused != nil {
		return refused
	}
	// Known only now: what is in it, or the protected paths' reason.
	if f.needsCard() && t.host.Confirm == nil {
		return refuse(noOneToAsk([]*sendingFile{f}))
	}
	return nil
}

// contextReader is r until ctx is done.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// read reads file, f's open file, into a snapshot - once, and no more than
// the gate's max whatever its size says - and checks what was read.
func (t *fileGate) read(ctx context.Context, f *sendingFile, file *os.File) *Result {
	refuse := func(r Result) *Result { return &r }
	snap, err := t.host.Snapshot()
	if err != nil {
		return refuse(Fail(ClassDenied, "%s gönderilemedi: geçici kopya açılamadı", f.path))
	}
	f.snap = snap // gather or its caller closes it
	if f.size, err = io.Copy(snap, contextReader{ctx, io.LimitReader(file, t.max+1)}); err != nil {
		if ctx.Err() != nil {
			return refuse(sendCancelled(ctx.Err()))
		}
		return refuse(Fail(ClassDenied, "%s okunamadı", f.path))
	}
	switch {
	case f.size > t.max:
		return refuse(Fail(ClassInvalidInput, "%s okunurken büyüdü; en çok %d MB'lık dosya gönderilebilir", f.path, t.max>>20))
	case f.size == 0:
		return refuse(Fail(ClassInvalidInput, "%s boş bir dosya; gönderilmez", f.path))
	}
	// A file written to during the reading may be half old, half new. Best
	// effort (a writer can put the time back); the bytes checked are the bytes
	// sent either way.
	if now, err := file.Stat(); err != nil || now.Size() != f.size || !now.ModTime().Equal(f.info.ModTime()) {
		return refuse(Fail(ClassInvalidInput, "%s okunurken değişti; yeniden dene", f.path))
	}
	if _, err := snap.Seek(0, io.SeekStart); err != nil {
		return refuse(Fail(ClassDenied, "%s okunamadı", f.path))
	}
	if err := t.host.Classify(f.name, snap); err != nil {
		return refuse(Fail(ClassInvalidInput, "%s: bu tür gönderilemez (%v)", f.path, err))
	}
	head := make([]byte, min(f.size, t.keyHead))
	n, err := snap.ReadAt(head, 0)
	if err != nil && err != io.EOF {
		return refuse(Fail(ClassDenied, "%s okunamadı", f.path))
	}
	f.key = privateKeyHeader.Match(head[:n])
	return nil
}

// sendRoot is the directory real is opened beneath: the readable root holding
// it, or accessRoot, the folder a Read card would have been about.
func (t *fileGate) sendRoot(real, accessRoot string) (string, error) {
	if accessRoot != "" {
		if !pathWithinRoot(accessRoot, real) {
			return "", ErrOutsideWorkdir
		}
		return accessRoot, nil
	}
	if !t.wd.readablePath(real, real) {
		return "", ErrOutsideWorkdir
	}
	if t.wd.contains(real) {
		return t.wd.root, nil
	}
	t.wd.mu.RLock()
	defer t.wd.mu.RUnlock()
	for _, root := range t.wd.readOnlyRoots {
		if pathWithinRoot(root, real) {
			return root, nil
		}
	}
	for root := range t.wd.grants {
		if pathWithinRoot(root, real) {
			return root, nil
		}
	}
	return "", ErrOutsideWorkdir
}

// openBeneath opens real, a resolved path inside the directory base, without
// following a link on the way: each directory is opened from the one before
// it and must be the directory its name is, and the file must be a regular
// one. real's directories have no links among them, so one found here was put
// there after they were resolved (errSendChanged).
func openBeneath(base, real string) (*os.File, os.FileInfo, error) {
	parts := pathParts(real)[len(pathParts(base)):]
	if len(parts) == 0 {
		return nil, nil, errSendDirectory
	}
	dir, err := os.OpenRoot(base)
	if err != nil {
		return nil, nil, err
	}
	defer func() { dir.Close() }()
	for _, part := range parts[:len(parts)-1] {
		at, err := dir.Lstat(part)
		if err != nil {
			return nil, nil, err
		}
		if !at.IsDir() {
			return nil, nil, errSendChanged
		}
		next, err := dir.OpenRoot(part)
		if err != nil {
			return nil, nil, err
		}
		dir.Close()
		dir = next
		if opened, err := dir.Stat("."); err != nil || !os.SameFile(at, opened) {
			return nil, nil, errSendChanged
		}
	}
	name := parts[len(parts)-1]
	at, err := dir.Lstat(name)
	switch {
	case err != nil:
		return nil, nil, err
	case at.IsDir():
		return nil, nil, errSendDirectory
	case at.Mode()&os.ModeSymlink != 0:
		return nil, nil, errSendLink
	case !at.Mode().IsRegular():
		return nil, nil, errSendNotRegular
	}
	// os.Root opens with O_NOFOLLOW (O_NOFOLLOW_ANY on Windows); a link put
	// here since the Lstat it would then resolve itself, inside dir, and the
	// file that gives is not the one seen: refused below. O_NONBLOCK: a FIFO
	// put in its place does not hold the open.
	file, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(at, info) {
		file.Close()
		return nil, nil, errSendChanged
	}
	return file, info, nil
}

func sentTwice(path string) Result {
	return Fail(ClassInvalidInput, "%s bu çağrıda birden çok kez verildi; her dosyayı bir kez yaz", path)
}

func sendCancelled(err error) Result {
	return Fail(ClassDenied, "dosya gönderilmedi: %v", err)
}

// sendFileCard is the card's text: every file that needs the person's word,
// with its full real path, its size when it was looked at, and why; "" when
// none does.
func sendFileCard(files []*sendingFile, caption string) string {
	var outside, inside []string
	for _, f := range files {
		if !f.needsCard() {
			continue
		}
		size := "boyut bilinmiyor"
		if f.snap != nil {
			size = FileSizeText(f.size)
		}
		entry := shownPath(f.real) + " (" + size + ")"
		if why := f.reasons(); why != "" {
			entry += " [" + why + "]"
		}
		if f.outside {
			outside = append(outside, entry)
		} else {
			inside = append(inside, entry)
		}
	}
	var parts []string
	if len(outside) > 0 {
		parts = append(parts, "Çalışma dizini dışından dosya gönderilecek: "+strings.Join(outside, ", "))
	}
	if len(inside) > 0 {
		parts = append(parts, "Dosya gönderilecek: "+strings.Join(inside, ", "))
	}
	if len(parts) == 0 {
		return ""
	}
	if caption != "" {
		parts = append(parts, "Not: "+caption)
	}
	return strings.Join(parts, "; ")
}

// sendKeyCard is the second card's text: the files found to hold a private key
// once the person had answered a card that did not say they may hold a secret;
// "" when there is none.
func sendKeyCard(files []*sendingFile, caption string) string {
	var unsaid []*sendingFile
	for _, f := range files {
		// asks: read after the first card. The rest showed their key on it.
		if f.asks && f.key && !f.secret {
			only := *f
			only.rule = ""
			unsaid = append(unsaid, &only)
		}
	}
	return sendFileCard(unsaid, caption)
}

func sendRefused(why string) Result {
	if why == "" {
		why = ClassDenied + ": kullanıcı onaylamadı"
	}
	return Result{Output: why + "; hiçbir dosya gönderilmedi", IsError: true, Code: CodeApprovalDenied}
}

// shownPath is a path as a card shows it: quoted when a character in it would
// not show or would change how the line reads.
func shownPath(path string) string {
	for _, r := range path {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || noticeSpaceControl(r) || r == utf8.RuneError {
			return strconv.QuoteToASCII(path)
		}
	}
	return path
}

func noOneToAsk(files []*sendingFile) Result {
	for _, f := range files {
		if f.outside {
			return FailWithCode(CodeApprovalDenied, ClassDenied, "%s çalışma dizininin dışında; göndermek için kullanıcının onayı gerekir ve bu turda "+
				"soracak kimse yok. Hiçbir dosya gönderilmedi; dosyayı çalışma dizinine koy ya da yolunu yanıtında yaz", f.path)
		}
	}
	for _, f := range files {
		if f.needsCard() {
			return FailWithCode(CodeApprovalDenied, ClassDenied, "%s kullanıcının onayını gerektiriyor (%s) ve bu turda soracak kimse yok; "+
				"hiçbir dosya gönderilmedi", f.path, f.reasons())
		}
	}
	return FailWithCode(CodeApprovalDenied, ClassDenied, "bu turda soracak kimse yok; hiçbir dosya gönderilmedi")
}

func envPath(path string) bool { return EnvFileName(filepath.Base(path)) }

func envRefusal(path string) Result {
	return FailWithCode(CodeApprovalDenied, ClassDenied, "%s: ortam dosyası (.env) gönderilemez", path)
}

func deliveryIDs(d FileDelivery) []string {
	var ids []string
	for _, f := range d.Files {
		ids = append(ids, f.AttachmentID)
	}
	return ids
}

// ShownInput implements ShownInputTool: the caption as the delivery carries
// it (cleaned, masked), the paths as the model gave them, nothing else.
// Arguments over the byte bound or that are not an object show as {}.
func (t *sendFileTool) ShownInput(input json.RawMessage) json.RawMessage {
	empty := json.RawMessage(`{}`)
	if len(input) > SendFileInputMaxBytes {
		return empty
	}
	var in map[string]json.RawMessage
	if json.Unmarshal(input, &in) != nil {
		return empty
	}
	var shown struct {
		Paths   []string `json:"paths,omitempty"`
		Caption string   `json:"caption,omitempty"`
	}
	var paths []string
	if json.Unmarshal(in["paths"], &paths) == nil {
		shown.Paths = paths
	}
	var caption string
	if json.Unmarshal(in["caption"], &caption) == nil {
		shown.Caption = NoticeShownText(caption, SendFileCaptionMaxChars)
	}
	data, err := json.Marshal(shown)
	if err != nil {
		return empty
	}
	return data
}

// SentFileName is a file's name as the person sees it: one line, no control
// or format characters (a name cannot read as another type), no path
// separators, at most SendFileNameMaxChars runes with its extension kept.
func SentFileName(name string) string {
	name = strings.ToValidUTF8(name, "_")
	name = noticeLine(strings.NewReplacer("/", "_", `\`, "_").Replace(name))
	if name == "" {
		return "dosya"
	}
	runes := []rune(name)
	if len(runes) <= SendFileNameMaxChars {
		return name
	}
	ext := []rune(filepath.Ext(name))
	if len(ext) >= SendFileNameMaxChars {
		return string(runes[:SendFileNameMaxChars])
	}
	return string(runes[:SendFileNameMaxChars-len(ext)]) + string(ext)
}

// FileSizeText is n bytes for a person: "512 bayt", "3 KB", "1,2 MB".
func FileSizeText(n int64) string {
	unit, name := int64(1<<20), "MB"
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d bayt", n)
	case n < 1<<20:
		unit, name = 1<<10, "KB"
	}
	s := strconv.FormatFloat(float64(n)/float64(unit), 'f', 1, 64)
	return strings.Replace(strings.TrimSuffix(s, ".0"), ".", ",", 1) + " " + name
}

func newFileDeliveryID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("fil_%x", time.Now().UnixNano())
	}
	return "fil_" + hex.EncodeToString(b[:])
}
