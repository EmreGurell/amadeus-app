package router

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/receipt"
)

// H3.2d at the router: what PrepareCandidate is told of the attempt before,
// and what only a main chat (ChatFailover) gets.

func chatFailoverPool(t *testing.T) *accounts.Table {
	t.Helper()
	pool := accounts.New()
	for _, id := range []string{"first", "second"} {
		if err := pool.Add(accounts.Account{ID: id, Brand: "claude", Command: "claude", ConfigPath: t.TempDir(), Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	return pool
}

func describeRetry(r *StreamRetry) string {
	if r == nil {
		return "-"
	}
	return fmt.Sprintf("%s/%t", r.AccountID, r.RateLimited)
}

func TestRouteStreamTellsTheCandidateAboutTheAttemptBefore(t *testing.T) {
	for _, chat := range []bool{false, true} {
		t.Run(fmt.Sprintf("chat=%t", chat), func(t *testing.T) {
			exec := newFakeStreamExecutor()
			exec.eventsByAccount["first"] = []StreamEvent{{Type: "session", CLISessionID: "p1"}}
			exec.byAccount["first"] = Result{ExitCode: 1, Stderr: "rate limit exceeded"}
			exec.eventsByAccount["second"] = []StreamEvent{{Type: "session", CLISessionID: "p2"}, {Type: "text", Delta: "ok"}, {Type: "done"}}
			r := New(chatFailoverPool(t), exec, receipt.NewWriter(t.TempDir()))
			var seen []string
			onEvent, got := collectEvents()
			err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi", ChatFailover: chat,
				PrepareCandidate: func(_ context.Context, c StreamCandidate) (PreparedStream, error) {
					seen = append(seen, c.Account.ID+":"+describeRetry(c.Retry))
					return PreparedStream{Args: c.Args, WorkDir: c.WorkDir}, nil
				}}, onEvent)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(seen, " ") != "first:- second:first/true" {
				t.Fatalf("candidates saw %v", seen)
			}
			var types []string
			for _, e := range *got {
				types = append(types, e.Type)
			}
			want := "session session text done"
			if chat {
				want = "session account_switch session text done"
			}
			if strings.Join(types, " ") != want {
				t.Fatalf("events %v, want %s", types, want)
			}
			if chat {
				sw := (*got)[1]
				if sw.FromAccount != "first" || sw.ToAccount != "second" || sw.ErrorClass != "rate_limited" ||
					sw.Message != "Hesap değişti: first → second (hız sınırı)" {
					t.Fatalf("account_switch = %+v", sw)
				}
			}
		})
	}
}

// A failure that is not a limit is named too (RateLimited false), with no
// account_switch.
func TestRouteStreamRetryAfterAnotherFailure(t *testing.T) {
	exec := newFakeStreamExecutor()
	exec.byAccount["first"] = Result{ExitCode: 1, Stderr: "boom"}
	exec.eventsByAccount["second"] = []StreamEvent{{Type: "text", Delta: "ok"}, {Type: "done"}}
	r := New(chatFailoverPool(t), exec, receipt.NewWriter(t.TempDir()))
	var seen []string
	onEvent, got := collectEvents()
	if err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi", ChatFailover: true,
		PrepareCandidate: func(_ context.Context, c StreamCandidate) (PreparedStream, error) {
			seen = append(seen, c.Account.ID+":"+describeRetry(c.Retry))
			return PreparedStream{Args: c.Args, WorkDir: c.WorkDir}, nil
		}}, onEvent); err != nil {
		t.Fatal(err)
	}
	if strings.Join(seen, " ") != "first:- second:first/false" {
		t.Fatalf("candidates saw %v", seen)
	}
	for _, e := range *got {
		if e.Type == "account_switch" {
			t.Fatalf("account_switch after a non-limit failure: %+v", *got)
		}
	}
}

// Every account limited, no wait: a main chat gets the one usage limit error
// (the last account's) and a nil error; any other caller the bare sentinel,
// as before.
func TestRouteStreamExhaustionEndsAChatWithTheLimitError(t *testing.T) {
	for _, chat := range []bool{false, true} {
		t.Run(fmt.Sprintf("chat=%t", chat), func(t *testing.T) {
			exec := newFakeStreamExecutor()
			exec.byAccount["first"] = Result{ExitCode: 1, Stderr: "rate limit exceeded"}
			exec.byAccount["second"] = Result{ExitCode: 1, Stderr: "rate limit exceeded"}
			r := New(chatFailoverPool(t), exec, receipt.NewWriter(t.TempDir()), WithCooldown(time.Minute))
			onEvent, got := collectEvents()
			err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi", ChatFailover: chat}, onEvent)
			if !chat {
				if err != ErrNoAvailableAccount || len(*got) != 0 {
					t.Fatalf("err %v events %+v", err, *got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var errs []StreamEvent
			for _, e := range *got {
				if e.Type == "error" {
					errs = append(errs, e)
				}
			}
			if len(errs) != 1 || errs[0].Code != CodeUsageLimit || !errs[0].Terminal || errs[0].Account != "second" ||
				errs[0].HasFallback == nil || *errs[0].HasFallback || errs[0].RetrySource != RetrySourceEstimate {
				t.Fatalf("events %+v", *got)
			}
		})
	}
}

// AllRateLimited: true while every attempt of the call so far was a usage
// limit; one other failure ends it for the rest of the call.
func TestRouteStreamRetryTellsALimitChain(t *testing.T) {
	describe := func(r *StreamRetry) string {
		if r == nil {
			return "-"
		}
		return fmt.Sprintf("%s/%t/%t", r.AccountID, r.RateLimited, r.AllRateLimited)
	}
	limit := Result{ExitCode: 1, Stderr: "rate limit exceeded"}
	for name, tc := range map[string]struct {
		results map[string]Result
		want    string
	}{
		"limits only": {
			results: map[string]Result{"a1": limit, "a2": limit},
			want:    "a1:- a2:a1/true/true a3:a2/true/true",
		},
		"another failure in between": {
			results: map[string]Result{"a1": limit, "a2": {ExitCode: 1, Stderr: "boom"}, "a3": limit},
			want:    "a1:- a2:a1/true/true a3:a2/false/false a4:a3/true/false",
		},
	} {
		t.Run(name, func(t *testing.T) {
			pool := accounts.New()
			for _, id := range []string{"a1", "a2", "a3", "a4"} {
				if err := pool.Add(accounts.Account{ID: id, Brand: "claude", Command: "claude", ConfigPath: t.TempDir(), Active: true}); err != nil {
					t.Fatal(err)
				}
			}
			exec := newFakeStreamExecutor()
			for id, result := range tc.results {
				exec.byAccount[id] = result
			}
			r := New(pool, exec, receipt.NewWriter(t.TempDir()))
			var seen []string
			onEvent, _ := collectEvents()
			if err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi", ChatFailover: true,
				PrepareCandidate: func(_ context.Context, c StreamCandidate) (PreparedStream, error) {
					seen = append(seen, c.Account.ID+":"+describe(c.Retry))
					return PreparedStream{Args: c.Args, WorkDir: c.WorkDir}, nil
				}}, onEvent); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(seen, " "); got != tc.want {
				t.Fatalf("candidates saw %s, want %s", got, tc.want)
			}
		})
	}
}
