package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// H6.3a fix round 3 (G1): a search that returned a result hands it over at once
// and frees its place; the worker's own turn ends by itself. The cleanup that
// follows waits a bounded time for it to be idle, stops it only when it is not,
// and runs in the background where a test (and the shutdown) can wait for it.

func (r *exploreRig) cleanupDone(t *testing.T) {
	t.Helper()
	done := make(chan struct{})
	go func() { r.cfg.Gate.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("arka plan temizliği bitmedi")
	}
}

func TestExploreSuccessReturnsAtOnceAndNeverStopsAWorkerThatEndsByItself(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "ok"}, claudeAcc("c1"))
	rig.fake.busyFor = 600 * time.Millisecond // the worker's turn is still winding down
	rig.cfg.IdleGrace = 5 * time.Second
	start := time.Now()
	out, res := rig.call(t, `{"query":"q"}`)
	if out.Status != ExploreStatusOK || res.IsError {
		t.Fatalf("%s", res.Output)
	}
	if took := time.Since(start); took >= 550*time.Millisecond {
		t.Fatalf("sonuç işçinin bitmesini bekledi: %v", took)
	}
	if rig.cfg.Gate.Running("chat-1") != 0 {
		t.Fatal("yer hemen bırakılmadı")
	}
	d := rig.fake.calls[0]
	// Still seated and live while the worker winds down; nothing stopped it.
	rig.fake.mu.Lock()
	stops := len(rig.fake.stops)
	rig.fake.mu.Unlock()
	if stops != 0 {
		t.Fatalf("başarılı arama işçiyi durdurdu: %v", rig.fake.stops)
	}
	if !rig.cfg.Gate.Live(d.SessionID) {
		t.Fatal("işçi bitmeden canlı işareti kalktı")
	}
	rig.cleanupDone(t)
	if len(rig.fake.stops) != 0 {
		t.Fatalf("kendiliğinden biten işçi durduruldu: %v", rig.fake.stops)
	}
	if rig.cfg.Gate.Live(d.SessionID) {
		t.Fatal("temizlikten sonra canlı işareti kaldı")
	}
	if p, ok, _ := rig.store.ParticipantForSession(context.Background(), d.SessionID); !ok || p.LeftAt == nil {
		t.Fatalf("işçi odadan ayrılmadı: %+v", p)
	}
	if row, found, _ := rig.store.ResultFor(context.Background(), p0(rig, d.SessionID), d.AgentID); !found || !row.Collected {
		t.Fatalf("sonuç toplanmış sayılmadı: %+v", row)
	}
}

func p0(rig *exploreRig, session string) string {
	id, _, _ := rig.store.RoomForSession(context.Background(), session)
	return id
}

// A worker that does not end within the grace is stopped then, with Explore's
// own reason, and not before.
func TestExploreWorkerThatDoesNotEndIsStoppedAfterTheGrace(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "ok"}, claudeAcc("c1"))
	rig.fake.busyUntilStop = true
	rig.cfg.IdleGrace = 300 * time.Millisecond
	start := time.Now()
	out, _ := rig.call(t, `{"query":"q"}`)
	if out.Status != ExploreStatusOK {
		t.Fatalf("%+v", out)
	}
	if time.Since(start) > 250*time.Millisecond {
		t.Fatalf("çağrı temizliği bekledi: %v", time.Since(start))
	}
	rig.fake.mu.Lock()
	early := len(rig.fake.stops)
	rig.fake.mu.Unlock()
	if early != 0 {
		t.Fatal("işçi süre dolmadan durduruldu")
	}
	rig.cleanupDone(t)
	if len(rig.fake.stops) != 1 {
		t.Fatalf("durdurma sayısı %d, beklenen 1", len(rig.fake.stops))
	}
	if len(rig.fake.reasons) != 1 || !strings.Contains(rig.fake.reasons[0], "arama") || strings.Contains(rig.fake.reasons[0], "kullanıcı") {
		t.Fatalf("durdurma nedeni: %q", rig.fake.reasons)
	}
	d := rig.fake.calls[0]
	if p, ok, _ := rig.store.ParticipantForSession(context.Background(), d.SessionID); !ok || p.LeftAt == nil {
		t.Fatalf("işçi odadan ayrılmadı: %+v", p)
	}
}

// The worker that handed its result in cannot make another tool call.
func TestExploreWorkerCannotCallAToolAfterItsResult(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "ok"}, claudeAcc("c1"))
	rig.fake.busyUntilStop = true
	rig.cfg.IdleGrace = 800 * time.Millisecond
	rig.call(t, `{"query":"q"}`)
	d := rig.fake.calls[0]
	if !rig.cfg.Gate.Live(d.SessionID) {
		t.Fatal("grace içinde canlı değil")
	}
	reg := NewExploreWorkerRegistry(ExploreWorkerConfig{Workdir: rig.wd, Store: rig.store, SessionID: d.SessionID, Schema: "{}", Gate: rig.cfg.Gate, Steps: 20})
	for _, name := range []string{ToolRead, ToolGrep, ToolGlob, ToolReturnResult} {
		r := reg.Dispatch(context.Background(), Call{ID: "1", Name: name, Input: json.RawMessage(`{"path":"a.go","pattern":"Hello"}`)})
		if !r.IsError || !strings.Contains(r.Output, "arama bitti") {
			t.Fatalf("%s sonuçtan sonra çalıştı: %s", name, r.Output)
		}
	}
	rig.cleanupDone(t)
}

