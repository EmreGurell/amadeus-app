package systemresources

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

type fixtureRunner struct {
	fail  string
	calls [][]string
}

func (r *fixtureRunner) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("missing deadline")
	}
	r.calls = append(r.calls, append([]string{name}, args...))
	if r.fail == name {
		return nil, errors.New("private command failure")
	}
	switch name {
	case "sysctl":
		if args[1] == "hw.memsize" {
			return []byte("65536\n"), nil
		}
		return []byte("{ 1.25 2.5 3.75 }\n"), nil
	case "vm_stat":
		return []byte("Mach Virtual Memory Statistics: (page size of 4096 bytes)\nPages free: 2.\nPages inactive: 3.\nPages speculative: 1.\n"), nil
	case "ps":
		return []byte("10 1 10 9 0.2 /Applications/Amadeus.app/Contents/MacOS/dashboard-v2\n20 10 20 10 1.5 node\n30 10 30 11 2.5 amadeus-gateway\n40 30 40 12 3.5 claude\n41 40 40 13 4.5 worker\n50 1 50 99 99 node\n"), nil
	}
	return nil, errors.New("unexpected command")
}

func TestSnapshotFixtures(t *testing.T) {
	r := &fixtureRunner{}
	registry := NewRegistry()
	release := registry.Register(40, Owner{SessionID: "session-fixture", RoomID: "room-fixture", TurnID: "turn-fixture"}, func() bool { return true })
	defer release()
	service := NewService(&MacSource{Runner: r}, registry, 30)
	got, err := service.Snapshot(context.Background())
	if err != nil {
		t.Fatal("fixture collection failed")
	}
	if got.Host.MemoryTotalBytes != 65536 || got.Host.MemoryUsedBytes != 40960 || got.Host.LoadAverage != [3]float64{1.25, 2.5, 3.75} {
		t.Fatal("host metrics mismatch")
	}
	if len(got.Processes) != 5 || got.TotalRSSBytes != 55*1024 {
		t.Fatal("process selection or totals mismatch")
	}
	kinds := []string{}
	for _, p := range got.Processes {
		kinds = append(kinds, p.Kind)
		if p.Kind == "agent" && (p.SessionID != "session-fixture" || p.RoomID != "room-fixture" || p.TurnID != "turn-fixture" || p.CanStop != (p.PID == 40)) {
			t.Fatal("agent attribution mismatch")
		}
	}
	if !reflect.DeepEqual(kinds, []string{"app", "backend", "gateway", "agent", "agent"}) {
		t.Fatal("process kinds mismatch")
	}
	for _, c := range r.calls {
		if c[0] == "ps" && strings.Contains(strings.Join(c, " "), "args") {
			t.Fatal("must not collect process arguments")
		}
	}
}

func TestRegistryGuardsAndCleanup(t *testing.T) {
	r := NewRegistry()
	calls := 0
	if r.Stop(1) {
		t.Fatal("unknown process accepted")
	}
	release := r.Register(40, Owner{TurnID: "turn-fixture"}, func() bool { calls++; return true })
	if r.Stop(41) || !r.Stop(40) || calls != 1 {
		t.Fatal("stop did not use owned cancellation")
	}
	release()
	release()
	if r.Stop(40) || len(r.List()) != 0 {
		t.Fatal("completed process retained authority")
	}
	if undo := r.Register(0, Owner{}, nil); undo == nil || r.Stop(0) {
		t.Fatal("invalid registration accepted")
	}
}

func TestRegistryConcurrentLifecycle(t *testing.T) {
	r := NewRegistry()
	var wg sync.WaitGroup
	for i := 1; i <= 20; i++ {
		wg.Add(1)
		go func(pid int) {
			defer wg.Done()
			done := r.Register(pid, Owner{}, func() bool { return true })
			r.List()
			r.Stop(pid)
			done()
		}(i)
	}
	wg.Wait()
	if len(r.List()) != 0 {
		t.Fatal("registration leaked")
	}
}

