package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

// H7.3a: NotifyUser, a short notice to the person that does not end the turn.

// noticeClock is a clock the test moves by hand.
type noticeClock struct{ t time.Time }

func (c *noticeClock) now() time.Time          { return c.t }
func (c *noticeClock) advance(d time.Duration) { c.t = c.t.Add(d) }
func newNoticeClock() *noticeClock {
	return &noticeClock{t: time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)}
}

func noticeInput(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// noticeRig is one session's host with a shared limiter, the notices
// published and a clock; turn() is a new turn's tool (its own turn count).
type noticeRig struct {
	host      *NoticeHost
	clock     *noticeClock
	published []Notice
	fail      error
}

func newNoticeRig(sessionID string, limiter *NoticeLimiter) *noticeRig {
	r := &noticeRig{clock: newNoticeClock()}
	r.host = &NoticeHost{SessionID: sessionID, Limiter: limiter, Now: r.clock.now,
		Publish: func(_ context.Context, n Notice) error {
			if r.fail != nil {
				return r.fail
			}
			r.published = append(r.published, n)
			return nil
		}}
	return r
}

func (r *noticeRig) turn() Tool { return NewNotifyUser(r.host) }

func TestNotifyUserDeclaresItself(t *testing.T) {
	tool := NewNotifyUser(nil)
	if tool.Name() != ToolNotifyUser || !IsReadOnly(tool) || IsParallelSafe(tool) || TierOf(tool) != TierRead {
		t.Fatalf("name %s readOnly %v parallel %v tier %s", tool.Name(), IsReadOnly(tool), IsParallelSafe(tool), TierOf(tool))
	}
	s := tool.Schema()
	var schema struct {
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
		Additional *bool                      `json:"additionalProperties"`
	}
	if err := json.Unmarshal(s.Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	if strings.Join(schema.Required, ",") != "message" || len(schema.Properties) != 2 || schema.Additional == nil || *schema.Additional {
		t.Fatalf("schema %s", s.Parameters)
	}
	for _, want := range []string{"AskUserQuestion", "does not end", "secret"} {
		if !strings.Contains(s.Description, want) {
			t.Fatalf("description lacks %q: %s", want, s.Description)
		}
	}
	// The same definition whatever the host holds (N4).
	a, _ := json.Marshal(NewNotifyUser(nil).Schema())
	b, _ := json.Marshal(NewNotifyUser(&NoticeHost{SessionID: "s"}).Schema())
	if string(a) != string(b) {
		t.Fatal("the host changed the definition")
	}
}

func TestNotifyUserPublishesAndAnswers(t *testing.T) {
	r := newNoticeRig("chat-1", &NoticeLimiter{})
	res := r.turn().Execute(context.Background(), noticeInput(t, map[string]any{"message": "  Derleme bitti  ", "title": " Durum "}))
	if res.IsError || strings.TrimSpace(res.Output) != `{"delivered":true}` {
		t.Fatalf("result %+v", res)
	}
	if len(r.published) != 1 {
		t.Fatalf("published %d", len(r.published))
	}
	n := r.published[0]
	if n.Message != "Derleme bitti" || n.Title != "Durum" || n.ID == "" || !n.At.Equal(r.clock.now()) {
		t.Fatalf("notice %+v", n)
	}
	// A second notice has its own id.
	r.clock.advance(NoticeMinGap)
	if res := r.turn().Execute(context.Background(), noticeInput(t, map[string]any{"message": "ikinci"})); res.IsError {
		t.Fatalf("second %+v", res)
	}
	if r.published[1].ID == n.ID || r.published[1].Title != "" {
		t.Fatalf("second notice %+v", r.published[1])
	}
}

func TestNotifyUserInputBounds(t *testing.T) {
	long := strings.Repeat("ş", NoticeMessageMaxChars)
	for _, tc := range []struct {
		name  string
		input any
		ok    bool
		msg   string // the published message when ok
		title string
		want  string // in the error when not ok
	}{
		{name: "200 runes", input: map[string]any{"message": long}, ok: true, msg: long},
		{name: "201 runes", input: map[string]any{"message": long + "ş"}, want: "200"},
		{name: "200 after trimming", input: map[string]any{"message": "  " + long + "\n"}, ok: true, msg: long},
		{name: "empty", input: map[string]any{"message": ""}, want: "message"},
		{name: "only spaces", input: map[string]any{"message": " \t\n \r "}, want: "message"},
		{name: "missing", input: map[string]any{}, want: "message"},
		{name: "not a string", input: map[string]any{"message": 3}, want: invalidPrefix},
		{name: "unknown field", input: map[string]any{"message": "x", "status": "proactive"}, want: invalidPrefix},
		{name: "line breaks and controls", input: map[string]any{"message": "satır bir\r\nsatır\tiki\x00üç dört\x1b[31m"}, ok: true,
			// The colour code goes whole (redact strips ANSI escapes first).
			// The NUL goes (a control that is not white space is deleted).
			msg: "satır bir satır ikiüç dört"},
		{name: "title 60", input: map[string]any{"message": "x", "title": strings.Repeat("a", NoticeTitleMaxChars)}, ok: true, msg: "x",
			title: strings.Repeat("a", NoticeTitleMaxChars)},
		{name: "title 61", input: map[string]any{"message": "x", "title": strings.Repeat("a", NoticeTitleMaxChars+1)}, want: "60"},
		{name: "title blank is none", input: map[string]any{"message": "x", "title": " \n "}, ok: true, msg: "x"},
		{name: "title line break", input: map[string]any{"message": "x", "title": "bir\niki"}, ok: true, msg: "x", title: "bir iki"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNoticeRig("chat-1", &NoticeLimiter{})
			res := r.turn().Execute(context.Background(), noticeInput(t, tc.input))
			if !tc.ok {
				if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") || !strings.Contains(res.Output, tc.want) || len(r.published) != 0 {
					t.Fatalf("result %+v, published %d", res, len(r.published))
				}
				return
			}
			if res.IsError || len(r.published) != 1 {
				t.Fatalf("result %+v", res)
			}
			if got := r.published[0]; got.Message != tc.msg || got.Title != tc.title {
				t.Fatalf("published %q / %q", got.Message, got.Title)
			}
		})
	}
}

