package harness

import (
	"context"
	"sync"
	"testing"

	"amadeus/internal/harness/tools"
)

// describedProvider is a scriptedProvider that also describes itself.
type describedProvider struct {
	scriptedProvider
	info ProviderInfo
}

func (p *describedProvider) Describe() ProviderInfo { return p.info }

func TestDescribeFallsBackToUnknown(t *testing.T) {
	if got := Describe(&scriptedProvider{}); got != (ProviderInfo{Name: UnknownProvider}) {
		t.Fatalf("Describe(fake) = %+v, want unknown with no capabilities", got)
	}
	if got := Describe(nil); got.Name != UnknownProvider {
		t.Fatalf("Describe(nil) = %+v", got)
	}
	want := ProviderInfo{Name: "x-chat", Capabilities: Capabilities{Tools: true, Images: true}}
	if got := Describe(&describedProvider{info: want}); got != want {
		t.Fatalf("Describe = %+v, want %+v", got, want)
	}
}

// capturingRecorder keeps every RequestRecord it is handed.
type capturingRecorder struct {
	mu   sync.Mutex
	recs []RequestRecord
}

func (r *capturingRecorder) RecordRequest(_ context.Context, rec RequestRecord) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recs = append(r.recs, rec)
	return "id", nil
}

func (r *capturingRecorder) RecordResponse(context.Context, string, ResponseRecord) error { return nil }

// Every recorded request names the adapter that served it, and a provider
// that does not describe itself is recorded as unknown rather than blank.
func TestRequestRecordCarriesTheAdapterName(t *testing.T) {
	for _, tc := range []struct {
		name string
		prov Provider
		want string
	}{
		{"described", &describedProvider{info: ProviderInfo{Name: "x-chat"}}, "x-chat"},
		{"fake", &scriptedProvider{}, UnknownProvider},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &capturingRecorder{}
			loop := newLoop(t, tc.prov, tools.NewRegistry(), WithRequestRecorder(rec))
			if _, err := loop.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "selam"}, nil); err != nil {
				t.Fatal(err)
			}
			if len(rec.recs) != 1 || rec.recs[0].Adapter != tc.want {
				t.Fatalf("records = %+v, want one with Adapter %q", rec.recs, tc.want)
			}
		})
	}
}
