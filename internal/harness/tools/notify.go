package tools

import (
	"container/list"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"amadeus/internal/redact"
)

// NotifyUser (H7.3a): the model leaves the person a short notice - progress
// on long work, or that it is done - without ending its turn. The notice is a
// stream event of the chat (user_notice) its journal keeps; reaching a phone
// or the desktop's notification centre is the clients' (later slices).
//
// Registered only in the gateway's main chat (engine.Request.Notices: its
// native turns, the automatic ones included, and its Claude / Codex bridge
// turns), in its sub-agents' queued turns (H7.3e-1a) and in an automation's
// run the backend allows it (H7.3e-3b), whose notices the tasks backend keeps.
// No card in any mode (approval's readOnly list) and kept in plan mode (read tier): every harness surveyed for H7.3 lets its notice tool
// through unasked, and a card would stop exactly the unattended turn the tool
// is for. What stands in for the card: the text is masked (redact.Text) -
// the notice, and what the call's tool_use event, the journal and the receipt
// show of its arguments (ShownInput, fix round 1) - and the number is bounded:
// NoticeTurnMax a turn, NoticeMinGap between two of a session, NoticeHourMax
// an hour of a session. Over a bound the call fails with the reason; the turn
// goes on. The session bounds live in the gateway's memory: a restart starts
// them over (accepted, fix round 1).

// NotifyUser limits.
const (
	NoticeMessageMaxChars = 200
	NoticeTitleMaxChars   = 60
	NoticeTurnMax         = 5
	NoticeMinGap          = 20 * time.Second
	NoticeHourMax         = 30
	// NoticeInputMaxBytes bounds a call's raw arguments, checked before they
	// are decoded: a notice is 200 characters, far below it.
	NoticeInputMaxBytes = 8 << 10
	// NoticeSessionsMax bounds the sessions the limiter keeps; while that many
	// have a notice of the last hour, a session without one sends none
	// (deliberate, as SendFileSessionsMax's).
	NoticeSessionsMax = 1024
)

// Notice is one notice as it is published: its id, the masked one-line title
// (empty when none) and message, and when it was sent.
type Notice struct {
	ID      string
	Title   string
	Message string
	At      time.Time
}

// NoticeHost is what one session's NotifyUser works through.
type NoticeHost struct {
	// SessionID is the chat the notice belongs to (the limiter's key); the
	// room, for a chat's sub-agents, who share its bounds (H7.3e-1a); the rule,
	// for an automation's runs (H7.3e-3b).
	SessionID string
	// Limiter is the gateway's, shared by every turn of every chat; nil gives
	// the host a limiter of its own (a test).
	Limiter *NoticeLimiter
	// Publish sends the notice to the turn's stream (and so its journal); an
	// error means nobody got it. Nil refuses every call.
	Publish func(ctx context.Context, n Notice) error
	// Sent is how many notices the turn sent before this tool was built: a
	// queued turn may run in parts (a retry, or going on after an approval)
	// and its bound is the turn's (H7.3e-1a).
	Sent int
	// Delivered says whether the person has this notice of the turn already,
	// from an attempt that failed: the call then succeeds and sends nothing.
	// Nil where a turn runs once.
	Delivered func(title, message string) bool
	// Now is the clock; nil is time.Now.
	Now func() time.Time

	once sync.Once
	own  *NoticeLimiter
}

func (h *NoticeHost) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *NoticeHost) limiter() *NoticeLimiter {
	if h.Limiter != nil {
		return h.Limiter
	}
	h.once.Do(func() { h.own = &NoticeLimiter{} })
	return h.own
}

// NoticeLimiter keeps, per session, when its recent notices were sent: the
// gap between two (NoticeMinGap) and the hour's count (NoticeHourMax). Its
// zero value is ready. A session is forgotten an hour after its last notice,
// and at most NoticeSessionsMax are kept (fix round 1): the sessions are
// listed in the order of their last notice, so the ones to forget are at the
// front and a call never walks the rest.
type NoticeLimiter struct {
	mu       sync.Mutex
	sessions map[string]*list.Element // of *noticeSession, in order
	order    list.List                // oldest last notice first
}

// noticeSession is one session's notices of the last hour, oldest first
// (never empty while kept).
type noticeSession struct {
	id   string
	sent []time.Time
}