const invalidPrefix = ClassInvalidInput

// cf is the given code points as a string: the tests' invisible characters,
// written by number so the source holds none.
func cf(points ...rune) string { return string(points) }

// A refused call is not counted: the turn's five and the gap stay for real
// notices.
func TestNotifyUserRefusedInputIsNotCounted(t *testing.T) {
	r := newNoticeRig("chat-1", &NoticeLimiter{})
	tool := r.turn()
	for i := 0; i < 10; i++ {
		if res := tool.Execute(context.Background(), noticeInput(t, map[string]any{"message": ""})); !res.IsError {
			t.Fatal("empty accepted")
		}
	}
	if res := tool.Execute(context.Background(), noticeInput(t, map[string]any{"message": "ok"})); res.IsError {
		t.Fatalf("after refusals %+v", res)
	}
}

func TestNotifyUserMasksSecrets(t *testing.T) {
	r := newNoticeRig("chat-1", &NoticeLimiter{})
	const key = "sk-test0000000000abcdef"
	res := r.turn().Execute(context.Background(), noticeInput(t, map[string]any{
		"message": "Kurulum bitti, anahtar " + key + " ve password=hunter2x",
		"title":   "token=abc12345",
	}))
	if res.IsError || len(r.published) != 1 {
		t.Fatalf("result %+v", res)
	}
	n := r.published[0]
	for _, leaked := range []string{key, "hunter2x", "abc12345"} {
		if strings.Contains(n.Message+n.Title, leaked) {
			t.Fatalf("published %q / %q", n.Message, n.Title)
		}
	}
	if !strings.Contains(n.Message, "[gizlendi]") || !strings.Contains(n.Title, "[gizlendi]") || !strings.HasPrefix(n.Message, "Kurulum bitti, anahtar ") {
		t.Fatalf("published %q / %q", n.Message, n.Title)
	}
}

