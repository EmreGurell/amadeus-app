package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// H7.2c: ScheduleWakeup, "wake me in this chat in so long".

var wakeNow = time.Date(2026, 12, 12, 11, 0, 0, 0, time.UTC)

type wakeRig struct {
	host    *WakeupHost
	cards   []goalCard
	answer  bool
	armed   []WakeupRequest
	armErr  error
	replace bool
	notices []Notice
}

func newWakeRig() *wakeRig {
	r := &wakeRig{answer: true}
	istanbul, _ := time.LoadLocation("Europe/Istanbul")
	r.host = &WakeupHost{
		SessionID: "chat-a", Person: true, Local: true, Zone: istanbul,
		Confirm: func(_ context.Context, call Call, summary string) (bool, string) {
			r.cards = append(r.cards, goalCard{call, summary})
			if !r.answer {
				return false, "kullanıcı bu çağrıyı reddetti"
			}
			return true, ""
		},
		Arm: func(_ context.Context, req WakeupRequest) (WakeupResult, error) {
			r.armed = append(r.armed, req)
			if r.armErr != nil {
				return WakeupResult{}, r.armErr
			}
			return WakeupResult{At: wakeNow.Add(req.Delay), Replaced: r.replace}, nil
		},
		Notice: func(_ context.Context, n Notice) error { r.notices = append(r.notices, n); return nil },
		Now:    func() time.Time { return wakeNow },
	}
	return r
}

func (r *wakeRig) run(input string) Result {
	return NewScheduleWakeup(r.host).Execute(context.Background(), json.RawMessage(input))
}

const okWake = `{"delay_seconds":600,"reason":"build bitmesini bekle","prompt":"Build bitti mi bak; bittiyse testleri koş."}`

func wakeOutput(t *testing.T, res Result) map[string]any {
	t.Helper()
	if res.IsError {
		t.Fatalf("error result: %s", res.Output)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		t.Fatalf("%v: %s", err, res.Output)
	}
	return out
}

