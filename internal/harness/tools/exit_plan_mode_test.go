package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type recordedPlan struct {
	callID string
	input  string
}

func planApproverOf(verdict PlanVerdict, err error, got *[]recordedPlan) PlanApprover {
	return PlanApproverFunc(func(_ context.Context, callID string, input json.RawMessage) (PlanVerdict, error) {
		*got = append(*got, recordedPlan{callID, string(input)})
		return verdict, err
	})
}

func runPlan(t *testing.T, tool Tool, input string) Result {
	t.Helper()
	reg := NewRegistry()
	reg.Register(tool)
	return reg.Dispatch(context.Background(), Call{ID: "call-1", Name: ToolExitPlanMode, Input: json.RawMessage(input)})
}

func TestExitPlanModeShape(t *testing.T) {
	tool := NewExitPlanMode(nil, &PlanLock{})
	if tool.Name() != ToolExitPlanMode || !IsReadOnly(tool) || IsParallelSafe(tool) {
		t.Fatalf("name %s readOnly %v parallel %v", tool.Name(), IsReadOnly(tool), IsParallelSafe(tool))
	}
	var schema map[string]any
	if err := json.Unmarshal(tool.Schema().Parameters, &schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	if req, _ := schema["required"].([]any); len(req) != 1 || req[0] != "plan" {
		t.Fatalf("required %v", schema["required"])
	}
}

// An empty or missing plan is the model's error, and no card is raised.
func TestExitPlanModeEmptyPlan(t *testing.T) {
	for _, input := range []string{`{}`, `{"plan":""}`, `{"plan":"   \n"}`, `[]`, `{"plan":3}`} {
		var got []recordedPlan
		lock := &PlanLock{}
		res := runPlan(t, NewExitPlanMode(planApproverOf(PlanVerdict{Approved: true}, nil, &got), lock), input)
		if !res.IsError || !strings.Contains(res.Output, "plan metnini ver") || len(got) != 0 || !lock.Locked() {
			t.Fatalf("%s: %+v asked=%d locked=%v", input, res, len(got), lock.Locked())
		}
	}
}

func TestExitPlanModeTooLong(t *testing.T) {
	var got []recordedPlan
	res := runPlan(t, NewExitPlanMode(planApproverOf(PlanVerdict{Approved: true}, nil, &got), &PlanLock{}),
		`{"plan":"`+strings.Repeat("ş", PlanMaxChars+1)+`"}`)
	if !res.IsError || !strings.Contains(res.Output, "çok uzun") || len(got) != 0 {
		t.Fatalf("%+v", res.Output[:80])
	}
}

// The card gets {"plan": ...} (the plan card's input.plan) and the call's id;
// an approval opens the lock.
func TestExitPlanModeApproval(t *testing.T) {
	for _, accept := range []bool{false, true} {
		var got []recordedPlan
		lock := &PlanLock{}
		res := runPlan(t, NewExitPlanMode(planApproverOf(PlanVerdict{Approved: true, AcceptEdits: accept}, nil, &got), lock),
			`{"plan":"  1. oku\n2. yaz  ","extra":true}`)
		if res.IsError || !strings.Contains(res.Output, "onayladı") || lock.Locked() {
			t.Fatalf("%+v locked=%v", res, lock.Locked())
		}
		if strings.Contains(res.Output, "onay sormadan") != accept {
			t.Fatalf("acceptEdits=%v: %s", accept, res.Output)
		}
		if len(got) != 1 || got[0].callID != "call-1" || got[0].input != `{"plan":"1. oku\n2. yaz"}` {
			t.Fatalf("asked %+v", got)
		}
	}
}

// A rejection keeps the lock shut and hands the model the person's note in
// an explicit frame; an error is an error result; an open lock asks no one.
func TestExitPlanModeRejectionAndErrors(t *testing.T) {
	var got []recordedPlan
	lock := &PlanLock{}
	res := runPlan(t, NewExitPlanMode(planApproverOf(PlanVerdict{Note: "  önce test yaz %s  "}, nil, &got), lock), `{"plan":"yaz"}`)
	if !res.IsError || !lock.Locked() || !strings.Contains(res.Output, "reddetti") ||
		!strings.Contains(res.Output, "<<<\nönce test yaz %s\n>>>") {
		t.Fatalf("rejection %+v", res)
	}
	res = runPlan(t, NewExitPlanMode(planApproverOf(PlanVerdict{}, nil, &got), lock), `{"plan":"yaz"}`)
	if !res.IsError || strings.Contains(res.Output, "notu") {
		t.Fatalf("rejection without a note %+v", res)
	}
	res = runPlan(t, NewExitPlanMode(planApproverOf(PlanVerdict{Approved: true}, errors.New("tur bitti"), &got), lock), `{"plan":"yaz"}`)
	if !res.IsError || !lock.Locked() || !strings.Contains(res.Output, "plan onayı alınamadı") {
		t.Fatalf("error %+v", res)
	}
	res = runPlan(t, NewExitPlanMode(nil, lock), `{"plan":"yaz"}`)
	if !res.IsError || !lock.Locked() {
		t.Fatalf("no approver %+v", res)
	}
	lock.Open()
	before := len(got)
	res = runPlan(t, NewExitPlanMode(planApproverOf(PlanVerdict{}, nil, &got), lock), `{"plan":"yaz"}`)
	if res.IsError || len(got) != before || !strings.Contains(res.Output, "zaten onaylandı") {
		t.Fatalf("open lock %+v", res)
	}
}

// H7.1e item 4 (live finding B9): after two rejections in a turn, the third
// ExitPlanMode is refused without a card: the model is told to wait for the
// person's feedback and end the turn (the last note again with it). The
// count is the turn's: a new turn's tool asks again.
// H7.1e fix round 1, finding 4 (native): the rejection count's check and the
// approval need no lock of their own because the loop runs the tool alone, in
// the order the model asked (a barrier: not parallel-safe). If it were ever
// declared parallel-safe, concurrent calls could pass the check together, as
// the bridge's did.
func TestExitPlanModeIsABarrier(t *testing.T) {
	if IsParallelSafe(NewExitPlanMode(nil, nil)) {
		t.Fatal("ExitPlanMode is parallel-safe: its count check and card would race")
	}
}

func TestExitPlanModeStopsAskingAfterTwoRejections(t *testing.T) {
	var got []recordedPlan
	lock := &PlanLock{}
	approver := planApproverOf(PlanVerdict{Note: "adımları kısalt"}, nil, &got)
	tool := NewExitPlanMode(approver, lock)
	for i := range PlanRejectLimit {
		res := runPlan(t, tool, `{"plan":"yaz"}`)
		if !res.IsError || !strings.Contains(res.Output, "reddetti") || !strings.Contains(res.Output, "adımları kısalt") || len(got) != i+1 {
			t.Fatalf("rejection %d: %+v, %d cards", i+1, res, len(got))
		}
	}
	res := runPlan(t, tool, `{"plan":"yaz"}`)
	if !res.IsError || len(got) != PlanRejectLimit || !lock.Locked() {
		t.Fatalf("third call %+v, %d cards", res, len(got))
	}
	for _, want := range []string{PlanRejectedTooOftenTR, "<<<\nadımları kısalt\n>>>"} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("third call lacks %q: %s", want, res.Output)
		}
	}
	if !strings.Contains(PlanRejectedTooOftenTR, "iki kez reddedildi") || !strings.Contains(PlanRejectedTooOftenTR, "turu şimdi bitir") {
		t.Fatalf("message %q", PlanRejectedTooOftenTR)
	}
	// An invalid call is no rejection and asks nobody either way.
	if res := runPlan(t, tool, `{"plan":""}`); !res.IsError || strings.Contains(res.Output, PlanRejectedTooOftenTR) {
		t.Fatalf("empty plan %+v", res)
	}
	// The next turn builds its tool anew: it asks again.
	if res := runPlan(t, NewExitPlanMode(approver, &PlanLock{}), `{"plan":"yaz"}`); !strings.Contains(res.Output, "reddetti") || len(got) != PlanRejectLimit+1 {
		t.Fatalf("next turn %+v, %d cards", res, len(got))
	}
	// A failed ask is no rejection.
	failing := NewExitPlanMode(planApproverOf(PlanVerdict{}, errors.New("tur bitti"), &got), &PlanLock{})
	for range PlanRejectLimit + 1 {
		if res := runPlan(t, failing, `{"plan":"yaz"}`); !strings.Contains(res.Output, "plan onayı alınamadı") {
			t.Fatalf("failed ask %+v", res)
		}
	}
}