// take records a notice of sessionID at now, or says why it cannot be sent
// ("" when it was recorded).
func (l *NoticeLimiter) take(sessionID string, now time.Time) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sessions == nil {
		l.sessions = map[string]*list.Element{}
	}
	for e := l.order.Front(); e != nil; e = l.order.Front() {
		s := e.Value.(*noticeSession)
		if now.Before(s.sent[len(s.sent)-1].Add(time.Hour)) {
			break
		}
		l.order.Remove(e)
		delete(l.sessions, s.id)
	}
	var sent []time.Time
	if e := l.sessions[sessionID]; e != nil {
		s := e.Value.(*noticeSession)
		s.sent = recentNotices(s.sent, now)
		sent = s.sent
	}
	if n := len(sent); n > 0 {
		if wait := sent[n-1].Add(NoticeMinGap).Sub(now); wait > 0 {
			return fmt.Sprintf("iki bildirim arasında en az %d saniye olmalı; %d saniye sonra yeniden dene ya da gerekmiyorsa hiç gönderme",
				int(NoticeMinGap/time.Second), int(math.Ceil(wait.Seconds())))
		}
	}
	if len(sent) >= NoticeHourMax {
		return fmt.Sprintf("bu sohbette son bir saatte %d bildirim gönderildi (tavan %d); kullanıcıya yanıtında yaz",
			len(sent), NoticeHourMax)
	}
	e := l.sessions[sessionID]
	if e == nil {
		// Those whose hour is over went above; letting one go before that
		// would start its hour over.
		if len(l.sessions) >= NoticeSessionsMax {
			return "bildirim şu an gönderilemiyor (çok sayıda sohbet etkin); kullanıcıya yanıtında yaz"
		}
		e = l.order.PushBack(&noticeSession{id: sessionID})
		l.sessions[sessionID] = e
	} else {
		l.order.MoveToBack(e)
	}
	s := e.Value.(*noticeSession)
	s.sent = append(s.sent, now)
	return ""
}

// size is how many sessions the limiter keeps (tests).
func (l *NoticeLimiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.sessions)
}

// recentNotices is sent without what is an hour old or older at now.
func recentNotices(sent []time.Time, now time.Time) []time.Time {
	i := 0
	for i < len(sent) && !now.Before(sent[i].Add(time.Hour)) {
		i++
	}
	return sent[i:]
}

type notifyUserTool struct {
	host *NoticeHost
	// mu orders the calls of one turn (the bridge may get two at once) and
	// guards sent, this turn's count: the tool is built once per turn.
	mu   sync.Mutex
	sent int
}

// NewNotifyUser builds the NotifyUser tool on host, for one turn: the turn's
// count is the tool's own. A nil host (or one without Publish) refuses every
// call; the definition is the same either way.
func NewNotifyUser(host *NoticeHost) Tool {
	t := &notifyUserTool{host: host}
	if host != nil {
		t.sent = host.Sent
	}
	return t
}

func (t *notifyUserTool) Name() string { return ToolNotifyUser }

// ReadOnly implements ReadOnlyTool: a notice changes no file and no stored
// state of the session, so it raises no card and runs in plan mode (the MCP
// readOnlyHint lets Claude's CLI call it there too). Not parallel-safe: the
// notices keep the order the model wrote them in.
func (t *notifyUserTool) ReadOnly() bool { return true }

