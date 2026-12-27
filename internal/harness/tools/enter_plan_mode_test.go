package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// H5.1f: the model's own way into plan mode.

// recordedEntry is an EnterPlanMode hook that records the reasons; err is
// what it answers (a record that could not be kept).
type recordedEntry struct {
	reasons []string
	err     error
}

func (r *recordedEntry) entered(_ context.Context, reason string) error {
	r.reasons = append(r.reasons, reason)
	return r.err
}

// A hook that could not keep the record past the turn: the turn's lock is
// closed all the same (it only narrows), and the result says plainly that plan
// mode holds in this process only - it does not pass as a full success.
func TestEnterPlanModeSaysWhenTheRecordFailed(t *testing.T) {
	lock := NewPlanLockOff()
	rec := recordedEntry{err: errors.New("disk dolu")}
	res := runEnter(t, NewEnterPlanMode(lock, rec.entered), `{"reason":"x"}`)
	if res.IsError || !lock.Locked() || len(rec.reasons) != 1 {
		t.Fatalf("%+v locked=%v reasons=%v", res, lock.Locked(), rec.reasons)
	}
	for _, want := range []string{PlanDirectiveTR, "plan modu bu süreçte açık", "kalıcı kaydedilemedi", "gateway yeniden başlarsa sürmeyebilir"} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("result lacks %q: %s", want, res.Output)
		}
	}
	if strings.Contains(res.Output, "sonraki turlarda da sürer") {
		t.Fatalf("result still promises the later turns: %s", res.Output)
	}
}

func runEnter(t *testing.T, tool Tool, input string) Result {
	t.Helper()
	reg := NewRegistry()
	reg.Register(tool)
	return reg.Dispatch(context.Background(), Call{ID: "enter-1", Name: ToolEnterPlanMode, Input: json.RawMessage(input)})
}

// The tool is not read-only (its tier is write: it changes the session's
// stored plan state), is a barrier (not parallel-safe), and its schema takes
// an optional reason only.
func TestEnterPlanModeShape(t *testing.T) {
	tool := NewEnterPlanMode(NewPlanLockOff(), nil)
	if tool.Name() != ToolEnterPlanMode || IsReadOnly(tool) || IsParallelSafe(tool) || TierOf(tool) != TierWrite {
		t.Fatalf("name %s readOnly %v parallel %v tier %s", tool.Name(), IsReadOnly(tool), IsParallelSafe(tool), TierOf(tool))
	}
	var schema struct {
		Properties map[string]any `json:"properties"`
		Required   []string       `json:"required"`
	}
	if err := json.Unmarshal(tool.Schema().Parameters, &schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	if len(schema.Required) != 0 || len(schema.Properties) != 1 || schema.Properties["reason"] == nil {
		t.Fatalf("schema %+v", schema)
	}
	// The refusing variant has the same bytes: the list does not change
	// between a turn that may enter and one that may not (N4).
	a, _ := json.Marshal(tool.Schema())
	b, _ := json.Marshal(NewEnterPlanMode(nil, nil).Schema())
	if string(a) != string(b) {
		t.Fatalf("schemas differ:\n%s\n%s", a, b)
	}
}

// Entering closes an open lock without asking anyone, tells the hook with the
// reason, and returns the plan directive.
func TestEnterPlanModeClosesTheLock(t *testing.T) {
	for _, tc := range []struct {
		name string
		lock func() *PlanLock
	}{
		{"off", NewPlanLockOff},
		{"approved", func() *PlanLock { l := &PlanLock{}; l.Open(); return l }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lock := tc.lock()
			var rec recordedEntry
			res := runEnter(t, NewEnterPlanMode(lock, rec.entered), `{"reason":"  geniş bir değişiklik  "}`)
			if res.IsError || !lock.Locked() {
				t.Fatalf("%+v locked=%v", res, lock.Locked())
			}
			if len(rec.reasons) != 1 || rec.reasons[0] != "geniş bir değişiklik" {
				t.Fatalf("hook %v", rec.reasons)
			}
			for _, want := range []string{"plan modu", "salt okunur", "ExitPlanMode", "sonraki turlarda da"} {
				if !strings.Contains(res.Output, want) {
					t.Fatalf("result lacks %q: %s", want, res.Output)
				}
			}
			if !strings.Contains(res.Output, PlanDirectiveTR) {
				t.Fatalf("result is not the directive: %s", res.Output)
			}
		})
	}
}