func TestPlanLockZeroValueAndNil(t *testing.T) {
	var nilLock *PlanLock
	if nilLock.Locked() {
		t.Fatal("nil lock locks")
	}
	l := &PlanLock{}
	if !l.Locked() {
		t.Fatal("zero lock is open")
	}
	l.Open()
	if l.Locked() {
		t.Fatal("opened lock still locked")
	}
}

// H5.1d: on a turn out of plan mode a chat with a plan switch keeps
// ExitPlanMode in its list, the same bytes, so flipping the switch does not
// change the tool definitions; a call is refused with a pointer, no card.
func TestExitPlanModeOutsidePlan(t *testing.T) {
	off := NewExitPlanModeOutsidePlan()
	on := NewExitPlanMode(planApproverOf(PlanVerdict{Approved: true}, nil, &[]recordedPlan{}), &PlanLock{})
	a, _ := json.Marshal(off.Schema())
	b, _ := json.Marshal(on.Schema())
	if string(a) != string(b) || off.Name() != ToolExitPlanMode || !IsReadOnly(off) || IsParallelSafe(off) {
		t.Fatalf("outside-plan tool differs: %s vs %s", a, b)
	}
	res := runPlan(t, off, `{"plan":"1. yaz"}`)
	if !res.IsError || !strings.Contains(res.Output, "plan modu bu turda kapalı") {
		t.Fatalf("result %+v", res)
	}
}

// The plan lock's refusal names what plan mode allows and, for a shell call,
// why this one is not read-only.
func TestPlanLockedMessage(t *testing.T) {
	if PlanLockedMessage("") != PlanLockedTR {
		t.Fatal("no reason should be the plain text")
	}
	msg := PlanLockedMessage("yönlendirme")
	for _, want := range []string{"plan modu açık", "salt okunur", "git status", "ExitPlanMode", "salt okunur sayılmadı: yönlendirme"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("%q lacks %q", msg, want)
		}
	}
}