func (t *notifyUserTool) Schema() Schema {
	return Schema{
		Name: ToolNotifyUser,
		Description: "Leave the user a short notice: a one-line note in the chat, which they see when they open it. For progress on " +
			"long work, or that it is done. It does not end your turn; keep working after it. Not for questions (use AskUserQuestion) and not for " +
			"your final answer. Never put a secret, key, token or password in it. Do not use it when the user is following the chat " +
			"anyway; at most 5 per turn and one every 20 seconds.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "message": {"type": "string", "minLength": 1, "maxLength": 200, "description": "The notice, one line, at most 200 characters."},
    "title": {"type": "string", "maxLength": 60, "description": "Optional short title, at most 60 characters."}
  },
  "required": ["message"],
  "additionalProperties": false
}`),
	}
}

func (t *notifyUserTool) Execute(ctx context.Context, input json.RawMessage) Result {
	if t.host == nil || t.host.Publish == nil {
		return Fail(ClassDenied, "bu oturumda kullanıcıya bildirim gönderilemiyor; gerekiyorsa yanıtında yaz")
	}
	if len(input) > NoticeInputMaxBytes {
		return Fail(ClassInvalidInput, "girdi en çok %d bayt olabilir (%d verildi); bildirim kısa bir satırdır", NoticeInputMaxBytes, len(input))
	}
	var in struct {
		Message *string `json:"message"`
		Title   *string `json:"title"`
	}
	if err := strictDecode(input, &in); err != nil {
		return Fail(ClassInvalidInput, "%v", err)
	}
	if in.Message == nil {
		return Fail(ClassInvalidInput, "message zorunlu (1..%d karakter)", NoticeMessageMaxChars)
	}
	// Fix round 3: what is published is the shown text (cleaned, masked, cut
	// to the bound when the masking made it longer), and the bounds hold on
	// it. Too long is judged on the model's own text, cleaned and on one line
	// but not yet masked: the masking's growth is not its fault and is cut.
	if n := utf8.RuneCountInString(noticeLine(noticeClean(*in.Message))); n > NoticeMessageMaxChars {
		return Fail(ClassInvalidInput, "message boşluklar atıldıktan sonra 1..%d karakter olmalı (%d verildi); kısalt, kırpılmaz",
			NoticeMessageMaxChars, n)
	}
	message := NoticeShownText(*in.Message, NoticeMessageMaxChars)
	if message == "" {
		return Fail(ClassInvalidInput, "message temizlendikten sonra boş kaldı; 1..%d karakterlik görünür bir metin yaz", NoticeMessageMaxChars)
	}
	title := ""
	if in.Title != nil {
		if n := utf8.RuneCountInString(noticeLine(noticeClean(*in.Title))); n > NoticeTitleMaxChars {
			return Fail(ClassInvalidInput, "title en çok %d karakter olabilir (%d verildi); kısalt, kırpılmaz", NoticeTitleMaxChars, n)
		}
		title = NoticeShownText(*in.Title, NoticeTitleMaxChars)
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if t.host.Delivered != nil && t.host.Delivered(title, message) {
		return Ok(`{"delivered":true}`)
	}
	if t.sent >= NoticeTurnMax {
		return Fail(ClassDenied, "bu turda en çok %d bildirim gönderilebilir; geri kalanı yanıtında yaz", NoticeTurnMax)
	}
	now := t.host.now()
	if why := t.host.limiter().take(t.host.SessionID, now); why != "" {
		return Fail(ClassDenied, "bildirim gönderilmedi: %s", why)
	}
	t.sent++
	n := Notice{ID: newNoticeID(), Title: title, Message: message, At: now}
	if err := t.host.Publish(context.WithoutCancel(ctx), n); err != nil {
		return Fail(ClassDenied, "bildirim iletilemedi: %v; gerekiyorsa yanıtında yaz", err)
	}
	return Ok(`{"delivered":true}`)
}

// ShownInput implements ShownInputTool (fix round 1, finding 1): the call's
// message and title as the notice carries them (noticeText), nothing else of
// it. Arguments over the byte bound or that are not an object show as {}.
func (t *notifyUserTool) ShownInput(input json.RawMessage) json.RawMessage {
	empty := json.RawMessage(`{}`)
	if len(input) > NoticeInputMaxBytes {
		return empty
	}
	var in map[string]json.RawMessage
	if json.Unmarshal(input, &in) != nil {
		return empty
	}
	shown := map[string]string{}
	for key, max := range map[string]int{"message": NoticeMessageMaxChars, "title": NoticeTitleMaxChars} {
		var s string
		if raw, ok := in[key]; ok && json.Unmarshal(raw, &s) == nil {
			shown[key] = NoticeShownText(s, max)
		}
	}
	data, err := json.Marshal(shown)
	if err != nil {
		return empty
	}
	return data
}

// noticeText is s as a notice carries it: cleaned (noticeClean), masked on
// the text as it is then (redact's patterns read line ends and ANSI codes),
// and made one line.
//
// ESC is kept through the first masking (redact takes an ANSI code out whole)
// and deleted by noticeLine; the text is masked once more after that, for a
// key the ESC had split.
func noticeText(s string) string {
	return redact.Text(noticeLine(redact.Text(noticeClean(s))))
}

// NoticeShownText is s as a notice shows it (fix round 3): noticeText, then
// cut to max runes when the masking made it longer (a mask is longer than a
// short value it hides). The cut never splits a mask: one the bound falls
// inside is left out whole. Trailing spaces go. "" means nothing is left to
// show. The tool and the journal's import both go through it.
func NoticeShownText(s string, max int) string {
	s = noticeText(s)
	if max < 0 {
		max = 0
	}
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	cut := 0
	for i := 0; i < max; i++ {
		_, size := utf8.DecodeRuneInString(s[cut:])
		cut += size
	}
	for from := 0; ; {
		i := strings.Index(s[from:], redact.Mark)
		if i < 0 {
			break
		}
		start := from + i
		end := start + len(redact.Mark)
		if start >= cut {
			break
		}
		if cut < end {
			cut = start
			break
		}
		from = end
	}
	return strings.TrimRight(s[:cut], " ")
}

// noticeClean is s before it is masked (fix round 1, finding 2): every format
// character (Unicode Cf: the zero width ones, the bidirectional controls, the
// BOM, the soft hyphen...) is taken out, so none can split a key the masking
// would otherwise see or make the line read differently from what it says;
// the same for every control character that is not white space (the rest of
// Unicode Cc). White space controls (\n \r \t \v \f, U+0085, U+2028, U+2029)
// stay for the masking, which reads line ends, and noticeLine makes them one
// space after it. ESC stays too, for the ANSI codes redact takes out whole.
func noticeClean(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == 0x1b || noticeSpaceControl(r):
			return r
		case unicode.Is(unicode.Cf, r) || unicode.IsControl(r):
			return -1
		}
		return r
	}, s)
}

// noticeSpaceControl reports the white space controls: they become a space.
func noticeSpaceControl(r rune) bool {
	switch r {
	case '\n', '\r', '\t', '\v', '\f', 0x85, 0x2028, 0x2029:
		return true
	}
	return false
}

// noticeLine is s on one line: white space controls become a space, any other
// control or format character is deleted, runs of spaces become one, the ends
// are trimmed.
func noticeLine(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case noticeSpaceControl(r):
			return ' '
		case unicode.Is(unicode.Cf, r) || unicode.IsControl(r):
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func newNoticeID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("ntc_%x", time.Now().UnixNano())
	}
	return "ntc_" + hex.EncodeToString(b[:])
}