func TestSnapshotRejectsUnavailableAndMalformedMetrics(t *testing.T) {
	for _, name := range []string{"ps", "sysctl", "vm_stat"} {
		t.Run(name, func(t *testing.T) {
			_, err := NewService(&MacSource{Runner: &fixtureRunner{fail: name}}, NewRegistry(), 30).Snapshot(context.Background())
			if err == nil {
				t.Fatal("failed command accepted")
			}
		})
	}
	for _, data := range []string{"", "garbage", "10 1 10 -1 NaN node", "10 1 10 1 NaN node"} {
		if _, err := parseProcesses([]byte(data)); err == nil {
			t.Fatal("invalid process table accepted")
		}
	}
}

type blockingSource struct{}

func (blockingSource) Read(ctx context.Context) (Host, []Sample, error) {
	<-ctx.Done()
	return Host{}, nil, ctx.Err()
}
func TestSnapshotTimeout(t *testing.T) {
	service := NewService(blockingSource{}, NewRegistry(), 30)
	service.Timeout = 10 * time.Millisecond
	start := time.Now()
	if _, err := service.Snapshot(context.Background()); err == nil || time.Since(start) > time.Second {
		t.Fatal("collection deadline failed")
	}
}

func TestMemoryAndProcessParserBoundaries(t *testing.T) {
	for _, vm := range []string{"", "page size of 0 bytes", "page size of 4096 bytes\nPages free: invalid.\nPages inactive: 1.\nPages speculative: 0.", "page size of 4096 bytes\nPages free: 999.\nPages inactive: 1.\nPages speculative: 0.", "page size of 4096 bytes\nPages free: 1."} {
		if _, err := parseMemory([]byte(vm), 65536); err == nil {
			t.Fatal("malformed memory snapshot accepted")
		}
	}
	data := []byte("10 1 10 1 0.5 /Applications/Fixture App.app/Contents/MacOS/Fixture App")
	ps, err := parseProcesses(data)
	if err != nil || len(ps) != 1 || ps[0].RSSBytes != 1024 || !strings.Contains(ps[0].Command, "Fixture App") {
		t.Fatal("executable path with spaces not parsed")
	}
	if _, err := parseProcesses(append(data, append([]byte("\n"), data...)...)); err == nil {
		t.Fatal("duplicate process id accepted")
	}
}
func TestMeasurementCommandsUseMachineLocale(t *testing.T) {
	env := machineLocaleEnv([]string{"PATH=/usr/bin", "LANG=tr_TR.UTF-8", "LC_ALL=tr_TR.UTF-8", "LC_NUMERIC=de_DE.UTF-8"})
	want := []string{"PATH=/usr/bin", "LC_ALL=C", "LANG=C"}
	if !reflect.DeepEqual(env, want) {
		t.Fatalf("locale env = %v, want %v", env, want)
	}
}

func TestProcessTableAcceptsDecimalComma(t *testing.T) {
	ps, err := parseProcesses([]byte("10 1 10 9 1,5 node"))
	if err != nil || len(ps) != 1 || ps[0].CPUPercent != 1.5 {
		t.Fatalf("decimal comma cpu not parsed: %v %v", ps, err)
	}
}

func TestRegistryPIDReuseAndLocalCancellation(t *testing.T) {
	r := NewRegistry()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	old := r.Register(40, Owner{}, func() bool { t.Error("old owner used"); return false })
	release := r.Track(ctx, 40, cancel)
	defer release()
	old()
	if !r.Stop(40) || ctx.Err() != context.Canceled {
		t.Fatal("current process registration lost")
	}
}
func TestSnapshotWithoutAppParentDoesNotClaimOtherServices(t *testing.T) {
	service := NewService(&MacSource{Runner: &fixtureRunner{}}, NewRegistry(), 50)
	got, err := service.Snapshot(context.Background())
	if err != nil || len(got.Processes) != 1 || got.Processes[0].PID != 50 || got.Processes[0].Kind != "gateway" {
		t.Fatal("unrelated services were claimed")
	}
}