// Five a turn; the sixth is refused with the reason, and the next turn has
// its five again.
func TestNotifyUserTurnCap(t *testing.T) {
	r := newNoticeRig("chat-1", &NoticeLimiter{})
	tool := r.turn()
	for i := 0; i < NoticeTurnMax; i++ {
		if res := tool.Execute(context.Background(), noticeInput(t, map[string]any{"message": "adım"})); res.IsError {
			t.Fatalf("notice %d: %+v", i+1, res)
		}
		r.clock.advance(NoticeMinGap)
	}
	res := tool.Execute(context.Background(), noticeInput(t, map[string]any{"message": "altıncı"}))
	if !res.IsError || !strings.HasPrefix(res.Output, ClassDenied+":") || !strings.Contains(res.Output, "5") {
		t.Fatalf("sixth %+v", res)
	}
	if len(r.published) != NoticeTurnMax {
		t.Fatalf("published %d", len(r.published))
	}
	if res := r.turn().Execute(context.Background(), noticeInput(t, map[string]any{"message": "yeni tur"})); res.IsError {
		t.Fatalf("next turn %+v", res)
	}
}

// At least 20 seconds between two notices of a session, across its turns;
// another session is not held up.
func TestNotifyUserMinimumGap(t *testing.T) {
	limiter := &NoticeLimiter{}
	r := newNoticeRig("chat-1", limiter)
	if res := r.turn().Execute(context.Background(), noticeInput(t, map[string]any{"message": "bir"})); res.IsError {
		t.Fatal(res.Output)
	}
	r.clock.advance(NoticeMinGap - time.Second)
	res := r.turn().Execute(context.Background(), noticeInput(t, map[string]any{"message": "iki"}))
	if !res.IsError || !strings.HasPrefix(res.Output, ClassDenied+":") || !strings.Contains(res.Output, "20 saniye") || !strings.Contains(res.Output, "1 saniye") {
		t.Fatalf("too soon %+v", res)
	}
	other := newNoticeRig("chat-2", limiter)
	other.clock = r.clock
	other.host.Now = r.clock.now
	if res := other.turn().Execute(context.Background(), noticeInput(t, map[string]any{"message": "başka sohbet"})); res.IsError {
		t.Fatalf("other session %+v", res)
	}
	r.clock.advance(time.Second)
	if res := r.turn().Execute(context.Background(), noticeInput(t, map[string]any{"message": "iki"})); res.IsError {
		t.Fatalf("after the gap %+v", res)
	}
}

// Thirty an hour per session (a goal loop's many turns), sliding.
func TestNotifyUserHourlyCap(t *testing.T) {
	r := newNoticeRig("chat-1", &NoticeLimiter{})
	for i := 0; i < NoticeHourMax; i++ {
		if res := r.turn().Execute(context.Background(), noticeInput(t, map[string]any{"message": "adım"})); res.IsError {
			t.Fatalf("notice %d: %+v", i+1, res)
		}
		r.clock.advance(NoticeMinGap + time.Second)
	}
	res := r.turn().Execute(context.Background(), noticeInput(t, map[string]any{"message": "fazla"}))
	if !res.IsError || !strings.HasPrefix(res.Output, ClassDenied+":") || !strings.Contains(res.Output, "30") {
		t.Fatalf("31st %+v", res)
	}
	// The first notice leaves the window an hour after it was sent.
	r.clock.t = newNoticeClock().t.Add(time.Hour)
	if res := r.turn().Execute(context.Background(), noticeInput(t, map[string]any{"message": "pencere açıldı"})); res.IsError {
		t.Fatalf("after an hour %+v", res)
	}
}

// Without a host, or one that cannot publish, the call is refused; a
// publish that fails is an error the model reads.
func TestNotifyUserWithoutAPath(t *testing.T) {
	if res := NewNotifyUser(nil).Execute(context.Background(), noticeInput(t, map[string]any{"message": "x"})); !res.IsError {
		t.Fatalf("nil host %+v", res)
	}
	if res := NewNotifyUser(&NoticeHost{SessionID: "s"}).Execute(context.Background(), noticeInput(t, map[string]any{"message": "x"})); !res.IsError {
		t.Fatalf("no publish %+v", res)
	}
	r := newNoticeRig("chat-1", &NoticeLimiter{})
	r.fail = errors.New("no stream")
	res := r.turn().Execute(context.Background(), noticeInput(t, map[string]any{"message": "x"}))
	if !res.IsError || !strings.Contains(res.Output, "iletilemedi") {
		t.Fatalf("failed publish %+v", res)
	}
}