func TestScheduleWakeupIsAWriteTool(t *testing.T) {
	tool := NewScheduleWakeup(nil)
	if tool.Name() != ToolScheduleWakeup || ToolScheduleWakeup != "ScheduleWakeup" || TierOf(tool) != TierWrite || IsReadOnly(tool) {
		t.Fatalf("%s tier %s", tool.Name(), TierOf(tool))
	}
	if !IsWakeupWriteTool(ToolScheduleWakeup) || IsWakeupWriteTool(ToolCronCreate) {
		t.Fatal("IsWakeupWriteTool")
	}
	var schema map[string]any
	if err := json.Unmarshal(tool.Schema().Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	props := schema["properties"].(map[string]any)
	for _, k := range []string{"delay_seconds", "reason", "prompt"} {
		if props[k] == nil {
			t.Errorf("no %s", k)
		}
	}
	if schema["additionalProperties"] != false {
		t.Error("extra keys are allowed")
	}
	if !strings.Contains(tool.Schema().Description, "60") {
		t.Errorf("the description does not give the 60 s floor: %s", tool.Schema().Description)
	}
}

func TestScheduleWakeupPersonApprovesAndItIsArmed(t *testing.T) {
	r := newWakeRig()
	out := wakeOutput(t, r.run(okWake))
	if len(r.cards) != 1 || len(r.armed) != 1 {
		t.Fatalf("cards %d, armed %d", len(r.cards), len(r.armed))
	}
	if r.cards[0].call.Name != ToolScheduleWakeup {
		t.Fatalf("card call %q", r.cards[0].call.Name)
	}
	if got := r.armed[0]; got.Delay != 10*time.Minute || got.Chain != 1 || got.Reason != "build bitmesini bekle" || got.Prompt != "Build bitti mi bak; bittiyse testleri koş." {
		t.Fatalf("armed %+v", got)
	}
	if out["wake_at"] != "2026-12-12T11:10:00Z" || out["replaced"] != false || out["chain"] != "1/5" {
		t.Fatalf("result %v", out)
	}
}

func TestScheduleWakeupCardSaysEverythingThePersonDecidesOn(t *testing.T) {
	r := newWakeRig()
	prompt := "Satır bir.\nSatır iki: sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789 kullanma. " + strings.Repeat("uzun ", 100) + "SON"
	body, _ := json.Marshal(map[string]any{"delay_seconds": 600, "reason": "build bitmesini bekle", "prompt": prompt})
	r.run(string(body))
	card := r.cards[0].summary
	for _, want := range []string{
		"build bitmesini bekle", "10 dakika sonra", "14:10", "Yalnız bu bilgisayar açıkken çalışır", "1 saat içinde açılırsa bir kez çalışır",
		"en çok 4 kez daha uyandırabilir", "Satır bir.", "SON",
	} {
		if !strings.Contains(card, want) {
			t.Errorf("the card lacks %q:\n%s", want, card)
		}
	}
	if strings.Contains(card, "sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789") {
		t.Errorf("a key reached the card:\n%s", card)
	}
	// The card is Turkish and says where it runs on a server.
	r2 := newWakeRig()
	r2.host.Local = false
	r2.run(okWake)
	if c := r2.cards[0].summary; !strings.Contains(c, "Sunucuda çalışır") || strings.Contains(c, "Mac") {
		t.Errorf("server card:\n%s", c)
	}
}

func TestScheduleWakeupDeclinedSchedulesNothing(t *testing.T) {
	r := newWakeRig()
	r.answer = false
	res := r.run(okWake)
	if !res.IsError || res.Code != CodeApprovalDenied || len(r.armed) != 0 || len(r.notices) != 0 {
		t.Fatalf("%+v armed %d notices %d", res, len(r.armed), len(r.notices))
	}
}

func TestScheduleWakeupNoticeNamesReasonAndLocalTime(t *testing.T) {
	r := newWakeRig()
	r.run(okWake)
	if len(r.notices) != 1 || r.notices[0].Message != "build bitmesini bekle: 14:10'te uyanacak" {
		t.Fatalf("%+v", r.notices)
	}
	// Another day says the day.
	r = newWakeRig()
	r.run(`{"delay_seconds":86400,"reason":"yarına","prompt":"p"}`)
	if got := r.notices[0].Message; got != "yarına: 13 Aralık 14:00'te uyanacak" {
		t.Fatalf("%q", got)
	}
	// Without a zone it is UTC, and says so.
	r = newWakeRig()
	r.host.Zone = nil
	r.run(okWake)
	if got := r.notices[0].Message; got != "build bitmesini bekle: 11:10 UTC'de uyanacak" {
		t.Fatalf("%q", got)
	}
}

func TestScheduleWakeupAskedAgainTellsItReplacedTheOld(t *testing.T) {
	r := newWakeRig()
	r.replace = true
	out := wakeOutput(t, r.run(okWake))
	if out["replaced"] != true {
		t.Fatalf("%v", out)
	}
}

func TestScheduleWakeupInputIsChecked(t *testing.T) {
	long := strings.Repeat("ş", 2001)
	for name, input := range map[string]string{
		"no delay":      `{"reason":"r","prompt":"p"}`,
		"59 s":          `{"delay_seconds":59,"reason":"r","prompt":"p"}`,
		"over a day":    `{"delay_seconds":86401,"reason":"r","prompt":"p"}`,
		"fraction":      `{"delay_seconds":60.5,"reason":"r","prompt":"p"}`,
		"string delay":  `{"delay_seconds":"600","reason":"r","prompt":"p"}`,
		"no reason":     `{"delay_seconds":600,"prompt":"p"}`,
		"blank reason":  `{"delay_seconds":600,"reason":"   ","prompt":"p"}`,
		"long reason":   `{"delay_seconds":600,"reason":"` + strings.Repeat("a", 201) + `","prompt":"p"}`,
		"no prompt":     `{"delay_seconds":600,"reason":"r"}`,
		"blank prompt":  `{"delay_seconds":600,"reason":"r","prompt":" \n "}`,
		"long prompt":   `{"delay_seconds":600,"reason":"r","prompt":"` + long + `"}`,
		"unknown key":   `{"delay_seconds":600,"reason":"r","prompt":"p","chain":1}`,
		"not an object": `[]`,
	} {
		r := newWakeRig()
		res := r.run(input)
		if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") || len(r.cards) != 0 || len(r.armed) != 0 {
			t.Errorf("%s: %+v cards %d armed %d", name, res, len(r.cards), len(r.armed))
		}
	}
	// The bounds themselves are fine.
	for _, input := range []string{
		`{"delay_seconds":60,"reason":"r","prompt":"p"}`, `{"delay_seconds":86400,"reason":"r","prompt":"p"}`,
		`{"delay_seconds":600.0,"reason":"r","prompt":"p"}`,
		`{"delay_seconds":600,"reason":"` + strings.Repeat("ş", 200) + `","prompt":"` + strings.Repeat("ş", 2000) + `"}`,
	} {
		if res := newWakeRig().run(input); res.IsError {
			t.Errorf("%s: %s", input, res.Output)
		}
	}
}