// The gateway's shutdown does not wait out the grace: the stop is made at once
// and nothing is left running.
func TestExploreShutdownEndsTheGraceAtOnce(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "ok"}, claudeAcc("c1"))
	rig.fake.busyUntilStop = true
	rig.cfg.IdleGrace = time.Hour
	rig.call(t, `{"query":"q"}`)
	start := time.Now()
	rig.cfg.Gate.Shutdown(3 * time.Second)
	if time.Since(start) > 2*time.Second {
		t.Fatalf("kapanış temizliği beklemeye gömüldü: %v", time.Since(start))
	}
	if len(rig.fake.stops) != 1 || len(rig.fake.reasons) != 1 || !strings.Contains(rig.fake.reasons[0], "kapan") {
		t.Fatalf("stops=%v reasons=%q", rig.fake.stops, rig.fake.reasons)
	}
	d := rig.fake.calls[0]
	if p, ok, _ := rig.store.ParticipantForSession(context.Background(), d.SessionID); !ok || p.LeftAt == nil {
		t.Fatalf("işçi odadan ayrılmadı: %+v", p)
	}
	// After the shutdown a new cleanup runs on the spot, never in a goroutine
	// that nobody waits for.
	rig2 := newExploreRig(t, map[string]string{"c1": "ok"}, claudeAcc("c1"))
	rig2.cfg.Gate.Shutdown(time.Second)
	rig2.cfg.IdleGrace = time.Hour
	rig2.fake.busyUntilStop = true
	rig2.call(t, `{"query":"q"}`)
	if len(rig2.fake.stops) != 1 {
		t.Fatalf("kapanıştan sonra temizlik arka plana bırakıldı: %v", rig2.fake.stops)
	}
}

// The stop of a search that did not succeed names Explore's own reason, never the
// person's.
func TestExploreStopReasonsAreExploresOwn(t *testing.T) {
	// Time out.
	rig := newExploreRig(t, map[string]string{"c1": "hang"}, claudeAcc("c1"))
	rig.cfg.Timeouts = map[string]time.Duration{ExploreMedium: 250 * time.Millisecond}
	rig.call(t, `{"query":"q"}`)
	if len(rig.fake.reasons) == 0 || !strings.Contains(rig.fake.reasons[0], "süre") {
		t.Fatalf("zaman aşımı nedeni: %q", rig.fake.reasons)
	}
	// Main turn cancelled.
	rig = newExploreRig(t, map[string]string{"c1": "hang"}, claudeAcc("c1"))
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(150 * time.Millisecond); cancel() }()
	NewExplore(rig.cfg).Execute(ctx, json.RawMessage(`{"query":"q"}`))
	if len(rig.fake.reasons) == 0 || !strings.Contains(rig.fake.reasons[0], "iptal") {
		t.Fatalf("iptal nedeni: %q", rig.fake.reasons)
	}
	// A failed result (the worker is stopped at once, not given a grace).
	rig = newExploreRig(t, map[string]string{"c1": "bad"}, claudeAcc("c1"))
	rig.fake.busyUntilStop = true
	rig.call(t, `{"query":"q"}`)
	if len(rig.fake.reasons) == 0 || !strings.Contains(rig.fake.reasons[0], "hata") {
		t.Fatalf("hata nedeni: %q", rig.fake.reasons)
	}
	for _, reasons := range [][]string{rig.fake.reasons} {
		for _, r := range reasons {
			if strings.Contains(r, "kullanıcı") {
				t.Fatalf("neden kişinin durdurması gibi yazıldı: %q", r)
			}
		}
	}
}

// The time-out path in full: the worker is stopped, the partial text comes back,
// the place is free and the worker is seated out (item 3 of the round).
func TestExploreTimeoutStopsFreesThePlaceAndSeatsTheWorkerOut(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "hang"}, claudeAcc("c1"))
	rig.cfg.Timeouts = map[string]time.Duration{ExploreMedium: 250 * time.Millisecond}
	out, res := rig.call(t, `{"query":"q"}`)
	if out.Status != ExploreStatusPartial || out.ExitReason != ExploreExitTimeout || !strings.Contains(out.Summary, "elde kalan metin") {
		t.Fatalf("kısmi sonuç yok: %s", res.Output)
	}
	if len(rig.fake.stops) != 1 {
		t.Fatalf("işçi durdurulmadı: %v", rig.fake.stops)
	}
	if rig.cfg.Gate.Running("chat-1") != 0 {
		t.Fatal("zaman aşımında yer bırakılmadı")
	}
	d := rig.fake.calls[0]
	if rig.cfg.Gate.Live(d.SessionID) {
		t.Fatal("zaman aşımında canlı işareti kaldı")
	}
	if p, ok, _ := rig.store.ParticipantForSession(context.Background(), d.SessionID); !ok || p.LeftAt == nil {
		t.Fatalf("zaman aşımında işçi odada kaldı: %+v", p)
	}
}