// Fix round 1, finding 2: the invisible format characters (Unicode Cf: zero
// width, bidi controls, BOM, soft hyphen...) are taken out before masking, so
// a key split by one is masked all the same, and none reaches the notice. The
// bound counts the cleaned text.
func TestNotifyUserDropsFormatCharactersBeforeMasking(t *testing.T) {
	const body = "SAHTE0000SAHTE0000"
	r := newNoticeRig("chat-1", &NoticeLimiter{})
	res := r.turn().Execute(context.Background(), noticeInput(t, map[string]any{
		"message": "anahtar sk-" + cf(0x200b) + body + " " + cf(0x202e) + "ters" + cf(0x202c) + " " +
			cf(0x061c, 0xfeff, 0x00ad, 0x2060, 0x2066) + "x" + cf(0x2069, 0x200e, 0x200f) + " son",
		"title": "ba" + cf(0x200d) + "şlık sk-" + cf(0x2060) + body,
	}))
	if res.IsError || len(r.published) != 1 {
		t.Fatalf("result %+v", res)
	}
	n := r.published[0]
	if strings.Contains(n.Message+n.Title, body) {
		t.Fatalf("the key went through: %q / %q", n.Message, n.Title)
	}
	for _, c := range n.Message + n.Title {
		if unicode.Is(unicode.Cf, c) {
			t.Fatalf("format character %U kept: %q / %q", c, n.Message, n.Title)
		}
	}
	if !strings.Contains(n.Message, "[gizlendi]") || !strings.HasSuffix(n.Message, " ters x son") || !strings.HasPrefix(n.Title, "başlık ") {
		t.Fatalf("published %q / %q", n.Message, n.Title)
	}

	// 200 visible characters and twenty zero width spaces: within the bound.
	r = newNoticeRig("chat-1", &NoticeLimiter{})
	long := strings.Repeat("a", NoticeMessageMaxChars)
	if res := r.turn().Execute(context.Background(), noticeInput(t, map[string]any{"message": long + strings.Repeat(cf(0x200b), 20)})); res.IsError ||
		len(r.published) != 1 || r.published[0].Message != long {
		t.Fatalf("result %+v", res)
	}
	// A control character that is not white space is taken out, like Cf.
	r = newNoticeRig("chat-1", &NoticeLimiter{})
	if res := r.turn().Execute(context.Background(), noticeInput(t, map[string]any{"message": "bir\x01iki\x7füç"})); res.IsError ||
		r.published[0].Message != "birikiüç" {
		t.Fatalf("result %+v %+v", res, r.published)
	}
}

// Fix round 2: white space controls become one space (runs of them one);
// every other control character is deleted, so a key split by one is masked.
func TestNotifyUserControlCharactersSplitNothing(t *testing.T) {
	const body = "SAHTE0000SAHTE0000"
	for name, in := range map[string]string{
		"soh": "sk-\u0001" + body,
		"nul": "sk-\u0000" + body,
		"esc": "sk-\u001b" + body,
		"del": "sk-\u007f" + body,
		"c1":  "sk-\u009b" + body,
	} {
		out := noticeText(in)
		if strings.Contains(out, body) {
			t.Fatalf("%s: key went through: %q", name, out)
		}
	}
	for in, want := range map[string]string{
		"a\nb":   "a b",
		"a\x00b": "ab",
		"a \r\n\t\v\f" + cf(0x85, 0x2028, 0x2029) + " b": "a b",
		"a\x01\x1f\x7f" + cf(0x80) + "b":                 "ab",
	} {
		if got := noticeText(in); got != want {
			t.Fatalf("noticeText(%q) = %q, want %q", in, got, want)
		}
	}
	if !strings.Contains(noticeText("sk-\u0001"+body), "[gizlendi]") {
		t.Fatal("not masked")
	}
}

