package modelcaps

import (
	"context"
	"errors"
	"testing"
)

type settling struct {
	caps    Caps
	settled Field
	err     error
}

func (settling) Provides() Field { return FieldContextWindow | FieldImageInput }
func (s settling) Capabilities(context.Context, string) (Caps, error) {
	return s.caps, s.err
}
func (s settling) CapabilitiesSettled(context.Context, string) (Caps, Field, error) {
	return s.caps, s.settled, s.err
}

// A settled field is not taken from the table, after an answer or an error;
// an unsettled one still is, and an override still wins.
func TestResolverHonorsSettledFields(t *testing.T) {
	q := Query{Adapter: OpenAIChat, Model: "gpt-4o"}
	want := FieldContextWindow | FieldImageInput
	table := Lookup(q)
	if table.ImageInput != Yes || table.ContextWindow == 0 {
		t.Fatalf("table no longer knows gpt-4o: %+v", table)
	}
	for name, tc := range map[string]struct {
		src      settling
		override Caps
		window   int
		image    Support
	}{
		"settled both":         {src: settling{settled: want}, window: 0, image: Unknown},
		"settled after error":  {src: settling{settled: want, err: errors.New("boom")}, window: 0, image: Unknown},
		"settled, source says": {src: settling{settled: want, caps: Caps{ImageInput: No}}, window: 0, image: No},
		"settled window only":  {src: settling{settled: FieldContextWindow}, window: 0, image: Yes},
		"nothing settled":      {src: settling{}, window: table.ContextWindow, image: Yes},
		"override wins":        {src: settling{settled: want}, override: Caps{ContextWindow: 9000}, window: 9000, image: Unknown},
	} {
		got := Resolver{Override: tc.override, Source: tc.src}.Resolve(context.Background(), q, want)
		if got.ContextWindow != tc.window || got.ImageInput != tc.image {
			t.Errorf("%s: %+v, want window %d image %v", name, got, tc.window, tc.image)
		}
	}
}
