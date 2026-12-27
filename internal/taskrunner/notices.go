package taskrunner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"amadeus/internal/harness/tools"
)

// NotifyUser in an automation's run (H7.3e-3b). A run may leave its person a
// short notice before they review its result: POST /tasks/:id/deliveries puts
// it in the run's result chat. Nothing else of the delivery tools is in a run.
//
// Only a run the backend allowed at claim (Task.Notify) has the tool, and the
// backend keeps the bounds that count - a run's, a rule's hour, everyone's -
// because a rule's runs may be on either gateway. The local ones (a turn's
// five, 20 seconds between two, by rule) stand in front of it.
//
// A notice's answer is the call's and nobody else's: the 409 that means "no
// longer your task" on a status write (isOwnershipConflict) is a refusal of
// this notice here, and a 429 is not tried again. Whether the task is still
// this runner's is for the lease alone to find out.

const (
	// noticeAttempts bounds one notice's requests when the backend cannot be
	// reached; each goes under the same id, which the backend takes once.
	noticeAttempts = 3
	// noticeCallTimeout bounds each, noticeRetryDelay spaces them: a tool call
	// waits for them, unless its turn or run ends first.
	noticeCallTimeout       = 10 * time.Second
	defaultNoticeRetryDelay = time.Second
	// noticeAnswerMaxBytes bounds the backend's answer, which is three short
	// fields.
	noticeAnswerMaxBytes = 64 << 10
)

// errNoticeOver: the turn or the run ended before the backend's answer.
var errNoticeOver = errors.New("tur ya da koşu bitti veya durduruldu")

// RunNotices is one automation run's way to leave its person a notice. It
// outlives the run's turns, so that one tried again does not repeat itself.
type RunNotices struct {
	// ctx is the run: once it is over, so is every request of it.
	ctx        context.Context
	backend    *backendClient
	taskID     int64
	limitKey   string
	limiter    *tools.NoticeLimiter
	retryDelay time.Duration
	logf       func(string, ...any)

	mu sync.Mutex
	// sent counts the notices the backend took, by turn and text.
	sent map[string]map[noticeText]int
}

type noticeText struct{ title, message string }

// runNotices is task's, for as long as ctx lives; nil when the run may leave
// none: a task of no rule, one the backend did not allow (or is too old to
// know of), and any with -notify-user=false.
func (r *Runner) runNotices(ctx context.Context, task Task) *RunNotices {
	if r.notifyUserOff || task.RuleID == nil || !task.Notify.Allowed {
		return nil
	}
	return &RunNotices{
		ctx: ctx, backend: &r.backend, taskID: task.ID,
		limitKey: "rule:" + strconv.FormatInt(*task.RuleID, 10), limiter: &r.notices,
		retryDelay: r.noticeRetryDelay, logf: r.logf, sent: map[string]map[noticeText]int{},
	}
}

// Context is the run's: done when the run is over.
func (n *RunNotices) Context() context.Context { return n.ctx }

// Host is NotifyUser's host for one run of the turn turnID ("" where the run is
// one turn). A room's turn may run again from its beginning after an attempt
// that failed, its model remembering nothing: what any attempt of it left
// answers as delivered and is not sent again, however often it is said, so in
// such a turn a text is one notice. resumed: the turn goes on with the
// conversation it had, so a notice like an earlier one is a new one, as it is
// where the run is one turn, which runs once. Either way what the turn sent
// counts toward its bound.
func (n *RunNotices) Host(turnID string, resumed bool) *tools.NoticeHost {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.sent[turnID] == nil {
		n.sent[turnID] = map[noticeText]int{}
	}
	sent := n.sent[turnID]
	total := 0
	for _, count := range sent {
		total += count
	}
	once := turnID != "" && !resumed
	return &tools.NoticeHost{
		SessionID: n.limitKey, Limiter: n.limiter, Sent: total,
		Delivered: func(title, message string) bool {
			n.mu.Lock()
			defer n.mu.Unlock()
			return once && sent[noticeText{title, message}] > 0
		},
		Publish: func(ctx context.Context, notice tools.Notice) error {
			text := noticeText{notice.Title, notice.Message}
			n.mu.Lock()
			nth := 1
			if !once {
				nth = sent[text] + 1
			}
			n.mu.Unlock()
			// The id is the notice's, not the request's: a request whose answer
			// was lost is the same notice the next time.
			notice.ID = runNoticeID(n.taskID, turnID, text, nth)
			if err := n.deliver(ctx, notice); err != nil {
				return err
			}
			n.mu.Lock()
			defer n.mu.Unlock()
			sent[text] = max(sent[text], nth)
			return nil
		},
	}
}