// Fix round 1, finding 1: what the tool_use event, the journal and the
// receipt show of a call is its arguments cleaned and masked as the notice
// is; anything else in them is left out.
func TestNotifyUserShownInputIsMasked(t *testing.T) {
	const body = "SAHTE0000SAHTE0000"
	shown, ok := NewNotifyUser(nil).(ShownInputTool)
	if !ok {
		t.Fatal("NotifyUser does not mask what is shown of its input")
	}
	out := shown.ShownInput(noticeInput(t, map[string]any{
		"message": "anahtar sk-" + cf(0x200b) + body + "\nbitti",
		"title":   "password=hunter2x",
		"extra":   "sk-" + body,
	}))
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("shown input %s: %v", out, err)
	}
	if strings.Contains(string(out), body) || strings.Contains(string(out), "hunter2x") || len(got) != 2 {
		t.Fatalf("shown input %s", out)
	}
	if m, _ := got["message"].(string); !strings.HasPrefix(m, "anahtar [gizlendi]") || !strings.HasSuffix(m, " bitti") {
		t.Fatalf("shown message %q", m)
	}
	// What cannot be read, or is over the input's bound, shows as nothing.
	for _, in := range []string{`nope`, `{"message":` + strings.Repeat(" ", NoticeInputMaxBytes) + `"x"}`, `{"message":3}`} {
		if got := string(shown.ShownInput(json.RawMessage(in))); got != `{}` {
			t.Fatalf("shown input of %.20q… = %s", in, got)
		}
	}
}

// Fix round 1, finding 6: the raw input has a byte bound, checked before it
// is decoded.
func TestNotifyUserRefusesOversizedInput(t *testing.T) {
	r := newNoticeRig("chat-1", &NoticeLimiter{})
	for _, in := range []string{
		`{"message":"` + strings.Repeat("a", NoticeInputMaxBytes) + `"}`,
		// Not JSON at all: the bound answers first.
		strings.Repeat("x", NoticeInputMaxBytes+1),
	} {
		res := r.turn().Execute(context.Background(), json.RawMessage(in))
		if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") || !strings.Contains(res.Output, "bayt") {
			t.Fatalf("result %+v", res)
		}
	}
	if len(r.published) != 0 {
		t.Fatalf("published %d", len(r.published))
	}
}

// Fix round 1, finding 5: the limiter keeps at most NoticeSessionsMax
// sessions. H7.3c-1 fix 1: full of sessions whose hour is not over, it takes
// no new one rather than let one go, which would start its hour over.
func TestNoticeLimiterBoundsSessions(t *testing.T) {
	limiter := &NoticeLimiter{}
	at := newNoticeClock().t
	for i := 0; i < NoticeSessionsMax; i++ {
		if err := limiter.take(fmt.Sprintf("s%d", i), at.Add(time.Duration(i)*time.Millisecond)); err != "" {
			t.Fatal(err)
		}
	}
	now := at.Add(2 * time.Second)
	if err := limiter.take("yeni", now); !strings.Contains(err, "şu an") {
		t.Fatalf("a new session: %q", err)
	}
	if n := limiter.size(); n != NoticeSessionsMax {
		t.Fatalf("%d sessions kept", n)
	}
	// The oldest is still held to its gap, and one already kept goes on.
	if err := limiter.take("s0", now); !strings.Contains(err, "saniye") {
		t.Fatalf("the oldest session was forgotten: %q", err)
	}
	if err := limiter.take("s1", at.Add(time.Minute)); err != "" {
		t.Fatalf("s1: %s", err)
	}
	// The hour of s0 is over: room for one.
	over := at.Add(time.Hour)
	if err := limiter.take("yeni", over); err != "" {
		t.Fatalf("after an hour was over: %s", err)
	}
	if err := limiter.take("yeni2", over); err == "" {
		t.Fatal("a second new session was let in")
	}
}

// Fix round 1, finding 7: the description promises the chat line, nothing
// on a device.
func TestNotifyUserDescriptionPromisesTheChat(t *testing.T) {
	d := NewNotifyUser(nil).Schema().Description
	for _, wrong := range []string{"device", "away", "push", "phone"} {
		if strings.Contains(strings.ToLower(d), wrong) {
			t.Fatalf("description promises %q: %s", wrong, d)
		}
	}
	if !strings.Contains(d, "in the chat") || !strings.Contains(d, "when they open it") {
		t.Fatalf("description %s", d)
	}
}