func TestScheduleWakeupWithNobodyReadingRefusesAndSaysWhy(t *testing.T) {
	// A turn the gateway started itself that is not a wakeup's: a goal's
	// continuation, an automatic resume.
	r := newWakeRig()
	r.host.Person, r.host.Confirm = false, nil
	res := r.run(okWake)
	if !res.IsError || !strings.HasPrefix(res.Output, ClassDenied+":") || len(r.armed) != 0 || !strings.Contains(res.Output, "kullanıcı yok") {
		t.Fatalf("%+v", res)
	}
	r = newWakeRig()
	r.host.Person, r.host.Confirm, r.host.Refusal = false, nil, "hedef turu"
	res = r.run(okWake)
	if !res.IsError || len(r.armed) != 0 || !strings.Contains(res.Output, "hedef turu") {
		t.Fatalf("%+v", res)
	}
	// A person's turn without a way to ask is no turn to schedule on either.
	r = newWakeRig()
	r.host.Confirm = nil
	if res := r.run(okWake); !res.IsError || len(r.armed) != 0 {
		t.Fatalf("%+v", res)
	}
}

func TestScheduleWakeupInsideTheChainNeedsNoCardAndCounts(t *testing.T) {
	for chain := 1; chain < WakeupMaxChain; chain++ {
		r := newWakeRig()
		r.host.Person, r.host.Confirm, r.host.Chain = false, nil, chain
		out := wakeOutput(t, r.run(okWake))
		if len(r.cards) != 0 || len(r.armed) != 1 || r.armed[0].Chain != chain+1 {
			t.Fatalf("chain %d: cards %d armed %+v", chain, len(r.cards), r.armed)
		}
		if want := strings.Join([]string{string(rune('0' + chain + 1)), "5"}, "/"); out["chain"] != want {
			t.Fatalf("chain %d: %v", chain, out["chain"])
		}
		if len(r.notices) != 1 {
			t.Fatalf("chain %d: notices %d", chain, len(r.notices))
		}
	}
}

func TestScheduleWakeupFifthWakeupTurnRefuses(t *testing.T) {
	r := newWakeRig()
	r.host.Person, r.host.Confirm, r.host.Chain = false, nil, WakeupMaxChain
	res := r.run(okWake)
	if !res.IsError || !strings.HasPrefix(res.Output, ClassDenied+":") || len(r.armed) != 0 || len(r.cards) != 0 {
		t.Fatalf("%+v", res)
	}
	for _, want := range []string{"5", "art arda", "kullanıcı"} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("the refusal does not say %q: %s", want, res.Output)
		}
	}
}

func TestScheduleWakeupArmFailureIsToldCleanly(t *testing.T) {
	r := newWakeRig()
	r.armErr = errors.New("write /Users/someone/.amadeus/chat-wakeup/x.json: permission denied")
	res := r.run(okWake)
	if !res.IsError || strings.Contains(res.Output, "/Users/") || len(r.notices) != 0 {
		t.Fatalf("%+v notices %d", res, len(r.notices))
	}
}

func TestScheduleWakeupWithoutHostRefuses(t *testing.T) {
	res := NewScheduleWakeup(nil).Execute(context.Background(), json.RawMessage(okWake))
	if !res.IsError || !strings.HasPrefix(res.Output, ClassDenied+":") {
		t.Fatalf("%+v", res)
	}
	res = NewScheduleWakeup(&WakeupHost{}).Execute(context.Background(), json.RawMessage(okWake))
	if !res.IsError || !strings.HasPrefix(res.Output, ClassDenied+":") {
		t.Fatalf("%+v", res)
	}
}

func TestScheduleWakeupShownInputMasksTheNoteAndReason(t *testing.T) {
	tool := NewScheduleWakeup(nil)
	in := json.RawMessage(`{"delay_seconds":600,"reason":"anahtar sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789","prompt":"kullan sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789 ile","zzz":"gizli"}`)
	shown := string(tool.(ShownInputTool).ShownInput(in))
	if strings.Contains(shown, "sk-ant-api03") || strings.Contains(shown, "gizli") || !strings.Contains(shown, "600") {
		t.Fatalf("%s", shown)
	}
	if got := string(ShownCallInput(ToolScheduleWakeup, in)); got != shown {
		t.Fatalf("by name: %s", got)
	}
	if got := string(tool.(ShownInputTool).ShownInput(json.RawMessage(`[1,2]`))); got != "{}" {
		t.Fatalf("%s", got)
	}
}