// runNoticeID is the id of the nth notice of this text in a turn of the task;
// nth is 1 wherever a text is one notice (Host).
func runNoticeID(taskID int64, turnID string, text noticeText, nth int) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d\x00%s\x00%d\x00%s\x00%s", taskID, turnID, nth, text.title, text.message))
	return "ntc_" + hex.EncodeToString(sum[:8])
}

// deliver hands notice to the backend for as long as both the turn, whose
// context is turn, and the run last; its error is what the model is told.
func (n *RunNotices) deliver(turn context.Context, notice tools.Notice) error {
	ctx, cancel := context.WithCancel(turn)
	defer cancel()
	defer context.AfterFunc(n.ctx, cancel)()
	over := func() bool { return ctx.Err() != nil || n.ctx.Err() != nil }
	for attempt := 1; ; attempt++ {
		if over() {
			return errNoticeOver
		}
		callCtx, cancelCall := context.WithTimeout(ctx, noticeCallTimeout)
		err := n.backend.deliverNotice(callCtx, n.taskID, notice)
		cancelCall()
		if err == nil {
			return nil
		}
		if over() {
			return errNoticeOver
		}
		status := statusOf(err)
		if status != 0 && status != http.StatusRequestTimeout && status < 500 {
			n.logf("taskrunner: görev %d haberi kabul edilmedi: %v", n.taskID, err)
			return noticeRefusal(err)
		}
		n.logf("taskrunner: görev %d haberi gönderilemedi (deneme %d/%d): %v", n.taskID, attempt, noticeAttempts, err)
		if attempt == noticeAttempts {
			return errors.New("sunucudan onay alınamadı, haberin ulaştığı doğrulanamadı")
		}
		timer := time.NewTimer(n.retryDelay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
		}
	}
}

// noticeRefusal says why the backend took no notice (the codes are POST
// /tasks/:id/deliveries's), in words that send the model on with its work.
func noticeRefusal(err error) error {
	var refused *httpError
	if !errors.As(err, &refused) {
		return err
	}
	var body struct {
		Code       string `json:"code"`
		Limit      int    `json:"limit"`
		RetryAfter int    `json:"retry_after_seconds"`
	}
	_ = json.Unmarshal([]byte(refused.Message), &body)
	ceiling := ""
	if body.Limit > 0 {
		ceiling = fmt.Sprintf(" (tavan %d)", body.Limit)
	}
	wait := ""
	if body.RetryAfter > 0 {
		wait = fmt.Sprintf("; %d saniyeden önce yenisi kabul edilmez", body.RetryAfter)
	}
	switch refused.Status {
	case http.StatusTooManyRequests:
		switch body.Code {
		case "run_notice_limit":
			return fmt.Errorf("bu koşunun haber hakkı doldu%s; beklemek işe yaramaz, yeniden deneme", ceiling)
		case "rule_notice_limit":
			return fmt.Errorf("bu otomasyonun son bir saatteki haber hakkı doldu%s%s; bekleme, işine devam et", ceiling, wait)
		case "owner_notice_limit":
			return fmt.Errorf("bütün otomasyonların son bir saatteki ortak haber hakkı doldu%s%s; bekleme, işine devam et", ceiling, wait)
		}
		return errors.New("haber sınırı doldu; yeniden deneme, işine devam et")
	case http.StatusConflict, http.StatusForbidden:
		why := map[string]string{
			"task_not_owned":              "görev bu çalıştırıcıda görünmüyor",
			"task_not_running":            "görev çalışır durumda görünmüyor",
			"delivery_target_not_chat":    "sonucu bir sohbete gitmiyor",
			"delivery_target_unavailable": "sonuç sohbeti bilinmiyor",
			"result_session_conflict":     "sonuç sohbeti kullanılamıyor",
			"runner_credential_required":  "çalıştırıcının kimliği kabul edilmedi",
			"runner_identity_mismatch":    "görevi alan kimlik başka",
		}[body.Code]
		if why == "" {
			return errors.New("bu koşu haber veremez; yeniden deneme, işine devam et")
		}
		return fmt.Errorf("bu koşu haber veremez: %s; yeniden deneme, işine devam et", why)
	case http.StatusNotFound:
		return errors.New("bu sunucu otomasyon haberlerini desteklemiyor; yeniden deneme, işine devam et")
	}
	return fmt.Errorf("sunucu haberi kabul etmedi (HTTP %d); yeniden deneme, işine devam et", refused.Status)
}