// The reason is optional and lenient: no input, an empty object, a reason
// that is not a string all enter; a long one is cut for the record.
func TestEnterPlanModeReasonIsOptional(t *testing.T) {
	for _, input := range []string{``, `{}`, `{"reason":3}`, `[]`, `{"reason":"` + strings.Repeat("ş", PlanReasonMaxChars+40) + `"}`} {
		lock := NewPlanLockOff()
		var rec recordedEntry
		res := runEnter(t, NewEnterPlanMode(lock, rec.entered), input)
		if res.IsError || !lock.Locked() || len(rec.reasons) != 1 || len([]rune(rec.reasons[0])) > PlanReasonMaxChars {
			t.Fatalf("%q: %+v locked=%v reasons=%v", input, res, lock.Locked(), rec.reasons)
		}
	}
}

// Already in plan mode: harmless, no hook, says so.
func TestEnterPlanModeAlreadyLocked(t *testing.T) {
	for _, withHook := range []bool{false, true} {
		lock := &PlanLock{}
		var rec recordedEntry
		var hook PlanEntered
		if withHook {
			hook = rec.entered
		}
		res := runEnter(t, NewEnterPlanMode(lock, hook), `{}`)
		if res.IsError || !strings.Contains(res.Output, "zaten plan modundasın") || !lock.Locked() || len(rec.reasons) != 0 {
			t.Fatalf("hook=%v: %+v reasons=%v", withHook, res, rec.reasons)
		}
	}
}

// Nobody to approve a plan (no lock, or no hook: a headless or automatic
// turn): refused with a pointer back to the task; no lock is closed.
func TestEnterPlanModeWithoutAPersonRefuses(t *testing.T) {
	lock := NewPlanLockOff()
	for _, tool := range []Tool{NewEnterPlanMode(nil, nil), NewEnterPlanMode(lock, nil), NewEnterPlanMode(nil, (&recordedEntry{}).entered)} {
		res := runEnter(t, tool, `{"reason":"x"}`)
		if !res.IsError || !strings.Contains(res.Output, "plan onaylayacak kullanıcı yok") {
			t.Fatalf("%+v", res)
		}
	}
	if lock.Locked() {
		t.Fatal("the lock closed without a person")
	}
}

// The lock's states: the zero value is locked (H3.6g), an off lock is not and
// ExitPlanMode refuses on it as out of plan mode; once entered, ExitPlanMode
// asks; once approved, it says so.
func TestPlanLockStates(t *testing.T) {
	var nilLock *PlanLock
	if nilLock.Locked() || nilLock.Enter() {
		t.Fatal("nil lock")
	}
	if !(&PlanLock{}).Locked() {
		t.Fatal("zero value is not locked")
	}
	off := NewPlanLockOff()
	if off.Locked() {
		t.Fatal("off lock is locked")
	}
	var got []recordedPlan
	exit := NewExitPlanMode(planApproverOf(PlanVerdict{Approved: true}, nil, &got), off)
	if res := runPlan(t, exit, `{"plan":"yaz"}`); !res.IsError || !strings.Contains(res.Output, "plan modu bu turda kapalı") || len(got) != 0 {
		t.Fatalf("exit on an off lock: %+v asked=%d", res, len(got))
	}
	if !off.Enter() || !off.Locked() || off.Enter() {
		t.Fatal("enter")
	}
	if res := runPlan(t, exit, `{"plan":"yaz"}`); res.IsError || len(got) != 1 || off.Locked() {
		t.Fatalf("exit after entering: %+v asked=%d locked=%v", res, len(got), off.Locked())
	}
	if res := runPlan(t, exit, `{"plan":"yaz"}`); res.IsError || !strings.Contains(res.Output, "zaten onaylandı") || len(got) != 1 {
		t.Fatalf("exit after approval: %+v", res)
	}
}