// Fix round 3, finding 1: the bounds are checked on the text the notice
// carries. A message that is nothing once cleaned and masked (an ANSI colour
// code) is refused and not counted; a text the masking makes longer than its
// bound is cut to it (not the model's fault), never past it, and never through
// the mask.
func TestNotifyUserBoundsTheShownText(t *testing.T) {
	r := newNoticeRig("chat-1", &NoticeLimiter{})
	tool := r.turn()
	for _, msg := range []string{"\x1b[31m", " \x1b[0m\x1b[1;32m \n"} {
		res := tool.Execute(context.Background(), noticeInput(t, map[string]any{"message": msg}))
		if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") || strings.Contains(res.Output, "delivered") {
			t.Fatalf("message %q: %+v", msg, res)
		}
	}
	if len(r.published) != 0 {
		t.Fatalf("published %+v", r.published)
	}
	// The refusals spent nothing: five notices still go through this turn.
	for i := 0; i < NoticeTurnMax; i++ {
		if res := tool.Execute(context.Background(), noticeInput(t, map[string]any{"message": "adım"})); res.IsError {
			t.Fatalf("notice %d after the refusals: %+v", i+1, res)
		}
		r.clock.advance(NoticeMinGap)
	}

	// A 60 rune title whose masked form is longer; a 200 rune message the same.
	title := "durum " + "token=" + strings.Repeat("x", NoticeTitleMaxChars-12)
	message := strings.Repeat("a", NoticeMessageMaxChars-8) + " token=x"
	if utf8.RuneCountInString(title) != NoticeTitleMaxChars || utf8.RuneCountInString(message) != NoticeMessageMaxChars {
		t.Fatal("test input lengths")
	}
	r = newNoticeRig("chat-1", &NoticeLimiter{})
	res := r.turn().Execute(context.Background(), noticeInput(t, map[string]any{"message": message, "title": title}))
	if res.IsError || len(r.published) != 1 {
		t.Fatalf("result %+v", res)
	}
	n := r.published[0]
	if c := utf8.RuneCountInString(n.Title); c > NoticeTitleMaxChars || c == 0 {
		t.Fatalf("title %q: %d runes", n.Title, c)
	}
	if c := utf8.RuneCountInString(n.Message); c > NoticeMessageMaxChars || c == 0 {
		t.Fatalf("message %q: %d runes", n.Message, c)
	}
	if strings.Contains(n.Title, "xxxx") || !strings.HasPrefix(n.Title, "durum token=[gizlendi]") {
		t.Fatalf("title %q", n.Title)
	}
	// The mask is not cut through: the message ends before it.
	if strings.Contains(n.Message, "[giz") && !strings.Contains(n.Message, "[gizlendi]") {
		t.Fatalf("mask cut: %q", n.Message)
	}
	if strings.HasSuffix(n.Message, " ") || !strings.HasPrefix(n.Message, strings.Repeat("a", 100)) {
		t.Fatalf("message %q", n.Message)
	}
	// What the call shows of its input is the same text.
	shown := r.turn().(ShownInputTool).ShownInput(noticeInput(t, map[string]any{"message": message, "title": title}))
	var got map[string]string
	if err := json.Unmarshal(shown, &got); err != nil || got["message"] != n.Message || got["title"] != n.Title {
		t.Fatalf("shown %s, published %q / %q", shown, n.Message, n.Title)
	}
}

func TestNoticeShownText(t *testing.T) {
	for _, tc := range []struct {
		in   string
		max  int
		want string
	}{
		{"  bir\niki ", 60, "bir iki"},
		{"\x1b[31m", 60, ""},
		{"abc token=" + strings.Repeat("x", 30), 12, "abc token="},
		{"abc token=" + strings.Repeat("x", 30), 20, "abc token=[gizlendi]"},
		{"abc token=" + strings.Repeat("x", 30), 19, "abc token="},
		{strings.Repeat("ş", 10), 4, "şşşş"},
		{"ab   cd", 3, "ab"},
	} {
		if got := NoticeShownText(tc.in, tc.max); got != tc.want {
			t.Fatalf("NoticeShownText(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
		}
	}
}

// The limiter forgets a session an hour after its last notice.
func TestNoticeLimiterForgetsIdleSessions(t *testing.T) {
	limiter := &NoticeLimiter{}
	at := newNoticeClock().t
	if err := limiter.take("a", at); err != "" {
		t.Fatal(err)
	}
	if err := limiter.take("b", at.Add(2*time.Hour)); err != "" {
		t.Fatal(err)
	}
	if n := limiter.size(); n != 1 {
		t.Fatalf("%d sessions kept", n)
	}
}
